# Project TODO & Technical Debt

## 1. Immediate Tasks
- [ ] Merge [PR #14](https://github.com/KAnggara75/agy2http/pull/14) (`feat/persistent-worker-pool`) into `main` to enable `stream-json` persistent workers by default.

## 2. Existing Code Annotations (TODO / FIXME)
_None found in `cmd/` or `internal/`._

## 3. Technical Debt & Structural Improvements
- [ ] Add TTL/eviction for `convLocks` and `prefixToConv` `sync.Map` entries in [internal/handler/handler.go](internal/handler/handler.go) for long-running high-traffic deployments.
- [ ] Add idle timeout eviction for warm workers in `workerPool` (once PR #14 is merged) to reclaim ~175–256 MB RAM per idle worker.
