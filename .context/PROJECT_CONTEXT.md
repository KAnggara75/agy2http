# Project Context

## Project Purpose
`agy2http` bridges the local Google Antigravity (`agy`) CLI to a RESTful HTTP/JSON API so distributed services (K3s Pods like Hermes Agent, n8n, and external webhooks) can invoke `agy` non-interactively while preserving local OAuth session state on host `vivo`.

## System Boundary
- **In-Scope**: HTTP API (`/healthz`, `/v1/prompt`, `/v1/chat/completions`, `/v1/models`), Bearer token auth, per-session locking, global concurrency semaphore, workspace sandboxing.
- **Out-of-Scope**: Web UI, external chat history database, headless OAuth login automation, multi-node clustering.

## Main Actors
- **Platform Owner**: Manages `agy2http.service` and OAuth login on `vivo`.
- **Internal K3s Services**: Call `agy2http` over Tailscale (`agy2http.ai.svc.cluster.local:8085`).
- **External API Consumers**: Call `agy2http` via Cloudflare Tunnel + Zero Trust Access.

## Runtime Environment & Constraints
- **Language / Runtime**: Go (`go.mod` specifies `go 1.27.4`), zero third-party dependencies.
- **Host**: Linux (`vivo`) via `systemd`; local dev on macOS/Linux.
- **Timeouts**: Default `85s` execution timeout to stay under Cloudflare Tunnel's `100s` limit.
