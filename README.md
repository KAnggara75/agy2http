# agy2http

Lightweight Go HTTP-to-CLI bridge for `agy` (Google Antigravity CLI), exposing OpenAI-compatible endpoints (`/v1/models`, `/v1/chat/completions`) and a health check (`/healthz`) with zero third-party runtime dependencies.

---

## Features

- **OpenAI-Compatible API**: `GET /v1/models` and `POST /v1/chat/completions`.
- **Bearer Token Auth**: Constant-time token comparison (`crypto/subtle`) on all `/v1/*` endpoints when `AGY2HTTP_API_KEY` is set.
- **Two-Tier Concurrency Control**:
  - Per-`conversation_id` mutex (`sync.Map`) to prevent session state corruption.
  - Global worker semaphore (`AGY2HTTP_MAX_CONCURRENT`, default `3`) with a 5s acquire timeout (`429 Too Many Requests`).
- **Workspace Sandboxing**: Validates `work_dir` stays within `AGY2HTTP_WORKDIR`.
- **Fast-Fail OAuth Detection**: Detects `agy` interactive login prompts, prevents browser popups (`BROWSER=true`), cancels the process immediately, and returns `401 Unauthorized`.

---

## Build & Run

```bash
# Run tests
go test -v ./...

# Run vet
go vet ./...

# Build binary
go build -ldflags="-s -w" -o agy2http ./cmd/agy2http

# Run
./agy2http
```

---

## Environment Variables

| Variable | Default | Description |
| :--- | :--- | :--- |
| `AGY2HTTP_ADDR` | `127.0.0.1:8085` | HTTP server bind address and port. |
| `AGY2HTTP_BIN` | `agy` | Path or binary name of `agy` CLI. |
| `AGY2HTTP_WORKDIR` | `/var/lib/agy2http/workspaces` | Base sandbox directory for `work_dir`. |
| `AGY2HTTP_API_KEY` | `""` (empty) | Bearer token for `/v1/*` endpoints. Auth is bypassed if empty. |
| `AGY2HTTP_MAX_CONCURRENT` | `3` | Maximum concurrent `agy` processes. |
| `AGY2HTTP_TIMEOUT_SEC` | `180` | Execution timeout per request in seconds (`WriteTimeout` = `timeout + 10s`). |

---

## Authentication

All `/v1/*` endpoints require the `Authorization` header when `AGY2HTTP_API_KEY` is configured:

```http
Authorization: Bearer <AGY2HTTP_API_KEY>
```

**`401 Unauthorized` (Invalid or missing token):**
```json
{
  "error": "unauthorized"
}
```

---

## API Reference

### 1. Health Check — `GET /healthz`

Checks whether `AGY2HTTP_BIN` is available and executable. Does not require authentication.

**Request:**
```bash
curl -s http://127.0.0.1:8085/healthz
```

**Response `200 OK`:**
```json
{
  "status": "ok"
}
```

**Response `503 Service Unavailable`:**
```json
{
  "status": "error",
  "reason": "agy binary not found"
}
```

---

### 2. List Models — `GET /v1/models`

Executes `agy models` and returns available models in OpenAI `list` format.

**Request:**
```bash
curl -s http://127.0.0.1:8085/v1/models \
  -H "Authorization: Bearer <AGY2HTTP_API_KEY>"
```

**Response `200 OK`:**
```json
{
  "object": "list",
  "data": [
    {
      "id": "gemini-4-neon-high",
      "object": "model",
      "created": 1733660254,
      "owned_by": "agy",
      "name": "Gemini 4 Neon (High)"
    },
    {
      "id": "gemini-4-carbon-low",
      "object": "model",
      "created": 1733660254,
      "owned_by": "agy",
      "name": "Gemini 4 Carbon (Low)"
    }
  ]
}
```

**Response `502 Bad Gateway`:**
```json
{
  "error": {
    "message": "failed to list models from agy",
    "type": "server_error",
    "code": "agy_models_failed"
  }
}
```

