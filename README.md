# Cineforgarr (Go pre-alpha)

Cineforgarr is an early-stage media discovery and organization application.
This publication candidate contains the Go service and its web client from
the `go-main` development line. It intentionally excludes the legacy Python
application, private development notes, operational configurations, and
history.

## Components

- Go service: `next/` (Go 1.26)
- Web client: `next/web/` (Node.js 22)

## Local checks

From the repository root:

```sh
cd next/web
npm ci
npm test
npm run build
cd ..
go test -short ./internal/...
go build ./cmd/...
go vet ./...
```

Build the web client first so the Go service embeds the current, rights-cleared
static bundle.

The CI workflow runs these checks on standard GitHub-hosted runners. It does
not deploy, publish releases, or connect to production services.

## License and third-party notices

The project is licensed under GNU Affero General Public License v3.0; see
[`LICENSE`](LICENSE). Third-party dependency and font notices are collected
in [`THIRD_PARTY_NOTICES.md`](THIRD_PARTY_NOTICES.md). Bundled artwork and
branding are excluded from this candidate pending confirmation of
redistribution rights.

This is pre-alpha software; interfaces and behavior may change.
