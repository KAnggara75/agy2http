# System Architecture

## 1. Component Architecture
`agy2http` is a single-binary Go HTTP bridge running natively on host `vivo` (`CONFIRMED` via [cmd/agy2http/main.go](cmd/agy2http/main.go) and [FSD.md](FSD.md)).

```mermaid
flowchart LR
    K3s["K3s Pods (Tailscale)"] --> HTTP["agy2http HTTP Server"]
    CF["Cloudflare Tunnel (127.0.0.1)"] --> HTTP
    HTTP --> Auth["authMiddleware (Bearer)"]
    Auth --> Handlers["/v1/prompt, /v1/chat/completions, /v1/models"]
    Handlers --> Lock["Per-Conversation Mutex + Global Semaphore"]
    Lock --> Exec["exec.CommandContext (agy CLI)"]
    Exec --> OAuth["Local OAuth State (~/.gemini/)"]
```

## 2. Request & Data Flow
1. **Ingress**: `http.Server` listens on `AGY2HTTP_ADDR` (default `127.0.0.1:8085`).
2. **Auth**: `GET /healthz` is unauthenticated; `/v1/*` endpoints pass through `authMiddleware` using `crypto/subtle.ConstantTimeCompare` (bypassed if `AGY2HTTP_API_KEY` is empty).
3. **Validation & Sandbox**: `work_dir` is cleaned via `filepath.Clean` and verified to stay within `AGY2HTTP_WORKDIR` (`400 Bad Request` on traversal).
4. **Execution**:
   - `GET /v1/models` runs `agy models` and parses stdout into OpenAI `list` format (filtering out `Fetching...` status lines).
   - `POST /v1/prompt` and `POST /v1/chat/completions` invoke `agy --output-format json --disable-slash-commands [--resume <conversation_id>] -p <prompt>`.
5. **Output Parsing**: Locates the first `{` byte in `stdout` to tolerate leading diagnostic warnings, then unmarshals into `AgyCLIOutput`.

## 3. Concurrency & Resource Management
- **Tier 1 (Per-Conversation Mutex)**: `sync.Map` (`convLocks`) maps `conversation_id` to `*sync.Mutex` to serialize concurrent requests for the same session.
- **Tier 2 (Global Semaphore)**: Buffered channel `sem` (default capacity `3`, configurable via `AGY2HTTP_MAX_CONCURRENT`) with a 5-second acquire timeout returning `429 Too Many Requests`.
- **Timeouts**: `exec.CommandContext` uses `AGY2HTTP_TIMEOUT_SEC` (default `85s`); `http.Server.WriteTimeout` is `execTimeout + 10s`.

## 4. Error Handling & Observability
- **OAuth Expiration**: Scans `stderr` + `stdout` for `login`, `oauth`, or `unauthenticated` and returns `401 Unauthorized` (`oauth_session_expired`).
- **Logging**: Structured `log/slog` logs startup `agy --version`, `cmd_bin`, `cmd_args`, `conversation_id`, `work_dir`, `duration_s`, and errors.
