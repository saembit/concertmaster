# Concertmaster: Task List

Milestones come from [PRD.md](PRD.md) section 10. Design references point at [ARCHITECTURE.md](ARCHITECTURE.md).

Legend: `[ ]` todo, `[x]` done, `[~]` partial (see note).

## M0: Skeleton

Done when: `go build ./...` and `go test ./...` pass, `cm version` prints build info, protos generate, migrations apply.

- [x] M0.1 Go module `github.com/saembit/concertmaster`, MIT `LICENSE`, `README.md`, `.gitignore`, `.editorconfig`
- [~] M0.2 Toolchain pinned: `protoc-gen-go` and `protoc-gen-connect-go` as tool deps in a separate `tools/go.mod` (buf's protobuf pin conflicts with the main module, so `scripts/gen-proto.sh` uses system `protoc` for now); `goose` as a library
- [x] M0.3 `Makefile`: `build`, `test`, `lint`, `gen`, `fmt`, `contracts` (stub)
- [x] M0.4 `cmd/cm` with cobra root, `cm version` (version, commit, date, Go version, flavor via `-ldflags`)
- [x] M0.5 `proto/concertmaster/v1`: `common.proto`, `performance.proto`, `chair.proto`, `score.proto`; `buf.yaml`, `buf.gen.yaml`; generated Go in `gen/`
- [x] M0.6 `internal/store`: `Store` interface, SQLite implementation (`modernc.org/sqlite`, WAL, single writer), goose migrations embedded, `0001_init.sql` with M1 tables
- [~] M0.7 Config: flags with `CM_` env fallbacks are in; the YAML config file (`cm.yaml`, `chair.yaml`) moves to M2
- [x] M0.8 `internal/log`: `slog` setup (text for TTY, JSON otherwise)
- [x] M0.9 CI: GitHub Actions running `make lint test build` on linux/amd64 and darwin/arm64, plus a generated-code drift check
- [x] M0.10 `golangci-lint` config

## M1: Core loop

Done when: `cm dev` runs a server plus a local chair, `cm perform examples/scores/hello.yaml` runs a two-section `shell` → `shell` score to `succeeded`, and killing and restarting the server mid-part still finishes the performance.

### Score
- [x] M1.1 `internal/score`: YAML model (ordered section list with `needs`), parse, validate (unique names, known instruments, acyclic `needs`, `on_fail.goto` targets exist, `max_loops` bound), `version_hash` from normalized YAML
- [x] M1.2 `score.Compile` → `Plan` (sections, deps, ready-set helper), table tests including invalid scores

### Engine
- [x] M1.3 `internal/engine`: performance and part state enums with an allowed-transition table; `Transition` guarded by `WHERE state = :from`, plus a journal row in the same transaction
- [x] M1.4 `StartPerformance`: pin score, insert performance, enqueue root sections; idempotency key
- [x] M1.5 `CompletePart` / `FailPart` with fencing on `(part_id, lease_epoch)`; `Advance` enqueues newly ready sections, applies `on_fail.goto` loops, finishes the performance
- [x] M1.6 `Cancel`

### Scheduler
- [x] M1.7 `internal/scheduler`: `Lease(chair, free_slots, labels, instruments)`: label subset match, priority then FIFO, epoch increment, `lease_expires_at`
- [x] M1.8 `Heartbeat` extends the lease, marks `running`, returns a cancel flag
- [x] M1.9 Reaper loop: expire leases, requeue (attempt + 1) or fail when attempts run out

### Chair
- [x] M1.10 `internal/chair`: lease loop (poll with backoff for M1; long poll in M2), slot accounting, heartbeat goroutine per part, graceful shutdown that finishes or hands back parts
- [x] M1.11 `internal/instrument`: `Instrument` interface, registry, `shell` instrument (process group, SIGTERM then SIGKILL, output capture with a size cap, exit code → result)
- [x] M1.12 Workspace for M1: a per-performance scratch dir on the chair (git transport arrives in M3)

### Server and API
- [x] M1.13 `internal/server`: HTTP/2 cleartext mux, Connect handlers for `PerformanceService` (`Perform`, `Get`, `List`, `Cancel`), `ChairService` (`Lease`, `Heartbeat`, `Complete`), `ScoreService` (`Validate`); `/healthz`, `/readyz`
- [x] M1.14 Auth interceptor: static bearer tokens for M1 (one operator token, one chair token), constant-time compare
- [x] M1.15 Supervisor: errgroup for API, reaper and advancer sweep; clean shutdown on SIGINT/SIGTERM

### CLI
- [x] M1.16 `cm server`, `cm chair`, `cm dev` (both in one process)
- [x] M1.17 `cm perform <score.yaml>`, `cm ps`, `cm get <id>`, `cm cancel <id>`, `cm score validate <file>`; `--json` on all of them
- [x] M1.18 `internal/client`: shared Connect client with token and server URL from flags, env or config

### Tests
- [x] M1.19 Unit tests for score, engine transitions, scheduler matching, fencing, reaper
- [x] M1.20 Integration test: server + chair in process, two-section score reaches `succeeded`
- [x] M1.21 Integration test: restart the server mid-part (same DB); the lease expires or the chair reconnects, and the performance still succeeds
- [x] M1.22 `examples/scores/hello.yaml`

## Notes from M1

- Parts carry a separate `infra_failures` budget (3) for lost leases and chair shutdowns (`EXIT_REASON_INTERRUPTED`), so platform hiccups don't use up `max_attempts`
- Scores use an ordered `sections:` list with `needs:`, not a map; PRD 6.1 is updated to match
- Coverage across packages: 83% (`make cover`)
- Review fixes: the reaper re-checks expiry inside its write so a late heartbeat wins; `on_fail.goto` never starts a second active part for its target and must point upstream; leasing pages past parts no chair can run; a clean shell exit beats a racing cancel and a background child holding stdout; chair result reports are bounded to 15s after shutdown starts

## Deferred from M0/M1 on purpose
- `sqlc`: hand-written SQL behind `Store` until the query count justifies it (it also needs cgo for its parser)
- TLS, mTLS, enrollment tokens: M3 and v1
- Long-poll lease: M2
- Git workspace transport: M3
