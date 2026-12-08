# Codebase Navigation Map

## `cmd/agy2http/`
- **Responsibility**: Application entrypoint, environment variable parsing, HTTP server initialization, and graceful shutdown (`SIGINT`/`SIGTERM`).
- **Entry / Key Files**:
  - [cmd/agy2http/main.go](cmd/agy2http/main.go) — `main()` entrypoint, reads `AGY2HTTP_*` env vars, wires `server.New(...)`, and starts `http.Server`.
- **Dependencies**: Standard library (`net/http`, `os/signal`, `log/slog`), internal package `github.com/kanggara75/agy2http/internal/server`.
- **Consumers**: `systemd` service (`agy2http.service`) on host `vivo`, or local development via `air` ([.air.toml](.air.toml)).

## `internal/server/`
- **Responsibility**: HTTP routing, Bearer token authentication, workspace sandboxing, two-tier concurrency control, and `agy` CLI process execution.
- **Entry / Key Files**:
  - [internal/server/server.go](internal/server/server.go) — `Server`, `Config`, `Handler()`, `authMiddleware`, `handleHealthz`, `handleModels`, `handleChatCompletions`, `handlePrompt`.
  - [internal/server/server_test.go](internal/server/server_test.go) — Unit tests using `httptest` and mock `agy` shell scripts.
- **Dependencies**: Standard library only (`net/http`, `os/exec`, `crypto/subtle`, `sync`, `encoding/json`, `log/slog`).
- **Consumers**: `cmd/agy2http/main.go`.
- **External Integrations**: Local `agy` CLI binary (`AGY2HTTP_BIN`, default `agy`).

## Root Configuration & Documentation
- **Key Files**:
  - [go.mod](go.mod) — Go module definition (`github.com/kanggara75/agy2http`, Go 1.27.4).
  - [.air.toml](.air.toml) — Live-reload configuration building `./cmd/agy2http`.
  - [agy2http.postman_collection.json](agy2http.postman_collection.json) — Postman Collection v2.1 for `/healthz`, `/v1/prompt`, and `/v1/chat/completions`.
  - [BRD.md](BRD.md), [FSD.md](FSD.md), [GUIDE.md](GUIDE.md) — Business requirements, functional specification, and operations guide.
