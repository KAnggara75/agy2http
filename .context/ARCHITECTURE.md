# System Architecture

## 1. Component Architecture
`agy2http` is a single-binary Go HTTP bridge running natively on host `vivo` (`CONFIRMED` via [cmd/agy2http/main.go](cmd/agy2http/main.go)).

```mermaid
flowchart LR
    K3s["K3s Pods / Hermes (Tailscale)"] --> HTTP["agy2http HTTP Server"]
    CF["Cloudflare Tunnel (127.0.0.1)"] --> HTTP
    HTTP --> Auth["authMiddleware (Bearer)"]
    Auth --> Routes["/healthz, /v1/models, /v1/chat/completions"]
    Routes --> Lock["Per-Conversation Mutex + Global Semaphore"]
    Lock --> Exec["exec.CommandContext (agy --sandbox --settings)"]
    Exec --> OAuth["Local OAuth State (~/.gemini/)"]
```

## 2. Request & Data Flow
1. **Ingress**: `http.Server` listens on `AGY2HTTP_ADDR` (default `127.0.0.1:8085`).
2. **Auth**: `GET /healthz` is unauthenticated; `/v1/*` endpoints pass through `authMiddleware` using `crypto/subtle.ConstantTimeCompare` (bypassed if `AGY2HTTP_API_KEY` is empty).
3. **Validation & Sandbox**: `model` is required (`400` if empty or unrecognized); `work_dir` is cleaned via `filepath.Clean` and verified to stay within `AGY2HTTP_WORKDIR` (`400` on traversal).
4. **Execution**:
   - `GET /v1/models` returns cached models (5m TTL) or runs `agy models` and parses stdout into OpenAI `list` format.
   - `POST /v1/chat/completions` resolves `conversation_id` (or computes SHA-256 of non-system `messages[]` prefix for `--resume`), invokes `agy --output-format json --disable-slash-commands --sandbox --model <model> --settings <hardened> [--resume <conversation_id>] -p <prompt>`, and returns JSON or SSE (`stream: true`).
5. **Output Parsing**: Locates the first `{` byte in `stdout` to tolerate leading diagnostic warnings, unmarshals into `AgyCLIOutput`, and applies `denied_actions` fallback if `response == ""`.

## 3. Concurrency & Resource Management
- **Tier 1 (Per-Conversation Mutex)**: `sync.Map` (`convLocks`) maps `conversation_id` to `*sync.Mutex` to serialize concurrent requests for the same session.
- **Tier 2 (Global Semaphore)**: Buffered channel `sem` (default capacity `3`, configurable via `AGY2HTTP_MAX_CONCURRENT`) with a 5-second acquire timeout returning `429 Too Many Requests`.
- **Process Group Cleanup**: `Setpgid: true` with `cmd.Cancel` killing `-cmd.Process.Pid` to prevent orphaned child processes.
- **Timeouts**: `exec.CommandContext` uses `AGY2HTTP_TIMEOUT_SEC` (default `180s`); `http.Server.WriteTimeout` is `execTimeout + 10s`.

## 4. Error Handling & Observability
- **OAuth Expiration**: `authDetectWriter` cancels execution immediately on `"authentication required"` / `"please visit the url to log in"` (with `BROWSER=true`), returning `401 Unauthorized` (`oauth_session_expired`).
- **Logging**: Structured `log/slog` logs startup `agy --version`, `cmd_bin`, redacted `cmd_args`, `conversation_id`, `work_dir`, `duration_s`, and errors.
