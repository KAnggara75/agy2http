# AGENTS.md — `agy2http`

## Project Overview
`agy2http` is a lightweight Go HTTP-to-CLI bridge for `agy` (Google Antigravity CLI), following `golang-standards/project-layout` (`cmd/agy2http/`, `internal/dto/`, `internal/handler/`).

## Baseline Context
- [.context/PROJECT_CONTEXT.md](.context/PROJECT_CONTEXT.md) — Purpose, boundaries, actors, and runtime constraints.
- [.context/ARCHITECTURE.md](.context/ARCHITECTURE.md) — Component diagram, request flow, concurrency, and observability.
- [.context/CODEBASE_MAP.md](.context/CODEBASE_MAP.md) — Module navigation map.
- [.context/DECISIONS.md](.context/DECISIONS.md) — Architecture Decision Records (append-only).
- [.context/TODO.md](.context/TODO.md) — Technical debt and improvements.

## Build & Test Commands
- Run tests: `go test -v ./...`
- Run vet: `go vet ./...`
- Build binary: `go build -ldflags="-s -w" -o agy2http ./cmd/agy2http`

## Delivery Standards
- Conventional Commits (`feat`, `fix`, `refactor`, `docs`, `test`, `chore`, `perf`, `ci`).
- Keep zero third-party runtime dependencies unless explicitly approved.
- Never use `sh -c` when invoking `agy` CLI; always use `exec.CommandContext(ctx, bin, args...)`.
