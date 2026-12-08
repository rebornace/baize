[中文](./getting-started.md) | **English**

# Getting started: build, test, contribute

## Environment

| Component | Version | Notes |
|-----------|---------|--------|
| Go | **1.27.3** | Matches [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml) |
| Node.js | 22 | Only for `web/chat` CI / local checks |

## Go

From the repo root:

```bash
go vet ./...
test -z "$(gofmt -l .)"   # On Windows PowerShell, run gofmt -l . and check for output
go build ./...
go test -count=1 ./...
```

### Lint (Go)

Local runs must match CI (full suite):

```bash
go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0
golangci-lint run ./... --timeout=5m
```

Integration tests that need Postgres / MySQL may use `BAIZE_TEST_PG_DSN` / `BAIZE_TEST_MYSQL_DSN` (CI injects matching services).

## Frontend (`web/chat`)

```bash
cd web/chat
npm ci
npm run lint
npm test
npx tsc --noEmit
```

## Run locally

Copy `.env.example` to `.env` at the repo root. A model key is optional: the process starts without one; add models under Settings → Models. Set `BAIZE_SETTINGS_KEY` if you want encrypted settings at rest.

- Windows: `.\serve.cmd`
- Unix: `./scripts/serve.sh`

When `web/chat` sources are newer than `internal/ui/dist`, the launcher runs `npm run build` first (Chat UI is `go:embed`'d), then `go build`. Skip UI: `-SkipUI` / `BAIZE_SKIP_UI=1`; force rebuild: `-ForceUI` / `BAIZE_FORCE_UI=1`. On Windows the script prefers `npm.cmd` so Node's `npm.ps1` does not mis-parse `& npm run build` as `pm`.

`go.mod` requires Go 1.27.3. The launcher reads its `go` / `toolchain` directives and switches `GOTOOLCHAIN` to the declared version when the local SDK is older. If a manual `go build` fails with `go.mod requires go >= … (running go …; GOTOOLCHAIN=local)`, set `GOTOOLCHAIN=auto` or unset it.

Uses `configs/config.yaml` by default; to override, copy it to `configs/config.local.yaml` (git-ignored) and pass `-config`. More deploy detail: [Deployment](./deployment.en.md) ([中文](./deployment.md)).

## Directory map (contributors)

| Path | Role |
|------|------|
| `internal/api/` | HTTP control plane; `server.go` registers routes; handlers split by domain (incl. `server_runs.go` / `server_runs_exec.go`) |
| `web/chat/src/api/` | Browser client; `api.ts` is a barrel; settings under `api/settings/*` |
| `web/chat/src/pages/chat/` | Chat page hooks/components; entry `pages/ChatPage.tsx` |
| `web/chat/src/pages/` | Settings entry pages; Tools/Models/MCP Export split into subdirs (e.g. `pages/tools/`) |
| `internal/run/` | Run engine; `engine.go` entry/loop; step/stream helpers in `engine_*.go` |
| `internal/store/` | Persistence; SQLite by default, plus `postgres` / `mysql` / `memory`; entity SQL split by dialect |

## Contributing

1. Branch from `main`, open a PR into `main`.
2. Keep `gofmt` / `go vet` / `go test` and frontend lint, test, `tsc` aligned with CI.
3. Design discussion via Issue / PR; do not park undelivered roadmaps in public docs.
