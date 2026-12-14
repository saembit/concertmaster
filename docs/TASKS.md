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

## M3: Distributed

### Relay and workspaces
- [x] M3.1 `internal/relay`: bare repo per project behind `git http-backend`, mounted at `/git/`; a pre-receive hook only lets `refs/cm/perf/` move, deletes are refused
- [x] M3.2 Relay auth: chair token fetches and pushes, operator token only fetches; Basic (token as password) or Bearer
- [x] M3.3 Score `workspace: { repo, ref }`, validated so neither can read as a git option; `ext::` and `fd::` refused
- [x] M3.4 The server fetches the workspace into `refs/cm/perf/<perf>/base` before the performance exists, with its own credentials
- [x] M3.5 Inputs at lease: the section's own last success first (so fix loops keep their work), then each need's latest success
- [x] M3.6 Chair workspaces: per project bare cache (`gc.auto=0`), a fresh worktree per attempt borrowing its objects, checkout, merge the rest with `--allow-unrelated-histories`
- [x] M3.7 After the run: commit everything, diff from where the part started, push to `refs/cm/perf/<perf>/parts/<part>/<lease epoch>`, report checkpoint and base
- [x] M3.8 `merge_conflict` fails without a retry and names the files; a workspace failure (git missing, relay down) is retried
- [x] M3.9 Git runs with hooks off, no prompts, no global or system config, fsmonitor and textconv off; only fetch and push get the token, through `GIT_CONFIG_*` env, never argv

### Server and CLI
- [x] M3.10 TLS: `--tls-cert`/`--tls-key` with HTTP/2 over ALPN; a warning for plain HTTP off loopback
- [x] M3.11 `--ca-cert` for a private certificate, used by the CLI, chairs and their git
- [x] M3.12 `FleetService.ListChairs` and `cm chairs`
- [x] M3.13 Migration 0003: workspace and base on performances, checkpoint and base on parts, an index on chair and state

### Tests
- [x] M3.14 Relay: fetch base, push and fetch over HTTP, push guard, bad projects and upstreams
- [x] M3.15 Engine: inputs across a diamond and a loop back, merge conflict not retried, workspace scores need a base
- [x] M3.16 End to end: two chairs with different labels hand a workspace over through the relay; the second part's diff holds only its own change
- [x] M3.17 End to end: a chair cut off mid part loses it to another chair, and its late result is fenced off
- [x] M3.18 End to end: a fan in with conflicting inputs fails once

## Notes from M3

- Git relay: shell out to `git http-backend` (closes architecture open question 2); it is what git itself ships, it does the protocol v2 and pack negotiation, and Go's CGI handler only hands it a minimal environment
- Review fixes:
  - **Token theft through the worktree.** The worktree's git dir lived inside the agent's directory, so an agent could plant `core.fsmonitor` or a filter driver and catch the token when the chair ran `git add`. The git dir now sits outside (`<work root>/.cm-git/`), global config is ignored, and only fetch and push carry the token.
  - **Stale pushes.** A chair that lost its lease could force push over the winner's checkpoint. Refs are now per lease epoch and the relay refuses to move an existing ref.
  - **Upstream reach.** Workspaces fetch over https and ssh only; paths and `file://` need `--allow-local-workspaces`, so a score cannot read other repos on the server's disk.
  - **Half made relay repos.** Setup is reapplied once per project per process under a lock, which also upgrades repos made by an older server.
  - **Perform timeout.** Perform gets a 12 minute client timeout, since it fetches the workspace before answering.
  - **Leftover worktrees.** A chair clears old worktrees when it starts.
  - **Workspace failures.** Relay down or git missing uses the infra budget, not the section's attempts.
  - **Project names.** Checked only where the relay needs them, so names that worked before still work with the relay off.
  - **CA path.** A relative `--ca-cert` is made absolute, since git runs from other directories (found by a TLS smoke run of the real binary).
- Known gaps:
  - Nothing is pruned yet: relay refs per performance, the chair's cache and its refs. Retention and gc are M4 work.
  - A chair token can push to any project's `refs/cm/perf/`; tokens scoped to one lease come with per part credentials in v1.
  - Perform fetches before checking the idempotency key, so a retried Perform can leave an orphan base ref.
  - An agent with `full` permissions runs as the chair's user and can still read the chair's config file; the sandbox (M4) is what closes that.
  - With the relay on, every part runs in a workspace, so a chair without git fails parts (as an infra failure) even for scores with no `workspace`.
- Coverage across packages: 84% (`make cover`)

## M4: Unattended

### Failover, quota, budgets, guards
- [x] M4.1 `fallback: [claude-code]` on agent sections; the lease picks the first instrument in the chain the chair has with quota left, and the section's model only goes to the primary
- [x] M4.2 Quota per instrument, shared by every chair (one account is the common case): a rate limit takes the instrument out everywhere until the hint or backoff, a fallback picks the part up at once, and a part with nothing left waits for the first reset
- [x] M4.3 `budget: { usd, tokens }` per performance, checked after every run; crossing it stops active parts and fails the performance (`budget.exceeded` in the journal)
- [x] M4.4 `--daily-usd` on the server: no leases once the day's recorded spend (UTC) reaches it
- [x] M4.5 Thrash guard: failure signature over the output tail with hashes, durations and long numbers stripped (empty output never counts); the default of 3 stops a streak that spans loops, and `guard: { same_failure: N }` also stops plain retries (0 off); a pass ends the streak; `guard.tripped` in the journal
- [ ] M4.6 Oscillation (diff hash repeats) and no progress (tokens without a new diff) guards
- [ ] M4.7 Escalation ladder on a trip (tier up, switch instrument, fermata)