---

### 3. Chat Completions — `POST /v1/chat/completions`

OpenAI-compatible chat completion endpoint backed by `agy --output-format json --disable-slash-commands --model <model> [--resume <conversation_id>] -p <prompt>`.

#### Request Body

| Field | Type | Required | Description |
| :--- | :--- | :--- | :--- |
| `model` | `string` | **Yes** | Valid model ID from `GET /v1/models` (e.g. `gemini-4-carbon-low`). |
| `messages` | `array` | **Yes** | List of `{ "role": "user" \| "system" \| "assistant", "content": "..." }` objects. At least one non-empty `content` is required. |
| `conversation_id` | `string` | No | Session UUID from a previous response to resume context (`--resume`). |
| `work_dir` | `string` | No | Working directory inside `AGY2HTTP_WORKDIR`. Defaults to `AGY2HTTP_WORKDIR`. |

**Request:**
```bash
curl -s -X POST http://127.0.0.1:8085/v1/chat/completions \
  -H "Authorization: Bearer <AGY2HTTP_API_KEY>" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gemini-4-carbon-low",
    "messages": [
      {
        "role": "user",
        "content": "Sebutkan 1 angka acak antara 1-100."
      }
    ]
  }'
```

#### Response `200 OK`

```json
{
  "id": "chatcmpl-db07e72f-d669-4e75-b4a6-905c95117fef",
  "object": "chat.completion",
  "created": 1733660372,
  "model": "gemini-4-carbon-low",
  "choices": [
    {
      "index": 0,
      "message": {
        "role": "assistant",
        "content": "Angka acaknya adalah **42**."
      },
      "finish_reason": "stop"
    }
  ],
  "usage": {
    "prompt_tokens": 15800,
    "completion_tokens": 120,
    "total_tokens": 15920
  },
  "conversation_id": "db07e72f-d669-4e75-b4a6-905c95117fef"
}
```

#### Error Responses

**`400 Bad Request` — Empty or Invalid `model`:**
```json
{
  "error": {
    "message": "/chat/completions: Invalid model name passed in model=bad-model. Call `/v1/models` to view available models for your key.",
    "type": "invalid_request_error",
    "param": null,
    "code": "400",
    "provider_specific_fields": {
      "error": "/chat/completions: Invalid model name passed in model=bad-model. Call `/v1/models` to view available models for your key."
    }
  }
}
```

**`400 Bad Request` — Invalid JSON:**
```json
{
  "error": {
    "message": "invalid json payload",
    "type": "invalid_request_error"
  }
}
```

**`400 Bad Request` — Empty `messages`:**
```json
{
  "error": {
    "message": "messages must contain at least one non-empty content",
    "type": "invalid_request_error"
  }
}
```

**`400 Bad Request` — `work_dir` outside sandbox:**
```json
{
  "error": {
    "message": "work_dir must be inside allowed base workspace",
    "type": "invalid_request_error"
  }
}
```

**`401 Unauthorized` — `agy` OAuth session expired:**
```json
{
  "error": {
    "message": "agy requires interactive OAuth re-authentication on host",
    "type": "authentication_error",
    "code": "oauth_session_expired"
  }
}
```

**`429 Too Many Requests` — Concurrency limit reached (5s wait timeout):**
```json
{
  "error": {
    "message": "server busy, max concurrent agy processes reached",
    "type": "rate_limit_error",
    "code": "server busy, max concurrent agy processes reached"
  }
}
```

**`500 Internal Server Error` — Workspace initialization failed:**
```json
{
  "error": {
    "message": "workspace initialization failed",
    "type": "server_error"
  }
}
```

**`502 Bad Gateway` — `agy` execution failed / invalid output:**
```json
{
  "error": {
    "message": "<stderr or error detail>",
    "type": "server_error",
    "code": "agy_execution_failed"
  }
}
```
