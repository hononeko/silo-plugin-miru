# Agent & Contributor Guidelines (`AGENTS.md`)

**`silo-plugin-miru`** (`plugin_id: hononeko.miru`) is the optional [Silo](https://github.com/Silo-Server/silo-server) companion plugin for [Miru](https://github.com/hononeko/miru), built on `github.com/Silo-Server/silo-plugin-sdk`. It provides bidirectional issue tracking (`issue_tracker.v1` + `IssueTrackerMessages`) and real-time catalog/session event push (`event_consumer.v1` + `ConfigurationChecks`).

All automated agents and human contributors must follow the rules in this document.

## 1. Quality Gates

Before committing or opening a PR, all of these must pass (`GOWORK=off`):

```bash
GOWORK=off go vet ./...
GOWORK=off go test -race -count=1 ./...
GOWORK=off golangci-lint run
GOWORK=off go build ./cmd/silo-plugin-miru
```

Unit tests must validate `cmd/silo-plugin-miru/manifest.json` using `manifest.Validate` and `manifest.SubscriptionProblems` from `silo-plugin-sdk`.

## 2. Architecture & Security Rules

* **Stateless across restarts (`stay_running: false`):** Silo stops non-resident plugins after 30 minutes of inactivity and runs independent processes per API replica. Never rely on in-memory durable state or background timers outliving an RPC.
* **No secrets in code, logs, namespaces, or error messages:** Credentials arrive per RPC via `TrackerConnection.api_key` or via `Configure` (`event_push.webhook_secret`). Never store secrets on disk, never embed `api_key` in `tracker_namespace`, `external_id`, `external_url`, or error `message`, and redact secrets from every outbound error or log entry.
* **Strict privacy & Silo contract compliance:** Never transmit `TrackerVersion.library_root` (server filesystem paths) to Miru. Forward `TrackerReporter.email` only when populated by Silo. Disable HTTP automatic redirects (`http.ErrUseLastResponse`) so credentials are never forwarded across redirects.
* **Exact Miru ADR-006 HMAC signing:** Issue tracker endpoints (`/api/v1/webhooks/inbound/{endpointId}/issue-tracker/*`) bind the request target (`"<ts>.<METHOD> <path_and_query>." + rawBody`); generic event push (`POST /api/v1/webhooks/inbound/{endpointId}`) signs `"<ts>." + rawBody`.
* **Pinned dependencies & releases:** Pin `github.com/Silo-Server/silo-plugin-sdk` to tagged semver releases (never local `replace` directives). Pin all third-party GitHub Actions by commit SHA with a version comment.

## 3. Commits & Releases

[Conventional Commits](https://www.conventionalcommits.org/), enforced locally by the `commit-msg` hook (`git config core.hooksPath .githooks`). Commit subjects become the release notes, so write them for a reader of the release.

Versions follow the rules shared by all hononeko repositories in [`hononeko/actions`](https://github.com/hononeko/actions):

* A `!` in the header (`feat!:`) or a `BREAKING CHANGE:` footer gives a **major** release.
* `feat:` gives a **minor** release.
* `docs:` and `test:` give no release.
* Every other type gives a **patch** release.

## 4. Repository Structure

```text
.
├── .githooks/
│   └── commit-msg                      # Conventional Commits check
├── cmd/
│   ├── gen-catalog/                    # Silo third-party plugin catalog JSON generator
│   └── silo-plugin-miru/               # Entrypoint & embedded manifest.json
├── docs/architecture/
│   └── adr-001-plugin-architecture.md  # Plugin architecture & contract ADR
├── internal/                           # Config, Miru HTTP client, tracker & event handlers
├── AGENTS.md                           # This file
└── README.md
```