### Sandbox
- [x] M4.8 `sandbox: { image, network: deny|open, memory, cpus }` on shell sections: `docker run --rm --init` with no network unless open, `--cap-drop ALL`, `no-new-privileges`, a pids limit, the chair's uid, the worktree at `/work` and only the section's env; the container is force removed after a cancel or timeout
- [x] M4.9 Chairs advertise a `docker` label when `--sandbox-runtime` (docker or podman) answers, sandboxed sections require it, and leftover `cm-part_*` containers are removed at start

### Cues
- [x] M4.10 Registered scores per project: `cm score apply|list|remove`, `cm perform <name>`; a webhook secret is generated once and kept across re-applies
- [x] M4.11 Cron cue (plain five fields, UTC; `@every`, `TZ=` and specs that never come due are refused): checked every 30s, counts from registration, fires once for the newest due time after downtime (48h look back), skips while the cue's last run is still going; idempotency key per scheduled time
- [x] M4.12 Webhook cue at `POST /hooks/<project>/<score>`: HMAC-SHA256 over `<unix seconds>.<body>`, 5 minute window, `{"params": {}, "key": ""}` body, the key makes retries idempotent
- [x] M4.13 GitHub issue cue at `POST /hooks/github` (`--github-webhook-secret`): `issues` opened or labeled with the cue's label in its repo; `issue_title`, `issue_body`, `issue_number`, `issue_url` and `repo` params; redeliveries start nothing new; starts run after the answer since GitHub waits only 10s

### Output
- [x] M4.14 `output: { github_pr: {repo, base, from, title, body, draft} }`: once the performance succeeds the server pushes the `from` section's checkpoint to `cm/<performance>` and opens a PR (`--github-token`); failures back off from 30s doubling to 1h, 10 attempts; a retry finds a PR an earlier attempt opened; `cm get` shows the URL

## Notes from M4 so far

- Review fixes on the guards:
  - **Streaks.** A pass used to leave its old failure signature in place, so a later loop could trip on a streak that a success had broken.
  - **Rate limits across chairs.** Quota was per chair, so every chair grabbed a rate limited part in turn and burned its wait budget in seconds. Quota is now shared.
  - **Signatures.** Signatures were too coarse: empty output all matched, and "12 failed" equalled "3 failed".
  - **Default guard.** The default guard capped plain retries meant for flakes.
  - **`guard: {}`.** An empty guard turned the guard off silently.
  - **Budget failures.** A failure over budget could loop into a part that was cancelled at once.
  - **Exhausted offers.** An offer with no instruments left still scanned the queue.
- Known gaps:
  - Per chair subscriptions (one account per machine) need a `quota_scope: chair` option.
  - Parts waiting on quota still sit in the lease scan.
  - Sandboxes bind mount the worktree, so the container runtime must be on the chair itself (no remote `DOCKER_HOST`).
  - Agents cannot run inside a sandbox yet.
  - Issue title and body are untrusted text that lands in prompts; sections that read them should run read_only or sandboxed until per part credentials land.
  - A cron tick whose start fails (workspace unreachable, server stopping) is handed back and fires again at the next check; a GitHub event whose start fails is logged, and a redelivery from GitHub's webhook page starts it.
  - Background starts are capped at 16; a GitHub hook past the cap answers 503 so GitHub can redeliver.
  - Webhook calls without a `key` dedupe on their signature, so a captured call cannot be replayed into new runs.
  - The GitHub token is the server's; a PR must come from the workspace's own GitHub repo, but any score an operator applies can still open PRs on repos the token reaches that are some score's workspace. Scope the token (fine grained, chosen repos) until per project credentials land.
  - PR title and body allow only `{{ .Score }}`, `{{ .Performance }}` and `{{ .Params.name }}`, cut at 60 KiB, rendered before the push; GitHub refusing the PR (no such base, nothing to merge) is final, other failures retry.
  - Parts never see any `CM_` variable, so `cm dev` cannot hand the server's GitHub token to an agent. Test helpers that re-run the test binary must not use a `CM_` switch and must pass `-test.run=^$`.
  - Stricter checks (plain five field cron, env key names, PR templates) mean a score stored by an earlier build may stop compiling. Nothing is released yet; once it is, validation changes need to stay readable for stored hashes.
  - PR branches are never deleted by the server; GitHub's "delete branch on merge" covers merged ones.

## M5: Visibility

- [x] M5.1 Every run records its failure class (thrash, budget, merge_conflict, ...) next to its usage
- [x] M5.2 `internal/analytics`: runs grouped by section, instrument, model, project, chair, score or day, with pass rate, tokens, cost, p50/p95 duration, a failure taxonomy with the newest example, and performance outcomes with cost per success
- [x] M5.3 `StatsService.Report` and `cm stats --since 7d --by section` (`--json` too)
- [x] M5.4 Outbox and notifiers: Discord and signed webhook targets in the server config, per target event filters, a daily digest at a UTC time; queued in the event's own transaction, delivered with backoff (Retry-After honored), given up after 12 tries or a 4xx
- [ ] M5.5 `cm top`: a terminal view of active performances, chairs and today's spend
- [ ] M5.6 Read-only web dashboard embedded in the server binary

## Deferred from M0/M1 on purpose
- `sqlc`: hand-written SQL behind `Store` until the query count justifies it (it also needs cgo for its parser)
- mTLS and enrollment tokens: v1
- A real `cm chair` process killed with SIGKILL in a test: the cut off chair test covers the same path in process
