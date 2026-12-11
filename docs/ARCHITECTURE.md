# Concertmaster: Architecture and System Design

| Field | Value |
|---|---|
| Status | Draft v0.2 |
| Companion to | [PRD.md](PRD.md) v0.3 |
| Module | `github.com/saembit/concertmaster` |
| License | MIT |
| Last updated | 2026-12-10 |

This document says how Concertmaster is built. The PRD says what it does and why; vocabulary (score, section, part, instrument, chair, performance, motif, cue, fermata) is defined in PRD section 5 and used here without further explanation.

---

## 1. Design principles

1. **One binary.** `cm` is the server, the chair, the CLI and the TUI. The web UI is embedded. No Node, no JVM, no external queue for the default install.
2. **Pure Go where it has to travel.** Chairs, the CLI and the TUI are always static pure-Go builds for linux/darwin on amd64/arm64. The server has two flavors: pure Go, and `geas` (cgo, Linux), which runs its internal obligations on libgeasrt (section 12.2). Both flavors pass the same test suite.
3. **The database is the source of truth.** Every state transition is one transaction that updates state, appends to the journal and writes to the outbox. Recovery is just reading state back.
4. **Chairs pull, the server never dials out to a chair.** Chairs work behind NAT, and load balancing falls out of who asks for work.
5. **Everything is at least once, so everything is keyed.** Parts can run twice after a crash; instruments and outputs use idempotency keys.
6. **One API for every client.** Web, TUI, CLI and MCP all talk to the same Connect services. There are no private endpoints.
7. **Out of process extensions.** Plugins crash alone and can be written in any language.
8. **Interfaces at the seams.** `Engine`, `Store`, `ArtifactStore`, `SandboxProvider`, `Instrument`, `Notifier`, `CueSource`, `SecretBackend`. Each ships one solid implementation in the MVP, and others drop in later.

## 2. System context

```
   Users ──► Web UI / TUI / CLI / Discord buttons / MCP clients
                          │  Connect (HTTP/2, JSON or protobuf)
                          ▼
 GitHub ◄──► ┌─────────────────────────── cm server ───────────────────────────┐
 webhooks,   │ api      auth     scorec    engine     scheduler    quota       │
 cron  ───►  │ cues     secrets  outbox    notify     telemetry    artifacts   │
             │                 store (SQLite | Postgres)                       │
             └───────────────────────────────▲─────────────────────────────────┘
                                             │ ChairService (Connect, TLS)
                     ┌───────────────────────┼───────────────────────┐
                     ▼                       ▼                       ▼
               cm chair (VM A)         cm chair (GPU)          cm chair (sandbox)
               ├ repo cache            ├ repo cache            ├ repo cache
               ├ instruments           ├ instruments           ├ sandbox provider
               └ plugin host           └ plugin host           └ plugin host
                     │                       │                       │
               claude / codex CLIs     ollama, hermes          docker / podman
```

## 3. Repository layout

```
concertmaster/
├── cmd/cm/                     # main: cobra root, wires subcommands
├── proto/concertmaster/v1/     # .proto files, the API contract (buf managed)
├── gen/                        # buf output: Go + TypeScript (committed)
├── internal/
│   ├── server/                 # HTTP mux, Connect handlers, embedded web assets
│   ├── auth/                   # tokens, RBAC, chair enrollment
│   ├── store/                  # Store interface, sqlite/, postgres/, migrations/
│   ├── engine/                 # performance + part state machines, journal, recovery
│   ├── scheduler/              # lease matching, priorities, affinity
│   ├── quota/                  # buckets, budgets, rate limit learning
│   ├── score/                  # YAML parse, schema, validate, compile to plan
│   ├── motif/                  # built-in schemas, validation
│   ├── artifacts/              # content addressed store, fs/ and s3/
│   ├── secrets/                # encrypted secret store, credential minting
│   ├── cues/                   # webhook, cron, github sources
│   ├── outbox/                 # transactional outbox dispatcher
│   ├── notify/                 # Notifier interface, discord/, webhook/
│   ├── telemetry/              # OTel setup, usage events, rollups
│   ├── chair/                  # chair agent: lease loop, workspace, runner
│   ├── workspace/              # git mirror cache, worktrees, checkpoint refs
│   ├── sandbox/                # SandboxProvider interface, docker/
│   ├── instrument/             # Instrument interface, registry, builtin/, acp/, exec/
│   ├── plugin/                 # plugin host (go-plugin gRPC + exec JSON)
│   ├── guard/                  # thrash detection, escalation ladder
│   ├── tui/                    # Bubble Tea app
│   └── client/                 # shared Go API client for CLI + TUI
├── web/                        # Vite + React app, built into internal/server/dist
│   ├── obligations/            # Obligations interface, gosm/ (pure Go), geas/ (cgo, build tag geas)
├── contracts/                  # .geas sources for the server's internal obligations (section 12.2)
├── third_party/geas/           # vendored libgeasrt C sources + generated contract C (no geas toolchain needed to build)
├── plugins/                    # first party plugins as separate modules (cm-plugin-geas for user contracts, ...)
├── examples/scores/            # sample score.yaml files
└── docs/
```

Rules: `internal/engine` depends on `store`, `score`, `quota`, `outbox`, and never on transport. Handlers translate proto to engine calls and nothing else. Every file stays under 800 lines.

## 4. Process model

One binary, several modes:

| Command | Role |
|---|---|
| `cm server` | Control plane: API, engine, scheduler, cues, outbox, web UI |
| `cm chair` | Worker agent on any host |
| `cm dev` | Server plus one local chair in one process, for laptops and the quickstart |
| `cm tui` | Terminal UI client |
| `cm <verb>` | CLI client (`perform`, `ps`, `logs`, `approve`, `chairs`, `stats`, `score`, `secret`, ...) |
| `cm mcp` | MCP server over stdio, proxying to the API |

