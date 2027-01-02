# silo-plugin-miru

Optional [Silo](https://github.com/Silo-Server/silo-server) companion plugin (`hononeko.miru`) for [Miru](https://github.com/hononeko/miru).

## Capabilities

- **Bidirectional Issue Tracking (`issue_tracker.v1` + `IssueTrackerMessages`):** Mirrors Silo reported issues instantly, synchronizes monotonic status updates (`Resolve`, `Dismiss`, `Reopen` via `status_generation`), and relays admin replies and internal notes — enabling a complete Seerr-free Silo + Miru requests and issues workflow.
- **Real-Time Event Push (`event_consumer.v1` + `ConfigurationChecks`):** Pushes signed catalog, scan, and playback session wakeups to Miru's ADR-006 inbound webhook receiver with pre-save connection testing.

Supported platforms: `linux/amd64`, `linux/arm64`, `darwin/arm64`.

### Companion Plugin vs. Silo's Built-in Instant Sync Webhook

Miru's Silo integration supports two complementary push channels under **Miru → Admin → Integrations → Silo**:

| Feature | Silo Instant Sync Webhook (`silo_v1`) | Miru Companion Plugin (`hononeko.miru`) |
| :--- | :--- | :--- |
| Instant **media request** updates | Yes | — (handled by Instant Sync Webhook) |
| Instant **reported issues** | No (scheduled poll only) | **Yes** |
| Two-way **Resolve / Dismiss / Reopen** & replies | No (view-only) | **Yes** |
| Private / LAN / Docker / K8s **`http://`** URLs | No (`https://` strictly required) | **Yes** (when `Allow private/LAN Miru URLs` is enabled) |
| Auth format | `hmac_sha256` (`silo_v1`, `X-Silo-Signature`) | `hmac_sha256` (`miru_v1`, `X-Miru-Signature-256`) or `bearer_token` |

> **Important:** The two channels use different HMAC formats (`silo_v1` vs `miru_v1`) and must use separate Miru inbound webhook endpoints. Do not point `silo-plugin-miru` at a `silo_v1` Server Notification Channel endpoint.

---

## Step 1: Install in Silo

### Option 1: Custom Plugin Repository (Recommended)

Adding the `silo-plugin-miru` catalog repository lets Silo verify per-platform SHA-256 checksums, fetch builds for multi-architecture clusters automatically, and surface plugin updates in Silo Admin.

1. In Silo, open **Settings → Plugins → Repositories** (`/admin/settings/plugins`) and click **Add repository**.
2. Enter:
   - **Display name:** `Miru Companion (hononeko)`
   - **Repository URL:**
     ```text
     https://raw.githubusercontent.com/hononeko/silo-plugin-miru/catalog/manifest.json
     ```
     *(Alternative GitHub Release asset URL, also supported via HTTP redirect: `https://github.com/hononeko/silo-plugin-miru/releases/latest/download/catalog.json`)*
3. Save the repository, open the **Catalog** tab, find **Miru Companion** (`hononeko.miru`), click **Install**, and ensure it is **Enabled**.

### Option 2: Direct Binary Upload (Fallback / Air-Gapped)

1. Download `plugin-<os>-<arch>` for your Silo host platform along with `checksums.txt` from [GitHub Releases](https://github.com/hononeko/silo-plugin-miru/releases).
2. Verify the binary checksum locally:
   ```bash
   sha256sum --check --ignore-missing checksums.txt
   ```
3. In Silo, open **Settings → Plugins** (`/admin/settings/plugins`) and upload the verified `plugin-<os>-<arch>` binary directly.

> **Note:** Direct uploads are recorded as `unsigned` and do not receive automatic updates from the catalog. Multi-architecture Silo clusters should install via Option 1 so every node can fetch its matching platform binary.

---

## Step 2: Pair with Miru

`silo-plugin-miru` never uses a Miru admin API key or session cookie. All requests authenticate against a scoped Miru ADR-006 inbound webhook endpoint bound to your Silo server.

### Option A: One-Click Pairing from Miru (Recommended)

Available whenever your Silo server is connected to Miru with an **unscoped Silo admin API key**.

1. Ensure **Miru Companion** is installed and enabled in Silo (Step 1).
2. In Miru, open **Admin → Integrations**, find your Silo server card, and go to **Miru Companion Plugin**.
3. Click **Recheck** if Miru still shows the install prompt.
4. Confirm **Miru Base URL (as reached by Silo)** — both `http://` (for LAN, Docker, or Kubernetes service DNS like `http://miru:8080`) and `https://` URLs are supported.
5. Choose whether to enable **Bidirectional issue tracker**, **Real-time catalog & session push**, and any toggles under **Advanced options** (email reporter matching, comment relay, reporter-visible admin replies, private/LAN URLs).
6. Click **Pair companion plugin**.

Miru automatically creates the scoped `miru_v1` inbound endpoint (or `bearer_token` if `MIRU_ENCRYPTION_KEY` is not set), registers Miru in Silo's **Issue trackers**, sets **General → Send issues to** to **Miru**, configures Event Push, and runs live connectivity checks on both capabilities.

### Option B: Manual Pairing (Scoped Keys or Custom Setup)

Use manual pairing if Miru is connected to Silo with a scoped `admin:monitor:read` key or you prefer managing Silo's configuration by hand.

#### 1. Create a Silo Inbound Webhook Endpoint in Miru

1. In Miru, open **Admin → Webhooks → Inbound** and click **Add Inbound Webhook** (or click **Manual setup** in **Admin → Integrations → Silo → Miru Companion Plugin**, which pre-fills the right defaults).
2. Configure the endpoint:
   - **Payload Classifier:** `Silo` (`silo`)
   - **Allowed Topics:** enable **`Reported Issues`** (`reported_issues`), and optionally **`Library Catalog`** (`library_catalog`) and **`Live Sessions`** (`live_sessions`)
   - **Authentication Mode:** **`HMAC-SHA256`** with format **`Miru (X-Miru-Signature-256)` (`miru_v1`)** *(recommended when `MIRU_ENCRYPTION_KEY` is set in Miru)*, or **`Bearer Token`** (`bearer_token`) — **do not choose `Silo (X-Silo-Signature)` (`silo_v1`)**
3. Click **Create Webhook**, then copy the **Miru Inbound Endpoint ID** (UUID) and **Webhook Secret** from the one-time secret banner.

#### 2. Configure Bidirectional Issue Tracking in Silo (Optional)

> Silo permits one active issue tracker per server. If you still rely on Seerr as your active Silo issue tracker, skip this step and keep Miru's read-only REST issue sync.

1. In Silo, open **Settings → Issues** (`/admin/settings/issues`) and ensure **Allow issues** is turned on.
2. Under **Issue trackers**, click **+ Add tracker**, select **Miru**, and fill in:

| Silo field | Value to enter |
| :--- | :--- |
| **Name** | Any label, e.g. `Miru` |
| **URL** | Base URL where Silo can reach Miru (e.g. `https://miru.example.com` or `http://miru:8080`) |
| **API key** | Miru's **Webhook Secret** from step 1 *(not a Miru admin API key)* |
| **Match reporters by email** | Optional — matches Silo reporters to Miru accounts by email |
| **Share comments with the tracker** | Enable to sync reporter & admin comments into Miru |
| **Show the tracker's messages to reporters** | Enable so replies written in Miru appear to Silo reporters |
| **Enabled** | On |
| **Miru Inbound Endpoint ID** | Endpoint UUID copied from Miru in step 1 |
| **Authentication mode** | Match Miru: **`HMAC-SHA256 — miru_v1 (recommended)`** or **`Bearer token`** |
| **Allow private/LAN Miru URLs** | Keep enabled if Miru is on loopback, RFC 1918 LAN, Docker, or Kubernetes internal DNS |

3. Click **Save** (Silo verifies connectivity against `/api/v1/webhooks/inbound/{endpointId}/issue-tracker/test`).
4. **Activate Miru for new issues:** In **Settings → Issues → General**, change **Send issues to** from `Silo only` to your new **Miru** tracker.

#### 3. Configure Real-Time Event Push in Silo (Optional)

1. In Silo, open **Settings → Plugins → Miru Companion → Settings** (`event_push`).
2. Toggle **Enable event push** on and enter:
   - **Miru Base URL:** your Miru instance base URL
   - **Miru Inbound Endpoint ID:** the endpoint UUID from step 1
   - **Miru Webhook Secret:** the webhook secret from step 1
   - **Authentication mode:** match Miru (`HMAC-SHA256 — miru_v1` or `Bearer token`)
   - **Push library & scan changes / Push playback session events:** enable the categories you want forwarded (make sure matching topics `library_catalog` and/or `live_sessions` are checked on the Miru inbound endpoint)
   - **Allow private/LAN Miru URLs:** keep enabled for internal/LAN Miru addresses
3. Save. Silo automatically runs the pre-save `TestConfiguration` check (`{"event":"ping","test":true}`) against Miru before applying the configuration.

---

## Troubleshooting & Known Behavior

- **Pre-existing issues stay view-only in Miru:** Silo only attaches issues to the active issue tracker at the moment they are reported. Issues raised while **Send issues to** was `Silo only` remain read-only in Miru; any new issue reported after switching **Send issues to** to **Miru** becomes interactive immediately.
- **`401 Unauthorized` on connection test or delivery:**
  - Verify **Authentication mode** matches Miru (`miru_v1` or `bearer_token`). Reusing a `silo_v1` Server Notification Channel endpoint will always fail with `401`.
  - Verify you pasted Miru's **Webhook Secret** (not a Miru admin `X-Api-Key`) into Silo's **API key** field.
  - If using `hmac_sha256`, verify `MIRU_ENCRYPTION_KEY` (≥ 32 characters) is set in Miru and container clocks are within ±5 minutes.
- **Connection refused / blocked on LAN, Docker, or Kubernetes:**
  - Enable **Allow private/LAN Miru URLs** in the Miru tracker and Event Push settings.
  - In Kubernetes with strict `NetworkPolicy`, allow egress from the Silo pod to Miru's service port (typically `8080/TCP`) or reverse-proxy ingress.
- **No Miru `MIRU_ENCRYPTION_KEY` configured:** Use **Bearer token** (`bearer_token`) auth mode on both Miru and Silo — it stores secrets as one-way SHA-256 hashes and does not require `MIRU_ENCRYPTION_KEY`.

---

## Architecture

See [docs/architecture/adr-001-plugin-architecture.md](docs/architecture/adr-001-plugin-architecture.md) for the full design, wire contracts, security boundaries, and phased roadmap.

## Development

```bash
GOWORK=off go vet ./...
GOWORK=off golangci-lint run
GOWORK=off go test -v -race -count=1 ./...
GOWORK=off go build ./cmd/silo-plugin-miru
```

To generate a Silo catalog index locally against a `checksums.txt` file:

```bash
GOWORK=off go run ./cmd/gen-catalog \
  --manifest cmd/silo-plugin-miru/manifest.json \
  --version 0.1.0 \
  --repo-url https://github.com/hononeko/silo-plugin-miru \
  --release-base-url https://github.com/hononeko/silo-plugin-miru/releases/download/v0.1.0 \
  --checksums dist/checksums.txt \
  --output dist/catalog.json
```

## License

See [LICENSE](LICENSE).
