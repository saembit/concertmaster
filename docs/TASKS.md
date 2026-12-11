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
- [x] M0.7 Config: flags with `CM_` env fallbacks, plus YAML files keyed by flag name (`~/.config/cm/server.yaml`, `chair.yaml`, or `--config`); done in M2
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

## M2: Agents

### Score and engine
- [x] M2.1 Sections take `prompt`, `model` and `permissions` (`read_only`, `edit` default, `full`); agent instruments require a prompt, templates are checked at validate time
- [x] M2.2 Perform time params (`cm perform -p task=...`), read in prompts as `{{ .Params.task }}`; names and sizes validated
- [x] M2.3 Failure feedback: a retry or an `on_fail.goto` loop renders the failing output into the next prompt (`{{ .Feedback }}`, appended automatically when the template doesn't use it)
- [x] M2.4 Usage: every run appends a `usage_events` row (tokens in, out, cache read, cache write, cost, model, duration, exit reason); parts and performances show totals
- [x] M2.5 Diff motif: chairs report what a part changed; stored per attempt in `diffs`, read with `cm diff <part-id>`
- [x] M2.6 Rate limits: `rate_limited` requeues with `not_before` (provider hint, else 5m, 15m, 60m) on the infra budget, so quota waits don't spend `max_attempts`

### Instruments
- [x] M2.7 `acp` runner over `github.com/coder/acp-go-sdk`: initialize, session/new, model config option, one prompt turn, session/cancel with grace, process group kill
- [x] M2.8 ACP client: permission requests answered from the section policy, file reads and writes confined to the workdir (symlinks resolved), elicitations declined, terminals not offered
- [x] M2.9 Headless CLI fallbacks: `claude -p --output-format stream-json` and `codex exec --json`, prompt on stdin, usage and errors parsed from the stream
- [x] M2.10 Agent selection per chair: `auto` (ACP adapter if on PATH, else CLI), `acp`, `cli`, `off`; overrides in the chair config `agents:` block
- [x] M2.11 Model selection: ACP model config option when offered, else `ANTHROPIC_MODEL` for claude-code; `--model`/`-m` for the CLIs

### Chair and server
- [x] M2.12 Long-poll lease (`wait_seconds`, max 25s, chairs ask for at most 20s so a lease never races the 30s client timeout); waiters wake on any queue change and end at once on server shutdown
- [x] M2.13 Chairs wait for a free slot instead of polling when full
- [x] M2.14 Diff capture through a separate git dir under the work root (`.cm-snapshots/`), so a repo the section checks out is never touched; `--no-diffs`, `--max-diff-bytes`

### CLI
- [x] M2.15 `--config` for `server`, `chair`, `dev`; precedence flag, then `CM_` env, then file, then default; unknown keys are errors; warns on group or world readable files
- [x] M2.16 `cm diff`, `cm perform -p`, usage and diff columns in `cm get`
- [x] M2.17 `examples/scores/fix-issue.yaml`, `examples/config/{server,chair}.yaml`

### Tests
- [x] M2.18 Fake ACP agent (the test binary re-execs itself) covering a working turn, policies, workdir escape, cancel, timeout, agent death, rate limit, model env fallback
- [x] M2.19 Fake `claude` and `codex` scripts covering success, error results, missing results, rate limits and usage parsing
- [x] M2.20 End to end: agent section with params, then a shell check; diff and usage reach `cm get` and `cm diff`
- [x] M2.21 Opt in live handshake against a real adapter: `CM_LIVE_ACP=claude-code-acp go test -run LiveACP ./internal/instrument/` (no prompt, no tokens)

## Notes from M2

- ACP Go SDK: `github.com/coder/acp-go-sdk` v0.20.0 (Apache-2.0), which closes architecture open question 1
- `claude-code-acp` handshakes fine but offers no model config option, hence the `ANTHROPIC_MODEL` fallback
- Parts of one performance running at once on one chair share a workdir, so their diffs can include each other's edits; per part worktrees come with the M3 git relay
- Parts never see `CM_CHAIR_TOKEN`, `CM_OPERATOR_TOKEN` or `CM_TOKEN`; the rest of the chair's environment still passes through, and a full scrub plus per part credentials is M3 security work
- Review fixes:
  - **Nested repositories.** Diffs follow edits inside repositories cloned into the workdir, which get their own snapshot.
  - **Reruns of one attempt.** A rerun after an interruption or a rate limit keeps the first run's edits in its diff.
  - **Agent self-cancel.** An agent that cancels its own turn fails, so the part retries instead of being cancelled.
  - **Rate limit detection.** Rate limits are read only from provider errors and stderr, never from the model's text, and reset hints are parsed (`|<epoch>`, "try again in 2h 13m").
  - **Rate limit budget.** Rate limits have their own budget of 8 waits.
  - **Path checks.** ACP tool calls naming a path outside the workdir are denied.
  - **Agent wait.** Waiting on an ACP agent is bounded.
  - **Long poll.** The long poll stays under the client timeout.
  - **Codex.** Transient codex errors followed by a completed turn count as success.
  - **Migration 0002.** It rolls back cleanly.
- Known gap: usage from a run whose lease was lost is dropped with its result; recording it needs an unfenced usage report (M4 analytics)
- Coverage across packages: 84% (`make cover`)

## Deferred from M0/M1 on purpose
- `sqlc`: hand-written SQL behind `Store` until the query count justifies it (it also needs cgo for its parser)
- TLS, mTLS, enrollment tokens: M3 and v1
- Git workspace transport: M3