Inside `cm server` the long-running goroutines are supervised by an errgroup:

| Loop | Interval | Job |
|---|---|---|
| `api` | n/a | Connect handlers |
| `scheduler.reaper` | 5s | Expire leases whose heartbeat stopped; requeue parts with fencing |
| `scheduler.waker` | 5s | Move parked parts whose `wake_at` passed back to `queued` |
| `engine.advancer` | event driven + 10s sweep | Advance performances whose parts finished |
| `cues.cron` | 1s tick | Fire cron cues |
| `outbox.dispatcher` | event driven + 2s sweep | Deliver notifications and outputs, with retries |
| `telemetry.rollup` | 1m | Aggregate usage into rollup tables |

Every loop is safe to run alone and idempotent per row, so an HA mode later only needs leader election (Postgres advisory lock) around the sweepers.

## 5. API

### 5.1 Transport

[Connect](https://connectrpc.com) (`connectrpc.com/connect`) serves gRPC, gRPC-Web and Connect JSON from one handler set on one port. `buf` generates the Go server and client and the TypeScript client (`@connectrpc/connect-query` for TanStack Query). Browsers, curl and gRPC clients all work with nothing in between.

### 5.2 Services

```proto
service PerformanceService {
  rpc Perform(PerformRequest) returns (Performance);              // manual cue
  rpc Get(GetPerformanceRequest) returns (Performance);
  rpc List(ListPerformancesRequest) returns (ListPerformancesResponse);
  rpc Cancel(CancelRequest) returns (Performance);
  rpc Approve(ApproveRequest) returns (Part);                     // resolve a fermata
  rpc Retry(RetryRequest) returns (Part);
  rpc Watch(WatchRequest) returns (stream Event);                 // live feed for TUI/web
  rpc Logs(LogsRequest) returns (stream LogChunk);
}
service ScoreService     { Validate, DryRun, Register, Get, List }
service ChairService     { Enroll, Lease, Heartbeat, ReportEvents, Complete, UploadArtifact }  // chairs only
service ChairAdminService{ List, Drain, Cordon, Remove }
service InstrumentService{ List, Health }
service SecretService    { Put, List, Delete }                    // values never returned
service StatsService     { Query, Rollup, Export }
service AdminService     { Audit, Tokens, Settings }
```

All list calls paginate with opaque cursors. Errors use Connect codes plus a `concertmaster.v1.ErrorDetail` carrying a stable string code (`QUOTA_EXHAUSTED`, `STALE_LEASE`, `SCORE_INVALID`, ...). That gives clients a typed error without parsing message strings.

### 5.3 Inbound HTTP (non Connect)

| Path | Purpose |
|---|---|
| `POST /hooks/{cue_id}` | Generic webhook cue, HMAC-SHA256 verified |
| `POST /hooks/github` | GitHub App webhook, signature verified |
| `POST /hooks/discord/interactions` | Discord button and slash command callbacks (v1) |
| `GET /metrics` | Prometheus |
| `GET /healthz`, `/readyz` | Probes |
| `GET /*` | Embedded web UI |

## 6. Data model

SQLite by default (`modernc.org/sqlite`, pure Go, WAL mode, a single writer connection plus a read pool). Postgres (`pgx`) behind the same `Store` interface. Migrations use `goose` and queries are generated with `sqlc` for both dialects.

### 6.1 Tables (core)

```sql
projects        (id, name, repo_url, default_branch, created_at)
scores          (id, project_id, name, version_hash, source_yaml, compiled_json, created_at)
performances    (id, project_id, score_id, cue_kind, cue_ref, state, priority,
                 budget_usd, spent_usd, tokens_used, created_at, started_at, ended_at,
                 idempotency_key UNIQUE)
parts           (id, performance_id, section, attempt, state, instrument, instrument_chain,
                 required_labels, chair_id, lease_epoch, lease_expires_at, wake_at,
                 preferred_chair_id, affinity_until, checkpoint_ref, input_motifs, output_motif,
                 failure_class, failure_sig, created_at, started_at, ended_at)
part_attempts   (part_id, attempt, chair_id, instrument, model, started_at, ended_at,
                 exit_reason, tokens_in, tokens_out, tokens_cached, cost_usd, diff_hash, failure_sig)
fermatas        (id, part_id, kind, reason, requested_at, resolved_by, resolved_at, decision)
motifs          (id, performance_id, kind, schema_version, artifact_sha256, created_by_part)
chairs          (id, name, labels_json, capacity, instruments_json, version, os, arch,
                 state, last_heartbeat_at, enrolled_at, cert_fingerprint)
quota_buckets   (id, provider, account_ref, window, limit_kind, used, limit_value,
                 resets_at, exhausted_until)
budgets         (scope_kind, scope_id, period, limit_usd, limit_tokens, spent_usd, spent_tokens)
secrets         (id, name, scope, ciphertext, nonce, key_version, created_at)
credential_grants (id, part_id, secret_id, kind, expires_at, revoked_at)
journal         (seq INTEGER PRIMARY KEY, at, actor, entity_kind, entity_id, event, data_json)
outbox          (id, kind, target, payload_json, attempts, next_attempt_at, delivered_at, dead_at)
audit           (seq, at, actor, action, target, data_json, prev_hash, hash)    -- hash chained
usage_events    (id, at, performance_id, part_id, section, instrument, model, chair_id,
                 tokens_in, tokens_out, tokens_cached, cost_usd, duration_ms, kind)
usage_rollup_1h (bucket_start, project_id, section, instrument, model, chair_id,
                 parts, failures, tokens_in, tokens_out, cost_usd, p50_ms, p95_ms)
```

### 6.2 Transaction rule

Every transition goes through `engine.Transition(tx, entity, from, to, data)`, which in one transaction:

1. Updates the row with `WHERE state = :from` (an optimistic guard; zero rows affected returns `ErrConflict`)
2. Appends a `journal` row
3. Appends `outbox` rows for anything that must leave the process (notifications, GitHub comments)
4. Appends an `audit` row when the actor is a human or the action touches credentials

Nothing calls the outside world inside a transaction.

## 7. Engine

### 7.1 Score compilation

`score.Compile(yaml) -> Plan` validates against the JSON schema, resolves instruments and motif types, checks that the DAG is acyclic apart from declared bounded loops, and outputs a `Plan`: sections with dependency edges, gate conditions, loop limits and credential grants. The plan is stored as `compiled_json` keyed by `version_hash` (sha256 of the normalized YAML), and every performance pins one.

### 7.2 Performance state machine

```
pending ──► running ──► succeeded
               │  ├───► failed
               │  ├───► cancelled
               └──┴───► held  (any part under a human fermata; resumes to running)
```

The advancer runs after any part reaches a terminal state:
- Compute the ready set: sections whose dependencies all succeeded and whose input motifs exist.
- For each ready section, insert a `queued` part with `instrument_chain` copied from the plan.
- When a part failed and the section declares `on_fail.goto` and the loop count allows it, enqueue the target section again with the failure motif attached.
- When nothing is ready or running, finish the performance.

### 7.3 Part state machine

```
           ┌──────────── requeue (lease lost, retryable fail) ───────────┐
           ▼                                                             │
queued ──► leased ──► running ──► succeeded                              │
  ▲  │                  │  ├────► failed ──────────────────────────────────┘ (if attempts remain)
  │  │                  │  └────► parked ──(wake_at / approval)──► queued
  │  └──► parked (no instrument has quota, budget hit, fermata)
  └── waker
```

- `leased`: a chair took it; `lease_epoch` incremented; `lease_expires_at = now + 30s`.
- `running`: the chair's first heartbeat confirmed that the instrument started.
- Heartbeats every 10s extend the lease. The reaper requeues any lease past expiry.
- **Fencing:** every chair call carries `(part_id, lease_epoch)`. The server rejects stale epochs with `STALE_LEASE`, so a chair that was partitioned and comes back cannot overwrite the new owner's results.

### 7.4 Checkpoints and workspace transport

Git carries the workspace between chairs, through the **concertmaster git relay**: one bare repo per project on the server (`<data dir>/relay/<project>.git`), served at `/git/<project>.git` by `git http-backend` and authenticated with the chair token (fetch and push) or the operator token (fetch only). A pre-receive hook refuses any ref outside `refs/cm/perf/`.

- A score names its upstream with `workspace: { repo, ref }`. Before the performance exists the server fetches it into `refs/cm/perf/<perf_id>/base` using its own git credentials, so chairs never hold GitHub credentials. Without a `workspace` the performance starts from an empty repository.
- At lease the engine picks the part's inputs: the section's own latest successful checkpoint first (a fix loop continues its earlier work), then the latest successful checkpoint of each section in `needs`.
- Every chair keeps a bare cache per project (`<work root>/.cm-cache/<project>-<hash>.git`, never garbage collected) and makes a fresh worktree per attempt that borrows the cache's objects through `alternates`. It checks out the first input (else the base, else nothing) and merges the rest with `--allow-unrelated-histories`. A conflict fails the part as `merge_conflict`, which is not retried.
- After the run the chair commits everything, diffs from where the part started, and pushes to `refs/cm/perf/<perf_id>/parts/<part_id>/<lease_epoch>`. Every lease gets its own ref and the relay refuses to move an existing one, so a chair that lost its lease can never overwrite the winner's result, and an input a downstream part already fetched never moves. The checkpoint and base SHAs go back with the result.
- The worktree's git dir lives outside the directory the agent works in (`<work root>/.cm-git/`), so nothing an agent writes can become git config the chair later runs. Git runs with hooks, fsmonitor and textconv off and no global or system config; only fetch and push carry the token, in `GIT_CONFIG_*` environment, never on the command line.
- The server fetches upstreams over https and ssh only, unless `--allow-local-workspaces` lets it read paths on its own disk.
- The final output section (M4) pushes the last checkpoint to GitHub as a branch and opens the PR. Only that section holds push credentials for GitHub.

With the relay off (`--no-relay`, or no git on the server) chairs fall back to a scratch dir per performance and capture diffs with a snapshot repo kept outside it (`<work root>/.cm-snapshots/<perf>.git`, used through `--git-dir` and `--work-tree`, so a repository the section checked out is never touched).

This means a section can run on a different machine than the previous one, and every checkpoint is a git object you can fetch and diff.

### 7.5 Engine interface

```go
type Engine interface {
    StartPerformance(ctx context.Context, req StartRequest) (Performance, error)
    CompletePart(ctx context.Context, res PartResult) error
    FailPart(ctx context.Context, res PartFailure) error
    ResolveFermata(ctx context.Context, id FermataID, decision Decision, actor Actor) error
    Cancel(ctx context.Context, id PerformanceID, actor Actor) error
    Advance(ctx context.Context, id PerformanceID) error
}
```

The MVP implementation is `engine/builtin` on `Store`. Temporal, Restate or a Geas-backed engine can implement the same interface later; scores and clients would not change.

### 7.6 Obligations

Some of the engine's work isn't a single state change but a promise with a deadline and a cleanup duty: a chair must start a leased part within 30s, a minted credential must be revoked on every path, a half-published PR must be undone. The engine hands these to an `Obligations` service instead of scattering timers and cleanup code through the codebase.

```go
type Obligations interface {
    BeginPartRun(ctx context.Context, p PartRunSpec) (Handle, error)
    GrantCredential(ctx context.Context, g GrantSpec) (Handle, error)
    BeginOutput(ctx context.Context, o OutputSpec) (Handle, error)
    HoldForApproval(ctx context.Context, f FermataSpec) (Handle, error)
    Fulfill(ctx context.Context, h Handle, step string, args ...any) error
    Signal(ctx context.Context, h Handle, name string, payload any) error
    Break(ctx context.Context, h Handle) error         // runs owed remedies
    Events() <-chan ObligationEvent                    // latch, lapse, remedy, settled
}
```

Two implementations:

| Impl | Build | How |
|---|---|---|
| `obligations/gosm` | default, pure Go | Hand-written state machines; deadlines stored as `due_at` rows and checked by a sweeper; remedies as outbox rows |
| `obligations/geas` | `-tags geas`, cgo, Linux | Each obligation is a signed Geas contract from `contracts/` running on libgeasrt; deadlines, retries, remedies and their ordering are enforced by the runtime (section 12.2) |

The engine only sees `Obligations`, so the two are interchangeable, and the parity suite (section 20) runs every scenario against both.

## 8. Scheduler

### 8.1 Pull model

A chair calls `ChairService.Lease(free_slots, labels, instruments, cached_repos)` as a long poll of up to 30s. The scheduler answers with up to `free_slots` parts. Load balancing comes from this: a busy chair stops asking, and an idle chair asks again.

### 8.2 Matching, inside one write transaction

```
candidates = parts WHERE state = 'queued'
                    AND required_labels ⊆ chair.labels
                    AND (affinity_until < now OR preferred_chair_id = chair.id)
ORDER BY priority DESC, created_at ASC
for part in candidates:
    instrument = first in part.instrument_chain
                 that chair.instruments has AND quota.available(instrument)
    if none: if no chair anywhere can serve the chain → park(part, wake_at = min reset)
             continue
    if !budget.allows(part.performance, estimate(instrument)): park(part, BUDGET); continue
    lease(part, chair, instrument)
    if leased == free_slots: break
```

- **Affinity:** when a section's input checkpoint was produced on chair X, `preferred_chair_id = X` for 20s, so the warm repo cache gets first claim and nothing starves.
- **Fair share:** per project leased-count caps (`max_concurrent_parts`) stop one busy project from taking every chair.
- **Cordon and drain:** cordoned chairs get no new leases, and drained chairs finish their current work and exit.

### 8.3 Quota

`quota_buckets` are keyed by `(provider, account_ref, window)`.

- Instruments report usage after each turn, which increments the bucket.
- An instrument that hits a rate limit reports `RATE_LIMITED` with a reset hint when it has one. The bucket gets `exhausted_until = hint` or a backoff (5m, then 15m, then 60m).
- `quota.available` checks `exhausted_until < now` and `used < limit_value * 0.95`.
- The waker re-checks parked parts when a bucket resets.

Budgets are checked before a lease from a conservative estimate (the p75 cost of that section and instrument over the last 50 attempts, or a default). After each turn the real spend is compared with the budget; crossing it raises a cancel request for the part.

## 9. Chair

### 9.1 Enrollment

1. An admin creates a join token: `cm chairs token create --labels docker,gpu` (single use, 1h TTL).
2. On the host: `cm chair join https://cm.example --token XXX`. The chair generates a keypair, the server signs a client certificate from its internal CA (v1; the MVP uses a long-lived chair bearer token stored at `0600`), and the chair saves its identity under `~/.config/cm/chair/`.
3. `cm chair run` (or the systemd unit that `cm chair install` writes) starts the lease loop.

### 9.2 Part execution

```
lease ─► prepare workspace (mirror fetch, worktree at checkpoint)
      ─► mint credentials (server returns short lived grants for this part only)
      ─► resolve inputs (download motifs by sha256)
      ─► start sandbox if the section asks for one
      ─► run instrument, streaming Events (batched every 1s or 64 events)
      ─► heartbeat every 10s (cancellation comes back in the heartbeat response)
      ─► collect output: commit + push checkpoint ref, upload output motif
      ─► Complete(part_id, epoch, result) ─► cleanup worktree, revoke grants
```

The chair runs a part under its own process group and context. A cancel or lease loss sends SIGTERM to the group, waits 10s, then sends SIGKILL.

## 10. Instruments

### 10.1 Interface

```go
type Instrument interface {
    Name() string
    Capabilities() []Capability                 // code, review, plan, shell, ...
    Probe(ctx context.Context) (Health, error)  // installed, authenticated, version
    Run(ctx context.Context, req RunRequest, sink EventSink) (RunResult, error)
}

type RunRequest struct {
    PartID      string
    Workdir     string
    Prompt      string            // rendered from the section template plus input motifs
    Inputs      []Motif
    ModelTier   string            // low | standard | high, mapped per instrument
    Env         map[string]string // includes minted credentials
    Limits      Limits            // wall clock, max turns, max tokens
    OutputKind  MotifKind
}

type RunResult struct {
    Output     Motif
    Usage      Usage              // tokens in/out/cached, cost, model
    ExitReason ExitReason         // ok, failed, rate_limited, timeout, cancelled, crashed
    RetryAfter time.Duration      // when rate limited
}
```

### 10.2 Kinds

| Kind | How it works | Built in |
|---|---|---|
| `acp` | Spawns an ACP agent over stdio (`claude-agent-acp`, `codex-acp`, any ACP binary), drives `session/new` and `session/prompt`, auto-answers permission requests from section policy, and reads usage from session updates | `claude-code`, `codex` (preferred) |
| `cli` | Runs an agent CLI in headless JSON mode and parses its stream | Fallback for `claude-code` and `codex`, plus `opencode`, `gemini-cli` |
| `shell` | Runs a command, captures exit code and output, parses test reports (JUnit XML, TAP, `go test -json`) into a `test_report` motif | `shell` |
| `git` | Merge, rebase, push branch, open PR (GitHub App token) | `git` |
| `openai` | OpenAI-compatible chat endpoint for non-agentic sections (triage, summaries); covers Ollama and vLLM | v1 |
| `exec` | External plugin over the JSON lines protocol (10.3) | custom |
| `grpc` | External plugin via go-plugin (12.1) | custom |

### 10.3 Exec protocol (custom instruments in any language)

JSON lines over stdin and stdout; stderr is captured as logs.

```jsonc
// host → plugin
{"type":"hello","protocol":1,"host":"cm/0.1.0"}
{"type":"run","part_id":"p_01","workdir":"/w/p_01","prompt":"...","inputs":[...],"limits":{...}}
{"type":"cancel"}
// plugin → host
{"type":"hello","protocol":1,"name":"my-agent","capabilities":["code"]}
{"type":"event","kind":"log","text":"thinking..."}
{"type":"event","kind":"usage","tokens_in":1200,"tokens_out":300,"model":"x"}
{"type":"result","exit":"ok","output":{"kind":"diff"},"usage":{...}}
```

The protocol version is negotiated in `hello`, and unknown fields are ignored on both sides. The manifest format is in PRD 6.3.

## 11. Sandbox

```go
type SandboxProvider interface {
    Create(ctx context.Context, spec SandboxSpec) (Sandbox, error)
}
type Sandbox interface {
    Exec(ctx context.Context, cmd []string, opts ExecOpts) (ExecResult, error)
    CopyIn(ctx context.Context, src, dst string) error
    CopyOut(ctx context.Context, src, dst string) error
    Destroy(ctx context.Context) error
}
```

MVP `docker` provider (the Docker Engine API, which Podman also serves):
- The worktree is bind-mounted read-write at `/work`; nothing else from the host is mounted.
- `--network none` for `deny`. `open` uses the default bridge. `allowlist` (v1) uses a per-sandbox network with an egress proxy.
- Non-root user, `--cap-drop ALL`, `--security-opt no-new-privileges`, `--pids-limit`, memory and CPU limits taken from the section.
- The chair never mounts the Docker socket into a sandbox.

Later providers: gVisor (`runsc` runtime flag), Firecracker, E2B, Daytona.

## 12. Plugins and extension languages

### 12.1 Plugin kinds

| Kind | Transport | Use for | Phase |
|---|---|---|---|
| **exec** | JSON lines over stdio (10.3) | Quick instruments, notifiers, cues in any language, even a shell script | MVP (instruments only) |
| **grpc** | [hashicorp/go-plugin](https://github.com/hashicorp/go-plugin): subprocess, gRPC over a local socket, versioned handshake, health checks, automatic restart | Real plugins: instruments, notifiers, cues, sandbox providers, motif validators | v1 |
| **starlark** | Embedded [go.starlark.net](https://github.com/google/starlark-go) | Small inline hooks in a score: custom routing, gate predicates, prompt templating, digest formatting. Deterministic, sandboxed, no IO unless granted | v1 |
| **wasm** | Embedded [wazero](https://wazero.io) (pure Go) | Sandboxed plugins that ship as one file; safe to share in a registry | v2 |

Hooks a plugin can register: `instrument`, `notifier`, `cue_source`, `sandbox_provider`, `motif_schema`, `gate` (pass/fail on a motif), `router` (choose instrument), `on_event` (observe the journal stream).

Why Starlark for scripting: it's Python-shaped, so almost every contributor can read it; it's hermetic by design; and it's proven at scale in Bazel and Tilt. Wasm comes later, for plugins that need to be shared safely.

### 12.2 Geas

[Geas](https://github.com/choice404/geas) is a language for **durable obligations**: deadlines (`within`), ordering (`after`), retries, partial fulfillment, outside signals, compensating remedies run newest first, an outcome policy (`requirements`), and park and resume across processes. Concertmaster uses it in two places.

#### 12.2.1 Internal obligations (server, `geas` flavor)

The server's own obligations (7.6) are written as Geas contracts in `contracts/`, compiled at build time, and run on libgeasrt inside `cm server`. All four below pass `geas check` and `geas build` on Geas 1.12.0.

| Contract | File | What the runtime guarantees |
|---|---|---|
| `PartRun` | `contracts/part_run.geas` | `start` within 30s of the lease, `finish` within 45m after `start`; when the run breaks (lapse, lease lost, cancel) the `reclaim` remedy drops the checkpoint ref and requeues |
| `CredentialGrant` | `contracts/credential_grant.geas` | Revocation on every path: `release` on the happy path, the `revoke` remedy on any break, and the 1h contract term as the backstop |
| `OutputSaga` | `contracts/output_saga.geas` | Push branch → open PR → comment; a failure part way runs `close_pr` then `delete_branch`, newest first |
| `Approval` | `contracts/approval.geas` | Engine-driven course: wait for a decision, escalate once after 2d, settle; the 3d term caps the wait |

`CredentialGrant` as an example:

```text
GrantError is either Unavailable or Denied(detail: String)

contract CredentialGrant [version: 1, term: 1h] {
    vow part_id: String
    vow secret_name: String
    vow scope: String

    pledge mint() -> Result<String, GrantError>
        retry 3 every 2s backoff 2.0 cap 30s on Unavailable
    pledge release(grant_id: String) -> Result<Unit, GrantError>
        after mint
        retry 5 every 5s backoff 2.0 cap 1m on Unavailable

    remedy revoke for mint(grant_id: String) -> Result<Unit, GrantError>
        retry 10 every 10s

    requirements {
        fulfill: mint && release
        break: !mint || !release
    }
}
```

**Hosting.** `internal/obligations/geas` hosts libgeasrt through cgo:

- One `GeasRuntime` per server process, started with `geas_runtime_start_ticker` so deadlines fall due on time. Tests swap in the server's fake clock with `geas_runtime_set_clock`, so contract deadlines and engine timers move together.
- Abstract pledges and remedies (`mint`, `revoke`, `push_branch`, `escalate`, ...) are bound with `geas_pledge_bind_user` to one exported Go trampoline. The user pointer is a `cgo.Handle` for the Go implementation, and the Go side does the real work (GitHub API, secret store, outbox).
- Pledges the chair satisfies (`PartRun.start`, `finish`) are fulfilled from the `ChairService` handlers with `geas_pledge_fulfill`.
- The event hook copies each event onto a Go channel and returns. Nothing calls back into the runtime from inside the hook, since the runtime refuses that.
- Contracts autopark (`geas_contract_set_autopark`) so they survive a restart. On boot the server claims its rows (`geas_instance_claim`) before the reaper and sweepers start.

**Storage.** SQLite mode uses Geas's own SQLite store in `geas.db` beside `cm.db`. Postgres mode registers a `cm:` store backend (`geas_store_register_backend`, only the park entries are required) that writes park rows to a `geas_rows` table. The two stores are not one transaction, so steps are keyed by part id and epoch (Geas steps are at least once), and boot runs a reconcile pass that compares open contracts with the engine's part states.

**Building without the Geas toolchain.** `make contracts` runs `geas build` and writes the generated C and the `emit-header` mangled-name defines into `third_party/geas/gen/`. Those files are committed together with the libgeasrt sources (which bundle SQLite). `go build -tags geas` then needs only a C compiler, and only people who edit `contracts/*.geas` need `geas` installed. CI regenerates the files and fails on any diff.

**Loading modules.** libgeasrt loads a contract module with `geas_module_load` from a path, so the `geas` flavor embeds the built `.so` files and loads them through a `memfd_create` file on Linux. The container image also ships them on disk as a fallback. A static registration entry point in libgeasrt would remove this step (open question 6).

**Rollout.**
1. M1 and M2: only `gosm` exists; the `Obligations` interface settles.
2. M3: `geas` flavor behind the build tag; the parity suite runs both.
3. After the M6 dogfood soak passes on both: the server container image switches to the `geas` flavor by default. Release binaries for chairs, CLI and TUI stay pure Go.

**Versioning.** When a contract changes, the old shape is recorded (`geas record`) and the new version carries an `amends` block, so obligations parked by the previous server version resume under the new one. That is how a rolling server upgrade keeps in-flight grants, sagas and approvals.

#### 12.2.2 User contracts plugin (`cm-plugin-geas`, v2)

Users can also attach their own contracts to performances: a section of kind `contract` references a `.geas` file in the repo (`contract: { file: contracts/urgent.geas, name: UrgentFix }`). Examples:

- "An issue labeled `urgent` gets a merged PR within 4h, else escalate."
- A deploy saga whose remedies roll back in reverse.
- An outcome policy that decides fulfilled, partial or broken.

The plugin is a separate go-plugin binary that reuses `internal/obligations/geas`. Remedies run as normal parts on chairs. The plugin is opt-in: users who never write a contract never meet Geas.

## 13. Security

| Concern | Design |
|---|---|
| User auth | API tokens (`cm_pat_...`, stored as SHA-256), session cookies for the web UI, OIDC in v1 |
| RBAC | Roles `owner`, `operator`, `viewer`, per project; checked in a Connect interceptor |
| Chair auth | MVP: per-chair bearer token over TLS. v1: mTLS with certificates from an internal CA, rotated every 30 days |
| TLS | `cm server --tls-cert/--tls-key`, or built-in ACME (`autocert`) for a public hostname; docs recommend Tailscale for private clusters |
| Secrets at rest | XChaCha20-Poly1305 with a master key from `CM_MASTER_KEY` or a key file; `key_version` enables rotation; the `SecretBackend` interface allows Vault or 1Password later |
| Credential minting | GitHub App installation tokens scoped to one repo, 1h TTL, issued per part only when the score grants `github_push` or `github_read`; recorded in `credential_grants`; revoked when the part finishes |
| Agent environment | Instruments get minted credentials only through env vars; the chair scrubs its own environment before spawning |
| Untrusted input | Issue and comment text is wrapped as an untrusted motif; sections that consume it default to `sandbox: required` and get no push grant |
| Audit | Hash-chained `audit` table (each row stores the hash of the previous one), so tampering can be detected; `cm audit verify` checks the chain |
| Webhooks | HMAC-SHA256 with timestamp tolerance for generic hooks; GitHub signature verification for GitHub hooks |
| Supply chain | Reproducible builds, SBOM, signed releases (cosign), plugin checksums pinned in config |

## 14. Events, outbox and notifications

The journal is the single event stream. Three consumers read it:

1. **Watch streams** (`PerformanceService.Watch`): fan out live to TUI and web clients through an in-memory broker that resumes from the journal `seq` on reconnect.
2. **Outbox dispatcher**: delivers rows that transitions wrote, with exponential backoff, dead letters after 10 attempts, and idempotency keys on GitHub calls (`perf_id:section:attempt`).
3. **Telemetry**: writes `usage_events` and exports OTel spans.

```go
type Notifier interface {
    Name() string
    Deliver(ctx context.Context, n Notification) error   // must be idempotent on n.ID
}
```

Routing config:

```yaml
notify:
  - to: discord://<webhook-url-secret-ref>
    on: [performance.failed, fermata.requested, digest.daily]
  - to: webhook://https://example.com/cm
    on: ["*"]
    secret: webhook_hmac
```

Two-way Discord (v1) uses a Discord application with message components. Button presses arrive at `/hooks/discord/interactions`, are signature-verified, are mapped to a Concertmaster user through linked accounts, and call `Approve`, `Retry` or `Cancel` with that user's RBAC.

## 15. Telemetry and analytics

- **Tracing:** OTel spans `performance > section > part > turn > tool_call` with `gen_ai.*` attributes (`gen_ai.system`, `gen_ai.request.model`, `gen_ai.usage.input_tokens`, ...) plus `cm.*` attributes (score hash, section, chair, attempt). OTLP export is optional (v1).
- **Usage events:** every instrument turn writes a `usage_events` row; the rollup loop aggregates hourly into `usage_rollup_1h`.
- **Stats queries:** `StatsService.Query` takes a small typed query (metric, group by, filters, time range), never raw SQL from clients. The MVP metrics are cost, tokens, part count, failure count, p50/p95 duration, grouped by section, instrument, model, chair, project or day.
- **Failure classes:** set by instruments and guards (`rate_limit`, `timeout`, `test_fail`, `merge_conflict`, `thrash`, `sandbox`, `auth`, `instrument`). `failure_sig` is a sha256 of the normalized error (paths, line numbers and timestamps stripped), which makes it possible to group repeated failures and detect thrash.
- **Analytics store at scale (v1):** an `AnalyticsSink` interface with a ClickHouse implementation; SQLite and Postgres rollups stay the default.
- **Export:** `cm stats export --format parquet|csv`.

## 16. Guards (thrash detection)

Evaluated by `internal/guard` after every attempt, with thresholds configurable per section:

| Rule | Signal | Default |
|---|---|---|
| Same failure | Same `failure_sig` on consecutive attempts | 3 |
| Oscillation | `diff_hash` repeats a value from two or more attempts ago | 1 |
| No progress | Tokens spent across attempts without a new motif | 2M tokens |
| Wall clock | Part runtime | 45m |
| Loop limit | `on_fail.goto` cycles | `max_loops` |

When a guard trips, the escalation ladder from the score runs: `retry` → `tier_up` (higher model tier) → `switch_instrument` → `fermata`. Each step is a journal event and an analytics data point, which is where "tokens saved by guards" comes from.

## 17. Interfaces

### 17.1 Web UI

- Vite + React + TypeScript, TanStack Router (file routes), TanStack Query through `@connectrpc/connect-query`, Tailwind + shadcn/ui, React Flow for the score DAG, Recharts or visx for analytics, xterm.js for live logs.
- `pnpm build` outputs to `internal/server/dist`, which is embedded with `go:embed`. `cm server --dev-web` proxies to the Vite dev server instead.
- Views: Dashboard, Performances (list, detail with timeline and logs), Scores (YAML + DAG, read-only in the MVP), Chairs, Fermatas inbox, Analytics, Settings (secrets, tokens, notifiers).

### 17.2 TUI

Bubble Tea + Bubbles + Lip Gloss, using the shared `internal/client`. Panes: performances, chairs, queue, and a spend ticker; `enter` drills into a performance and `l` tails logs. `a` and `r` approve and retry. It runs entirely over the Watch stream, so it works on a slow SSH link.

### 17.3 CLI

Cobra. Every command supports `--json`. Config lives in `~/.config/cm/config.yaml` with named contexts (`cm context use homelab`), the same way kubectl does.

### 17.4 MCP

`cm mcp` exposes `list_performances`, `get_performance`, `perform`, `approve`, `read_motif`, `request_review` and `stats`. It authenticates with an API token, so an agent in an orchestration section can drive Concertmaster with that token's RBAC.

## 18. Configuration

| File | Owner | Contents |
|---|---|---|
| `cm.yaml` (server) | Operator | Listen address, TLS, store DSN, artifact backend, master key path, notifier routes, GitHub App id |
| `chair.yaml` | Chair host | Server URL, labels, capacity, instrument overrides, cache dir, sandbox provider |
| `score.yaml` | Repo | Pipeline (PRD 6.1) |
| `instruments.d/*.toml` | Chair host | Custom instrument manifests |

Every setting can be overridden by an `CM_` env var. Config loading validates against a schema and fails fast with the path of the bad key.

## 19. Deployment topologies

| Topology | Setup |
|---|---|
| **Laptop** | `cm dev`: server plus a local chair in one process, SQLite in `~/.local/share/cm` |
| **Homelab / VPS** | `cm server` as a systemd unit or Docker container; chairs on the same box and other VMs over Tailscale |
| **Team** | `cm server` behind a reverse proxy with Postgres, S3 artifacts and OIDC; chairs as systemd units or a Kubernetes DaemonSet |
| **HA (v2)** | Several `cm server` replicas on Postgres, sweepers behind an advisory lock leader, API stateless |

Shipped artifacts: GitHub releases (static pure-Go binaries for every platform), a container image (`ghcr.io/saembit/concertmaster`, the server's `geas` flavor once it is the default), a Homebrew tap, an AUR package and an install script.

## 20. Testing strategy

| Layer | Approach |
|---|---|
| Unit | Table tests per package; `engine` and `scheduler` tested against SQLite in memory |
| State machines | Property tests (`pgregory.net/rapid`): random sequences of lease, heartbeat, crash, complete, cancel must never lose a part, double complete or violate fencing |
| Obligations parity | Every obligation scenario (lapse, break mid-saga, revoke on cancel, restart mid-wait, approval timeout) runs against `gosm` and `geas` with the same fake clock and must produce the same events and side effects |
| Contracts | `geas check` and `geas build` on `contracts/` in CI; generated C must match the committed copy |
| Store parity | The same suite runs against SQLite and Postgres (testcontainers) |
| Instruments | A `fake` instrument with scripted outputs; contract tests per real instrument behind a build tag, run nightly |
| Integration | `cm dev` plus two chairs in-process with a fake clock; scenario tests (chair dies mid-part, quota exhaustion, budget stop, guard escalation) |
| E2E | Playwright for the web UI against a seeded server; `teatest` golden snapshots for the TUI |
| Chaos (v1) | Kill and restart server and chairs randomly during a soak run; assert every performance reaches a terminal state |
| Coverage | 80% target on `internal/engine`, `scheduler`, `quota`, `guard`, `score` |

## 21. Key dependencies

| Need | Library |
|---|---|
| RPC | `connectrpc.com/connect`, `buf` |
| SQLite / Postgres | `modernc.org/sqlite`, `github.com/jackc/pgx/v5` |
| Migrations / queries | `github.com/pressly/goose/v3`, `sqlc` |
| CLI / TUI | `github.com/spf13/cobra`, `github.com/charmbracelet/bubbletea`, `bubbles`, `lipgloss` |
| Plugins | `github.com/hashicorp/go-plugin`, `go.starlark.net`, `github.com/tetratelabs/wazero` (v2) |
| Docker | `github.com/docker/docker/client` |
| Git | system `git` binary (more reliable for worktrees and large repos than go-git) |
| GitHub | `github.com/google/go-github`, `github.com/bradleyfitz/ghinstallation/v2` |
| ACP | Official ACP SDK for Go if available at build time, else a thin JSON-RPC client in `instrument/acp` (verify in M2) |
| Crypto | `golang.org/x/crypto/chacha20poly1305` |
| Telemetry | `go.opentelemetry.io/otel`, `github.com/prometheus/client_golang` |
| Cron | `github.com/robfig/cron/v3` (parser only; firing is our own loop, so it stays durable) |
| Obligations (`geas` flavor) | libgeasrt (Geas 1.12.x), vendored C, via cgo |

## 22. Decision log

| # | Decision | Alternatives considered | Why |
|---|---|---|---|
| ADR-1 | Go for core | Rust, C++, Dusk | IO bound workload; static cross-compiled binary; ecosystem; contributor pool |
| ADR-2 | Built-in engine on SQL | Temporal, Restate, Hatchet | One-binary install; the interface keeps the others possible |
| ADR-3 | Chairs pull work | Server pushes to chairs | Works behind NAT; natural load balancing; simpler auth |
| ADR-4 | Git refs carry workspace between chairs | rsync, tarballs to the artifact store | Diffable, dedup for free, chairs already speak git |
| ADR-5 | Connect over gRPC-only | REST + OpenAPI, plain gRPC | One handler serves browsers, curl and gRPC; generated TS client |
| ADR-6 | Pure Go SQLite | mattn/go-sqlite3 (cgo) | Keeps static builds and cross-compilation for every pure-Go binary |
| ADR-7 | Vite React SPA | Next.js | No Node at runtime; embedded in the binary |
| ADR-8 | Out of process plugins + Starlark | Go `plugin` package, embedded JS | Crash isolation, any language, no build-tag lockstep |
| ADR-9 | Geas runs the server's internal obligations (`geas` flavor), with a pure-Go twin; user contracts as a v2 plugin | Geas as the whole engine now; Geas only as a plugin; no Geas | Deadlines, remedies and amends enforced by a runtime instead of scattered timers. Vendored C keeps contributors free of the Geas toolchain. Chairs stay pure Go. The pure-Go twin keeps an escape hatch and a parity oracle |
| ADR-10 | MIT license | Apache-2.0 | Most permissive |

## 23. Open questions

1. ~~ACP Go SDK status at M2: use it or write a thin client?~~ Resolved in M2: `github.com/coder/acp-go-sdk` (Apache-2.0). Its model selection is a session config option, which `claude-code-acp` doesn't offer yet, so claude-code also gets `ANTHROPIC_MODEL`.
2. ~~Git relay: embed a smart HTTP server (`go-git` server side) or shell out to `git http-backend`?~~ Resolved in M3: `git http-backend` behind Go's CGI handler.
3. Discord identity linking flow for two-way chatops.
4. Default chair capacity per instrument (agent CLIs are memory heavy; probe RAM?).
5. Whether `cm dev` should auto-detect installed agent CLIs and generate a starter `score.yaml`.
6. Geas side: add a static registration entry point to libgeasrt (load a module compiled into the host) so the `geas` flavor needs no `.so` files or `memfd`.
7. Geas side: confirm libgeasrt builds and passes its gates on macOS and on linux/arm64 before the `geas` flavor goes beyond linux/amd64.
8. Whether a Geas `course` can later carry whole performances (a Geas-backed `Engine`), once 12.2.1 has run in production.
