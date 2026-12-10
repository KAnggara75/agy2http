# Architecture Decision Records (ADRs)

## ADR-001: Native Host Execution via `systemd` Instead of Containerization

- **Status**: Accepted
- **Date**: 2026-12-08
- **Source**: [BRD.md](BRD.md) & [GUIDE.md](GUIDE.md)
- **Context**: `agy` CLI relies on browser-based OAuth with stateful refresh token rotation in local host storage (`~/.gemini/`). Running it in stateless Kubernetes Pods risks `401` / `invalid_grant` errors and session corruption on NFS.
- **Decision**: Run `agy2http` natively as a `systemd` service on host `vivo` and expose it to K3s via Tailscale and to external clients via Cloudflare Tunnel.
- **Consequences**: Preserves OAuth token rotation reliability; locks execution to single-host `vivo`.

## ADR-002: Standard Library Only (`net/http` + `os/exec`)

- **Status**: Accepted
- **Date**: 2026-12-08
- **Source**: [go.mod](go.mod) & [FSD.md](FSD.md)
- **Context**: Keep the binary lightweight, dependency-free, and easy to audit.
- **Decision**: Use Go 1.22+ `net/http.ServeMux` method routing and `os/exec.CommandContext` without shell wrappers (`sh -c`).
- **Consequences**: Zero external runtime dependencies; eliminates shell injection risks.

## ADR-003: Dual API Surface (Native `/v1/prompt` + OpenAI-Compatible `/v1/chat/completions` & `/v1/models`)

- **Status**: Accepted
- **Date**: 2026-12-08
- **Source**: [internal/server/server.go](internal/server/server.go)
- **Context**: Clients such as Hermes Agent and standard OpenAI SDK consumers expect `/v1/chat/completions` and `/v1/models`, while `FSD.md` specifies `/v1/prompt`.
- **Decision**: Support both `/v1/prompt` and OpenAI-compatible `/v1/chat/completions` + `/v1/models` on the same server.
- **Consequences**: Seamless integration with OpenAI-compatible tooling while preserving backward compatibility.


## ADR-004: OpenAI-Compatible API Only (Removal of `/v1/prompt`)

- **Status**: Accepted
- **Date**: 2026-12-08
- **Source**: Developer decision & [internal/handler/handler.go](internal/handler/handler.go)
- **Context**: Maintaining a custom `/v1/prompt` endpoint alongside OpenAI-standard `/v1/chat/completions` and `/v1/models` added unnecessary surface area.
- **Decision**: Remove `POST /v1/prompt` and standardize exclusively on OpenAI-compatible `/v1/chat/completions` and `/v1/models` (plus `/healthz`). Supersedes ADR-003.
- **Consequences**: Cleaner API surface aligned with Hermes Agent and standard OpenAI clients.

## ADR-005: Headless Sandboxing & Hermes Agent Compatibility

- **Status**: Accepted
- **Date**: 2026-12-10
- **Source**: [REPORT.md](REPORT.md) & PRs #6, #7, #8, #9, #10
- **Context**: Default `agy` CLI settings allow shell/file/MCP tools (`always-proceed`), while Hermes Agent sends full `messages[]` without `conversation_id` and expects `stream: true` SSE.
- **Decision**: Enforce `--sandbox` + hardened `--settings` (`strict`/`plan`, `deny` tools) with `denied_actions` fallback, add SHA-256 history prefix hashing for `--resume`, support SSE `chat.completion.chunk` streaming, cache `/v1/models` for 5m, and default to `/var/lib/agy2http/workspaces` + `180s` timeout.
- **Consequences**: Prevents RCE via HTTP, enables prompt caching for Hermes, and reduces `/v1/models` latency.
