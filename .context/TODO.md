# Project TODO & Technical Debt

## 1. Immediate Tasks
_No urgent blocking tasks identified._

## 2. Existing Code Annotations (TODO / FIXME)
_None found in `cmd/` or `internal/`._

## 3. Technical Debt & Structural Improvements
- [ ] Refactor `handlePrompt` and `handleChatCompletions` in [internal/server/server.go](internal/server/server.go) to share a single `executeAgy` helper and `resolveWorkDir` helper to eliminate duplicated execution/error-handling logic.
- [ ] Consider passing `model` flag to `agy` CLI in `handleChatCompletions` if `agy` supports `--model` selection.
