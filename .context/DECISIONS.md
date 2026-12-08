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
