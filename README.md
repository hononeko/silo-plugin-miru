# silo-plugin-miru

Optional [Silo](https://github.com/Silo-Server/silo-server) companion plugin (`hononeko.miru`) for [Miru](https://github.com/hononeko/miru).

## Capabilities

- **Bidirectional Issue Tracking (`issue_tracker.v1` + `IssueTrackerMessages`):** Mirrors Silo reported issues, monotonic status updates (`status_generation`), internal admin notes, and reporter replies with Miru — enabling a complete Seerr-free Silo + Miru requests and issues workflow.
- **Real-Time Event Push (`event_consumer.v1` + `ConfigurationChecks`):** Pushes signed catalog, scan, and playback session wakeups to Miru's ADR-006 inbound webhook receiver with pre-save connection testing.

Supported platforms: `linux/amd64`, `linux/arm64`, `darwin/arm64`.

## Installation in Silo

### Option 1: Custom Plugin Repository (Recommended)

Adding the `silo-plugin-miru` catalog repository lets Silo verify per-platform SHA-256 checksums, fetch builds for multi-architecture clusters automatically, and surface plugin updates in Silo Admin.

1. In Silo, open **Admin → Plugins → Repositories** and click **Add repository**.
2. Enter:
   - **Display name:** `Miru Companion (hononeko)`
   - **Repository URL:**
     ```text
     https://raw.githubusercontent.com/hononeko/silo-plugin-miru/catalog/manifest.json
     ```
     *(Alternative GitHub Release asset URL, also supported via HTTP redirect: `https://github.com/hononeko/silo-plugin-miru/releases/latest/download/catalog.json`)*
3. Save the repository, open **Admin → Plugins → Catalog**, find **Miru Companion** (`hononeko.miru`), and click **Install**.

### Option 2: Direct Binary Upload (Fallback / Air-Gapped)

1. Download `plugin-<os>-<arch>` for your Silo host platform along with `checksums.txt` from [GitHub Releases](https://github.com/hononeko/silo-plugin-miru/releases).
2. Verify the binary checksum locally:
   ```bash
   sha256sum --check --ignore-missing checksums.txt
   ```
3. In Silo, open **Admin → Plugins** and upload the verified `plugin-<os>-<arch>` binary directly.

> **Note:** Direct uploads are recorded as `unsigned` and do not receive automatic updates from the catalog. Multi-architecture Silo clusters should install via Option 1 so every node can fetch its matching platform binary.

## Manual Pairing with Miru

`silo-plugin-miru` never uses a Miru admin API key or session cookie. All requests are authenticated against a scoped Miru ADR-006 inbound webhook endpoint bound to your Silo server.

### 1. Create a Silo Inbound Webhook Endpoint in Miru

1. In Miru, open **Settings → Media Servers**, select your Silo server, and open its **Inbound Webhooks** settings.
2. Create an inbound webhook endpoint:
   - **Classifier:** `silo`
   - **Allowed topics:** enable **`reported_issues`** (for bidirectional issue tracking) and/or **`library_catalog`** (for real-time catalog & scan wakeups)
   - **Authentication mode:** **`hmac_sha256`** (recommended when `MIRU_ENCRYPTION_KEY` is configured in Miru) or **`bearer_token`**
3. Copy the generated **Endpoint ID** (UUID) and **Webhook Secret**.

### 2. Configure Bidirectional Issue Tracking (Optional)

> Silo permits one active `issue_tracker.v1` connection per server. If you still rely on Seerr as your active Silo issue tracker, skip this step and keep Miru's read-only REST issue sync.

1. In Silo, open **Admin → Settings → Issues → Issue trackers** and click **Add issue tracker**.
2. Select **Miru** (`hononeko.miru`) and fill in:
   - **Base URL:** your Miru instance base URL (for example `https://miru.example.com` or `http://miru:8080`)
   - **API Key:** the Miru **Webhook Secret** from step 1
   - **Miru Inbound Endpoint ID:** the endpoint UUID from step 1
   - **Authentication mode:** match Miru (`hmac_sha256` or `bearer_token`)
   - **Allow private/LAN Miru URLs:** keep enabled if Miru runs on loopback, RFC 1918 LAN, Docker, or Kubernetes internal DNS
3. Click **Test** to verify connectivity against `/api/v1/webhooks/inbound/{endpointId}/issue-tracker/test`, then save.

### 3. Configure Real-Time Event Push (Optional)

1. In Silo, open **Admin → Plugins → Miru Companion → Settings** (`event_push`).
2. Toggle **Enable event push** on and enter:
   - **Miru Base URL:** your Miru instance base URL
   - **Miru Inbound Endpoint ID:** the endpoint UUID from step 1
   - **Miru Webhook Secret:** the webhook secret from step 1
   - **Authentication mode:** match Miru (`hmac_sha256` or `bearer_token`)
   - **Push library & scan changes / Push playback session events:** toggle the categories you want forwarded
   - **Allow private/LAN Miru URLs:** keep enabled for internal/LAN Miru addresses
3. Save. Silo automatically runs the pre-save `TestConfiguration` check (`{"event":"ping","test":true}`) against Miru before applying the configuration.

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
