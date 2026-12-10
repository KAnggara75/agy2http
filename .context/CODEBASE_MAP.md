# Codebase Navigation Map

## `cmd/agy2http/`
- **Responsibility**: Application entrypoint, environment variable parsing, HTTP server initialization, and graceful shutdown (`SIGINT`/`SIGTERM`).
- **Entry / Key Files**:
  - [cmd/agy2http/main.go](cmd/agy2http/main.go) — `main()` entrypoint, reads `AGY2HTTP_*` env vars, wires `handler.New(...)`, and starts `http.Server`.
- **Dependencies**: Standard library (`net/http`, `os/signal`, `log/slog`), internal package `github.com/kanggara75/agy2http/internal/handler`.
- **Consumers**: `systemd` service (`agy2http.service`) on host `vivo`, or local development via `air` ([.air.toml](.air.toml)).

## `internal/dto/`
- **Responsibility**: Request and response Data Transfer Objects (DTOs) for OpenAI-compatible endpoints and `agy` CLI output.
- **Entry / Key Files**:
  - [internal/dto/openai.go](internal/dto/openai.go) — `OpenAIChatMessage`, `OpenAIChatRequest`, `OpenAIChatChoice`, `OpenAIUsage`, `OpenAIChatResponse`, `OpenAIModel`, `OpenAIModelsResponse`, `OpenAIChatChunkDelta`, `OpenAIChatChunkChoice`, `OpenAIChatChunkResponse`.
  - [internal/dto/prompt.go](internal/dto/prompt.go) — `ChatRequest`, `AgyCLIOutput` (including `DeniedActions`).
- **Dependencies**: None.
- **Consumers**: `internal/handler/`.

## `internal/handler/`
- **Responsibility**: HTTP routing, Bearer token authentication, workspace sandboxing, two-tier concurrency control, `agy` CLI execution, and per-endpoint handlers.
- **Entry / Key Files**:
  - [internal/handler/handler.go](internal/handler/handler.go) — `Handler`, `Config`, `New`, `Routes()`, `authMiddleware`, `resolveWorkDir`, `executeAgy`, `hashMessagesPrefix`, `ensureHardenedSettingsFile`, `authDetectWriter`.
  - [internal/handler/health.go](internal/handler/health.go) — `Healthz` (`GET /healthz`).
  - [internal/handler/models.go](internal/handler/models.go) — `Models` (`GET /v1/models`) with 5-minute in-memory TTL cache.
  - [internal/handler/chat_completions.go](internal/handler/chat_completions.go) — `ChatCompletions` (`POST /v1/chat/completions`) with history prefix hashing, `--model` validation, and SSE streaming (`stream: true`).
  - [internal/handler/handler_test.go](internal/handler/handler_test.go) — Unit tests using `httptest` and mock `agy` shell scripts.
- **Dependencies**: Standard library (`net/http`, `os/exec`, `crypto/subtle`, `crypto/sha256`, `sync`, `syscall`, `encoding/json`, `log/slog`), `internal/dto`.
- **Consumers**: [cmd/agy2http/main.go](cmd/agy2http/main.go).
- **External Integrations**: Local `agy` CLI binary (`AGY2HTTP_BIN`, default `agy`).

## Root Configuration & Documentation
- **Key Files**:
  - [go.mod](go.mod) — Go module definition (`github.com/kanggara75/agy2http`, Go 1.27.4).
  - [.air.toml](.air.toml) — Live-reload configuration watching `cmd/` and `internal/`.
  - [agy2http.postman_collection.json](agy2http.postman_collection.json) — Postman Collection v2.1 for `/healthz`, `/v1/models`, and `/v1/chat/completions`.
  - [README.md](README.md) — Complete API and setup documentation.
  - [REPORT.md](REPORT.md) — QA technical assessment and benchmarks.
