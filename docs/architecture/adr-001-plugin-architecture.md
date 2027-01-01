# ADR-001: Silo Companion Plugin (`silo-plugin-miru`) Architecture & Technical Design

> **Status:** Accepted (Phase 1 Ready for Implementation)  
> **Date:** 2027-01-02  
> **Plugin ID:** `hononeko.miru`  
> **SDK Baseline:** `github.com/Silo-Server/silo-plugin-sdk` (`v0.44.0+`, `silo.plugin.v1`)  
> **Partner Repository:** [`hononeko/miru`](https://github.com/hononeko/miru) (`MRU-380` native `issue_tracker.v1` receiver, `MRU-382` Silo inbound webhook classifier, `ADR-006` Inbound Webhook Receiver)

---

## 1. Context, Verified Ground Truth & Non-Goals

[Miru](https://github.com/hononeko/miru) connects to [Silo](https://github.com/Silo-Server/silo-server) over Silo's native `/api/v2` REST API, ticket-authenticated `/api/v2/events/ws`, and Silo Server Notification Channels (`MRU-382`). With Miru `MRU-380`, Miru exposes an authenticated **`issue_tracker.v1` + `IssueTrackerMessages`** HTTP receiver under `/api/v1/webhooks/inbound/{endpointId}/issue-tracker/*` and restricts bidirectional issue triage (Resolve, Dismiss, Reopen, internal admin-only notes, and reporter replies) to tracker-managed issues so non-plugin Silo servers stay cleanly read-only.

### Verified `silo-server` & `silo-plugin-sdk v0.44.0` Ground Truth

Direct inspection of `Silo-Server/silo-server@main` and `Silo-Server/silo-plugin-sdk@v0.44.0` established four constraints that drive this architecture:

1. **`issue_tracker.v1` + `IssueTrackerMessages` are 100% live in `silo-server` today.**
   - `internal/issues/tracker.go`, `tracker_status.go`, `relay.go`, and `connections.go` invoke all eight RPCs (`Validate`, `TestConnection`, `CreateIssue`, `FindIssue`, `GetIssues`, `SetIssueStatus`, `PostMessage`, `GetMessages`) with per-issue leases, monotonic `status_generation`, `filing_ref` fencing, and cursor-paginated message relay.
   - `internal/apiv2/admin_issue_trackers.go` exposes `/api/v2/admin/issue-trackers/available`, `/api/v2/admin/issue-trackers`, and `/api/v2/admin/issue-trackers/{id}/test`, enabling 1-click auto-pairing from Miru Admin.
2. **`event_consumer.v1` + `ConfigurationChecks` are 100% live in `silo-server` today.**
   - `internal/plugins/event_dispatcher.go` delivers projected catalog events (`catalog.library.changed`, `catalog.item.changed`, `scan.*`, `session.{started,paused,resumed,stopped}`, `job.*`) via `plugin_event_deliveries` with stable `event_id`, at-least-once retries over ~20 minutes, 10-second per-delivery timeout, 4 shared delivery workers per API server, and **unordered** delivery.
   - `internal/apiv2/admin_plugin_configuration.go` exposes `PUT /api/v2/admin/plugins/installations/{id}/config` and `POST /api/v2/admin/plugins/installations/{id}/config/test`.
3. **`RuntimeHost` catalog RPCs are NOT yet implemented in `silo-server`.**
   - Although `ListLibraryMedia`, `GetCatalogStats`, and `ResolveCatalogImageURLs` exist in `silo-plugin-sdk/proto/silo/plugin/v1/runtime_host.proto`, `Silo-Server/silo-server@main` still embeds `UnimplementedRuntimeHostServer` for all three (returning gRPC `codes.Unimplemented`). Only `PublishEvent*`, `ListLibraries`, `ListInstalledPlugins`, `SetGlobalConfigEntry`, `CheckMediaPresence`, `GetHostInfo`, `ReadInstanceState`/`WriteInstanceState`, and `ReportNetworkAccessStatus` are implemented.
   - `internal/api/plugin_access.go` also refuses **scoped** Silo API keys (`len(apiKey.Scopes) > 0`) on `/api/v2/plugin-content/plugins/{id}/*`.
4. **Idle-stop & multi-replica process lifecycle.**
   - Non-resident Silo plugins (`stay_running: false`) are stopped after 30 minutes of inactivity and cold-started on the next RPC (`internal/pluginhost/idle.go`), and every Silo API replica runs its own process. `silo-plugin-miru` therefore holds **zero durable in-memory state** and keeps `stay_running: false`.

### Non-Goals

- **Strictly optional:** Pure `/api/v2` REST + WebSocket + Server Notification Channels remain Miru's zero-plugin baseline.
- **No duplication of `/api/v2` core surfaces:** File sizes/codecs (Storage ROI), active session polling & termination, user/profile roster sync, watch-history export, and media request triage stay on `/api/v2` REST.
- **No speculative Phase 1 `http_routes.v1`:** Catalog enrichment routes are deferred to Phase 2 until `silo-server` implements the underlying `RuntimeHost` catalog RPCs (or adds those fields directly to `/api/v2/admin/catalog/items`).
- **No direct domain writes from `event_consumer.v1`:** Event pushes act strictly as ADR-006 authenticated wakeup nudges into Miru's `InboundTriggerCoordinator`; Miru's `SessionStateEngine` and `LibraryStatsCollector` remain the single source of truth.

---

## 2. High-Level Architecture & Data Flow

```text
  Silo Server (Go + Postgres)                                   Miru (Kotlin / Ktor)
  ───────────────────────────                                   ────────────────────
  ┌──────────────────────────────────────────────┐
  │  silo-plugin-miru (plugin_id: hononeko.miru) │
  │  Go binary · go-plugin · stay_running=false  │
  │                                              │
  │  [1] issue_tracker.v1 (id: "miru")           │
  │      + IssueTrackerMessages                  │
  │      Validate (local)                        │
  │      TestConnection / CreateIssue /          │  HTTPS/HTTP + MIRU_V1 HMAC (request-target bound)
  │      FindIssue / GetIssues / SetIssueStatus /│  or Authorization: Bearer <secret>
  │      PostMessage / GetMessages               ├────────────────────────────────────────────────────┐
  │                                              │                                                    ▼
  │  [2] event_consumer.v1 (id: "miru-events")   │                               /api/v1/webhooks/inbound/{epId}/issue-tracker/*
  │      + ConfigurationChecks                   │                                  └─▶ IssueTrackerReceiverService (MRU-380)
  │      Subscriptions:                          │                                      ├─▶ reported_issues_cache
  │        catalog.library.changed               │                                      ├─▶ reported_issue_tracker_filings
  │        catalog.item.changed                  │                                      └─▶ reported_issue_tracker_messages
  │        scan.completed                        │
  │        session.{started,paused,resumed,stop} │  HTTPS/HTTP + MIRU_V1 HMAC (body bound) or Bearer
  │                                              ├────────────────────────────────────────────────────┐
  └──────────────────────────────────────────────┘                                                    ▼
                                                                                 POST /api/v1/webhooks/inbound/{epId}
  ┌──────────────────────────────────────────────┐                                  └─▶ SiloInboundWebhookClassifier ("silo")
  │  Silo Native /api/v2 Admin APIs              │                                      └─▶ InboundTriggerCoordinator (ADR-006)
  │  - /api/v2/admin/sessions, catalog, users    │◀── Miru SiloMediaServerAdapter           ├─ LIBRARY_CATALOG ─▶ LibraryStatsCollector
  │  - /api/v2/admin/requests, issues            │    (baseline + 1-click pairing)          └─ LIVE_SESSIONS*  ─▶ SessionReconciler
  │  - /api/v2/admin/issue-trackers/*            │
  │  - /api/v2/admin/plugins/installations/*     │    (* Phase 1B Miru follow-up; catalog.* works today)
  └──────────────────────────────────────────────┘
```

### Authentication & Wire Signing Contracts

`silo-plugin-miru` never holds a Miru `ADMIN` API key or session cookie. Every call targets an ADR-006 inbound webhook endpoint bound to `(source_type = "silo", source_instance_id = <serverId>)` and scoped by `allowed_topics`:

- **Auth modes:**
  - `hmac_sha256` (**recommended default** when Miru configures `MIRU_ENCRYPTION_KEY`): sends `X-Miru-Timestamp` (Unix seconds) + `X-Miru-Signature-256: sha256=<64-hex>` (`MIRU_V1`).
  - `bearer_token` (**zero-encryption-key fallback**): sends `Authorization: Bearer <secret>`.
- **Exact HMAC signing strings (matching Miru's `InboundWebhookCredentialVerifier.kt`):**
  - **Issue tracker routes (`/api/v1/webhooks/inbound/{endpointId}/issue-tracker/*`, `bindRequestTargetToHmac = true`):**
    ```text
    payload = "<unix_seconds>.<UPPERCASE_HTTP_METHOD> <path_and_raw_query>." || rawBodyBytes
    sig     = "sha256=" + hex(HMAC-SHA256(secret_utf8, payload))
    ```
    Example (`GET` with query string and empty body):
    `1767312000.GET /api/v1/webhooks/inbound/<endpointId>/issue-tracker/issues/<extId>/messages?cursor=0&limit=50.`
  - **Inbound event webhook (`POST /api/v1/webhooks/inbound/{endpointId}`, `bindRequestTargetToHmac = false`):**
    ```text
    payload = "<unix_seconds>." || rawBodyBytes
    sig     = "sha256=" + hex(HMAC-SHA256(secret_utf8, payload))
    ```

---

## 3. Plugin Manifest (`cmd/silo-plugin-miru/manifest.json`)

- **`plugin_id`:** `hononeko.miru`
- **`silo_api_version`:** `v1`
- **`category`:** `Monitoring/Miru`
- **`stay_running`:** `false`
- **`metadata.configuration_check`:** `true`
- **Capabilities:**
  1. `issue_tracker.v1` (`id: "miru"`):
     - `api_key_optional: false`, `base_url_optional: false`
     - `matches_reporters_by_email: true`
     - `categories: []` (all Silo issue categories)
     - `relays_messages: true`
     - `reports_status_generations: true`
     - Connection `config_schema[0]`: `endpoint_id` (required UUIDv4), `auth_mode` (`hmac_sha256` | `bearer_token`, default `hmac_sha256`), `allow_private_urls` (boolean, default `true`).
  2. `event_consumer.v1` (`id: "miru-events"`):
     - `subscriptions`: `catalog.library.changed`, `catalog.item.changed`, `scan.completed`, `session.started`, `session.paused`, `session.resumed`, `session.stopped`.
- **Global config (`global_config_schema[0]`, `key: "event_push"`):**
  - `check_before_save: true`, `destination_fields: ["miru_base_url", "endpoint_id"]`
  - Fields: `enabled` (default `false`), `miru_base_url`, `endpoint_id`, `webhook_secret` (`secret: true`), `auth_mode` (`hmac_sha256` | `bearer_token`), `push_catalog_events` (default `true`), `push_session_events` (default `true`), `allow_private_urls` (default `true`).

---

## 4. Capability 1: `issue_tracker.v1` + `IssueTrackerMessages`

### 4.1 RPC-to-Miru HTTP Mapping

All calls share a stateless HTTP client with connect timeout `5 s`, request timeout `20 s` (inside Silo's `30 s` `trackerCallTimeout`), redirects disabled (`http.ErrUseLastResponse`), `2 MiB` bounded response reads, and `User-Agent: silo-plugin-miru/<version>`.

| Silo Plugin RPC | Miru HTTP Endpoint | Contract & Guarantees |
|---|---|---|
| `Validate(conn)` | *(local only — zero network)* | Validates `base_url` (`http`/`https`, valid host, no userinfo, private-IP policy), non-empty `api_key`, UUIDv4 `config.endpoint_id`, valid `config.auth_mode`. Returns canonical `tracker_namespace = "<scheme>://<lower_host[:non_default_port]><trimmed_path>#<lower_endpoint_id>"` (never includes `api_key`). |
| `TestConnection(conn)` | `POST /api/v1/webhooks/inbound/{epId}/issue-tracker/test` | Empty JSON `{}`. `200 {ok:true}` → `ok=true`; `401/403/409/503` → `ok=false` with redacted one-sentence message. |
| `CreateIssue(conn, issue)` | `POST /api/v1/webhooks/inbound/{epId}/issue-tracker/issues` | Maps `TrackerIssue` → Miru `CreateTrackerIssueRequestDto`. **Strips `TrackerVersion.library_root`**. Uses `filing_ref` (fallback `silo_issue_id`) and forwards `filing_unconfirmed`. Maps `outcome`, `external_id`, `external_url`, `status`, `retry_after_seconds`, `nothing_filed`. |
| `FindIssue(conn, issue)` | `POST /api/v1/webhooks/inbound/{epId}/issue-tracker/issues/find` | Same sanitized DTO. Miru fences absent `filing_ref` as `SETTLED` and answers `found` / `not_found` / `retry`. |
| `GetIssues(conn, ids)` | `POST /api/v1/webhooks/inbound/{epId}/issue-tracker/issues/batch` | Sends up to 100 `externalIds`; maps `status`, `updated_at`, `status_generation`, `note`. Any omitted ID is mapped to `outcome = "retry"`. |
| `SetIssueStatus(conn, extId, status, gen, opId)` | `POST /api/v1/webhooks/inbound/{epId}/issue-tracker/issues/{externalId}/status` | Sends `{status, generation, operationId}`; returns `done` (preserving Miru's kept `status`), `missing`, or `retry`. |
| `PostMessage(conn, extId, msg)` | `POST /api/v1/webhooks/inbound/{epId}/issue-tracker/issues/{externalId}/messages` | Sends `{siloMessageId, seq, authorRole, authorDisplayName, body, createdAtMs}`; returns `posted`, `found`, `missing`, `rejected`, or `retry`. |
| `GetMessages(conn, extId, cursor, limit)` | `GET /api/v1/webhooks/inbound/{epId}/issue-tracker/issues/{externalId}/messages?cursor=...&limit=...` | URL-escapes `externalId` & query params; signs exact request target. Maps `ok`, `missing`, `cursor_expired` (`resume_cursor`), `retry`, and each `TrackerInboundMessage`. |

### 4.2 HTTP Status & Retry Mapping

| Miru HTTP Status / Error | Plugin RPC Outcome | `nothing_filed` (`CreateIssue`) |
|---|---|---|
| `200 OK` (valid JSON) | Pass through Miru `outcome` & fields | From Miru JSON |
| `401` / `403` | `"retry"` with redacted credential/scope hint | `true` |
| `404` | Only `"missing"` if Miru JSON explicitly returns `outcome: "missing"`; otherwise `"retry"` (prevents false detaches from proxy 404s) | `true` |
| `409` (reported issues disabled in Miru) | `"retry"`, `retry_after_seconds = 300` | `true` |
| `429` / `503` (rate limit / standby follower) | `"retry"`, `retry_after_seconds = parseRetryAfter(resp, 30)` | `true` |
| `400` / `413` / `422` | `PostMessage`: `"rejected"`; `CreateIssue`: `"held"` | `true` |
| Other `5xx` / timeout / connection reset | `"retry"` (write outcome unknown) | `false` |

### 4.3 Privacy & Redaction Invariants

- Never serialize or forward `TrackerVersion.library_root` anywhere.
- Forward `TrackerReporter.email` verbatim only when populated by Silo.
- Redact `conn.api_key` from any error `message`, `external_id`, or `external_url` before returning to Silo; drop non-`http`/`https` `external_url` values.
- **Single-active-tracker constraint:** Silo permits one active `issue_tracker.v1` connection per server. Admins replacing Seerr enable `hononeko.miru`; admins keeping Seerr leave Miru's tracker disabled and keep read-only REST issue sync.

---

## 5. Capability 2: `event_consumer.v1` + `ConfigurationChecks`

### 5.1 Outbound Event Envelope (Reuses Miru's Existing `"silo"` Classifier!)

Miru's existing `SiloInboundWebhookClassifier` (`classifierKey = "silo"`) already parses top-level `"event"` and `"test": true` and maps `catalog.*` and `scan.completed` directly to `InboundWebhookTopic.LIBRARY_CATALOG` — **requiring zero Miru classifier changes for catalog & scan events**.

`EventConsumer.HandleEvent` sends a compact (`< 4 KiB`) JSON payload to `POST /api/v1/webhooks/inbound/{endpointId}`:

```json
{
  "event": "catalog.library.changed",
  "event_id": "evt_01J...",
  "source": "silo-plugin-miru",
  "plugin_version": "0.1.0",
  "occurred_at": "2027-01-02T00:15:00Z",
  "data": {
    "library_id": "lib-1",
    "reason": "scan"
  }
}
```

- **Pre-save test (`ConfigurationChecks.TestConfiguration`):**
  - Validates staged `event_push` config (`miru_base_url`, `endpoint_id`, `auth_mode`, `webhook_secret` when `enabled == true`).
  - When `enabled == true`, POSTs `{"event":"ping","test":true,"source":"silo-plugin-miru","plugin_version":"..."}` and requires HTTP `200 OK` (Miru `TestPing`).
  - When `enabled == false`, validates cleanly with `ok = true` and zero network calls.
- **Delivery & backoff rules:**
  - HTTP timeout is `7 s` (inside Silo's `10 s` per-event timeout so Miru latency never starves Silo's 4 shared delivery slots).
  - Disabled config or disabled category toggle (`push_catalog_events` / `push_session_events`) → return `nil` immediately.
  - `200` / `202` → `nil` (success).
  - `400` / `401` / `403` / `413` → log redacted warning and return `nil` (don't burn retries on permanent misconfig).
  - `429` / `5xx` / transport error → return error so Silo's outbox retries (`10 s → 30 s → 1 m → 3 m → 15 m`).

---

## 6. Miru-Side Follow-Up Scope (Minimal)

Because Miru `MRU-380` and `MRU-382` already ship the entire issue-tracker receiver and `"silo"` catalog classifier, **Phase 1A works immediately against Miru `main` with zero Miru changes** for bidirectional issue tracking and `catalog.*` / `scan.completed` event nudges.

Only two small, optional follow-up enhancements remain in `hononeko/miru` (**Phase 1B**):
1. **`LIVE_SESSIONS` inbound topic:** Add `InboundWebhookTopic.LIVE_SESSIONS`, map `session.*` in `SiloInboundWebhookClassifier`, and wire a handler in `Application.kt` to wake `SessionReconciler`.
2. **1-click companion plugin pairing UX:** Probe `GET /api/v2/admin/issue-trackers/available` & `GET /api/v2/admin/plugins/installations`, create/reuse a Silo-bound ADR-006 endpoint, configure+test `POST /api/v2/admin/issue-trackers` and `PUT /api/v2/admin/plugins/installations/{id}/config` (warning before displacing an active Seerr tracker, respecting `env_managed`, and falling back to copyable manual fields for scoped keys).

---

## 7. Deferred Capability (Phase 2): `http_routes.v1` Catalog Enrichment

Deferred until `silo-server` implements `RuntimeHost.{GetCatalogStats,ListLibraryMedia,ResolveCatalogImageURLs}` (or exposes `overview`, `runtime_minutes`, `backdrop_url`, `total_count`, `sort=added_at`, and image scaling directly on `/api/v2`). If needed later, Phase 2 adds an `http_routes.v1` capability (`id: "miru-companion"`) that probes `RuntimeHost` lazily and degrades gracefully on `codes.Unimplemented`.

---

## 8. Packaging, Releases & Trust

- **Artifacts per tag (`vX.Y.Z`):** `plugin-linux-amd64`, `plugin-linux-arm64`, `plugin-darwin-arm64` (`CGO_ENABLED=0`, `-trimpath`, `-ldflags "-s -w -X main.version=..."`), `checksums.txt`, and `plugin.sigstore.json` (SLSA provenance attestation via `actions/attest-build-provenance`, pinned by SHA).
- **Third-party Silo plugin catalog:** `catalog/manifest.json` updated on release so Silo admins can add `hononeko/silo-plugin-miru` as a custom plugin repository and receive advisory Sigstore-verified updates.

---

## 9. Phased Implementation Plan

| Phase | Repository | Scope |
|---|---|---|
| **Phase 1A** | `hononeko/silo-plugin-miru` | Go module (`silo-plugin-sdk v0.44.0`), `manifest.json`, `internal/config`, `internal/miruclient`, `internal/tracker` (`issue_tracker.v1` + `IssueTrackerMessages`), `internal/events` (`event_consumer.v1` + `ConfigurationChecks`), contract tests against fake Miru HTTP server, CI, Sigstore release workflow, and catalog JSON. |
| **Phase 1B** | `hononeko/miru` | `InboundWebhookTopic.LIVE_SESSIONS` + `session.*` classifier wiring; optional 1-click pairing flow in Miru Admin. |
| **Phase 2** | Both *(conditional)* | `http_routes.v1` catalog enrichment if upstream `silo-server` ships `RuntimeHost` catalog RPCs before extending `/api/v2`. |
