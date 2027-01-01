# silo-plugin-miru

Optional [Silo](https://github.com/Silo-Server/silo-server) companion plugin (`hononeko.miru`) for [Miru](https://github.com/hononeko/miru).

## Capabilities

- **Bidirectional Issue Tracking (`issue_tracker.v1` + `IssueTrackerMessages`):** Mirrors Silo reported issues, monotonic status updates (`status_generation`), internal admin notes, and reporter replies with Miru — enabling a complete Seerr-free Silo + Miru requests and issues workflow.
- **Real-Time Event Push (`event_consumer.v1` + `ConfigurationChecks`):** Pushes signed catalog, scan, and playback session wakeups to Miru's ADR-006 inbound webhook receiver with pre-save connection testing.

## Architecture

See [docs/architecture/adr-001-plugin-architecture.md](docs/architecture/adr-001-plugin-architecture.md) for the full design, wire contracts, security boundaries, and phased roadmap.

## Development

```bash
GOWORK=off go vet ./...
GOWORK=off go test -race -count=1 ./...
GOWORK=off go build ./cmd/silo-plugin-miru
```

## License

See [LICENSE](LICENSE).
