# Concertmaster: Product Requirements Document

> Name: **Concertmaster** (CLI alias `cm`), hosted at `github.com/saembit/concertmaster`. Go module path `github.com/saembit/concertmaster`. Domain and npm scope still to be checked.

| Field | Value |
|---|---|
| Status | Draft v0.4 |
| Owner | Austin (Saembit) |
| Last updated | 2026-12-10 |
| Project dir | `~/projects/baton` (rename to `concertmaster` pending) |
| License | MIT |

---

## 1. Summary

Concertmaster is a self-hosted control plane for running LLM coding agents as an assembly line. Work moves through **sections** (stages) such as planning, coding, sandboxed testing and review. Each section can run on any machine that has joined the cluster, using any coding agent (Claude Code, Codex, OpenCode, Antigravity, Hermes, local models) through pluggable **instruments** (adapters). It is built to run unattended 24/7: it schedules around rate limits and budgets, detects agents that are stuck, survives reboots and reports to you through Discord, Slack, Telegram or webhooks. A web UI, a TUI and a CLI all drive the same API, and a built-in analytics layer shows cost, throughput, failures and which agent performs best on your own repos.

## 2. Problem

People who want agents working on projects around the clock hit the same walls:

1. **One-box tools.** Existing orchestrators (Conductor, Cezar, Maestro, Baton variants) run parallel agents in git worktrees on a single machine. None of them treat stages as first-class units that can live on any VM and be balanced across machines.
2. **Rate limits and cost.** Subscription windows and API budgets run out mid-task. Nothing schedules around quotas, fails over to another provider or forecasts burn.
3. **Unattended output can't be trusted.** Agents loop, thrash and produce slop overnight. Quality gates and loop detection are bolted on or missing entirely.
4. **Locked to particular agents.** Most tools hardcode a list of agent CLIs, with no clean way to write a custom adapter or plugin.
5. **No insight.** Dashboards show live status at best. Nobody answers "what did last week cost, what failed and why, and which agent is best for this repo?"
6. **Single interface.** Usually only a web UI or only a desktop app; no TUI for SSH sessions, no scriptable CLI, no two-way chat control.

## 3. Goals and non-goals

### Goals

- G1: Define pipelines as code (a **score**) made of sections that run on labeled runners (**chairs**) anywhere on the network.
- G2: Agent-agnostic execution through instruments built on ACP and CLI wrappers, with a documented custom-instrument interface.
- G3: Run unattended 24/7: durable state, resume after crash or reboot, quota-aware scheduling, loop and thrash detection, escalation.
- G4: Three interfaces over one API: web UI, TUI, CLI. Plus two-way chatops.
- G5: First-class analytics on tokens, cost, performance, failures and adapter comparisons.
- G6: A security model that can be explained and defended: scoped credentials, sandboxing, audit log.
- G7: Install in five minutes: one binary, or one `docker compose up`.

### Non-goals (for now)

- Not a coding agent. Concertmaster drives agents; it does not replace them.
- Not a general-purpose workflow engine (Airflow, n8n). The scope is software-delivery pipelines.
- No hosted SaaS offering in v1.
- No pooling of shared consumer subscription accounts (ToS risk; see section 14).
- No IDE integration in v1.

## 4. Users

| Persona | Need |
|---|---|
| **Solo builder** (primary) | Keep agents shipping on personal projects 24/7 from a homelab or VPS, and manage them from a phone |
| **Small team lead** | Shared pipelines, approvals, budget caps and audit logs across a few repos |
| **Platform / infra engineer** | Spread runners across VMs, enforce sandboxing, export telemetry to an existing observability stack |
| **Tinkerer / plugin author** | Write custom instruments, sections and notifiers |

## 5. Vocabulary

The music metaphor runs through the docs, the CLI and the UI.

| Term | Meaning | Analogy |
|---|---|---|
| **Concertmaster** | The control plane (API, scheduler, state, UI) | First chair; leads the players |
| **Score** | Pipeline definition, `score.yaml`, versioned in the repo | Sheet music |
| **Section** | One stage of a score (plan, code, test, review, merge, ...) | Strings, brass, ... |
| **Part** | A single job: one section executed for one task | One player's part |
| **Instrument** | Adapter that runs a part (Claude Code, Codex, shell, ...) | What the player plays |
| **Chair** | A runner process on any machine, with labels and capacity | A seat in the orchestra |
| **Performance** | One run of a score for one task (issue, cron tick, manual) | A concert |
| **Motif** | Typed artifact passed between sections (spec, diff, test report, verdict) | Recurring theme |
| **Cue** | Trigger that starts a performance (issue, webhook, cron, CLI) | Conductor's cue |
| **Fermata** | A hold: a human-approval gate, or a part parked on quota | Held note |
| **Review** | The analytics and reporting surface | Concert review |
| **Program** | A shareable score template in the registry | Concert program |

## 6. Core concepts and requirements

### 6.1 Scores (pipelines as code)

Each repo carries a `score.yaml`. The UI edits the same file (GitOps); there is no hidden state the file doesn't capture.

```yaml
name: issue-to-pr
cues:
  - github_issue: { repo: austin/foo, labels: [agent] }
  - cron: "0 3 * * *"
budget:
  usd: 5.00                             # Per performance; the server also takes --daily-usd
  tokens: 20_000_000
sections:
  - name: plan
    instrument: claude-code
    in: [issue]
    out: { motif: plan }
  - name: code
    needs: [plan]
    instrument: codex
    fallback: [claude-code]             # Used when codex is out of quota on a chair
    chair: { labels: [docker] }
    in: [plan]
    out: { motif: diff }
    max_attempts: 3
    guard: { same_failure: 3 }          # Stop once the same failure comes back 3 times in a row
  - name: test
    needs: [code]
    instrument: shell
    run: "make test"
    chair: { labels: [sandbox] }
    sandbox: { image: "ghcr.io/foo/ci:latest", network: deny }
    in: [diff]
    out: { motif: test_report }
    on_fail: { goto: code, max_loops: 3 }
  - name: review
    needs: [test]
    instrument: claude-code
    model_tier: high
    in: [diff, test_report]
    out: { motif: verdict }
  - name: merge
    needs: [review]
    fermata: { approve_via: [discord, web] }
    instrument: git
    credentials: [github_push]          # Only this section can push
```

Requirements:
- R1.1: Sections form a DAG with conditional edges and bounded loops (`on_fail.goto`, `max_loops`).
- R1.2: Scores are versioned; every performance records the score hash it ran with.
- R1.3: `cm score validate` lints a score against a schema before it runs.
- R1.4: `cm score dry-run` walks the DAG with stub instruments to show routing, chair placement and estimated cost.

### 6.2 Motifs (typed stage contracts)

- R2.1: Sections exchange **motifs**: typed, schema-validated artifacts. Built-ins: `issue`, `spec`, `plan`, `diff`, `test_report`, `verdict`, `log_bundle`.
- R2.2: Custom motif schemas use JSON Schema.
- R2.3: Motifs are stored content-addressed (artifact store) and linked from the performance trace.
- R2.4: Because inputs and outputs are typed, any instrument can be swapped for any other on a section without touching the rest of the score.

### 6.3 Instruments (adapters)

- R3.1: Built-in instruments, MVP: `claude-code`, `codex`, `opencode`, `shell`, `git`. v1: `antigravity`, `hermes`, `gemini-cli`, `ollama` / `openai-compatible`.
- R3.2: Agent instruments use the **Agent Client Protocol (ACP)** where an adapter exists (`claude-agent-acp`, `codex-acp`), falling back to wrapping the CLI in headless mode.
- R3.3: Custom instruments: either (a) any ACP-speaking binary plus a small TOML manifest, or (b) an executable that follows the stdin/stdout JSON instrument protocol. No recompiling.
- R3.4: Each instrument reports token usage, cost, model, tool calls and exit reason in a normalized event stream.
- R3.5: Instrument health and quota state (remaining window, reset time) are exposed to the scheduler.

Instrument manifest example:

```toml
name = "my-agent"
kind = "acp"                 # acp | exec
command = ["my-agent", "--acp"]
capabilities = ["code", "review"]
[quota]
provider = "anthropic"
window = "5h"
```

### 6.4 Chairs (runners) and scheduling

- R4.1: The `cm chair` binary runs on any Linux or macOS host, VM or container; installed with one line, it joins via a token.
- R4.2: Chairs connect **outbound** to the concertmaster (gRPC/Connect over TLS), so they work behind NAT; Tailscale/WireGuard recommended and documented.
- R4.3: Chairs advertise labels (`docker`, `gpu`, `macos`, `sandbox`, custom), capacity (concurrent parts) and installed instruments.
- R4.4: Scheduler places parts by label match, then free capacity, then data locality (warm repo cache), then cost.
- R4.5: Parts are leased with heartbeats. If a chair goes silent, the lease expires and the part is rescheduled from its last checkpoint.
- R4.6: **Quota-aware scheduling**: a part whose instrument is out of quota either fails over to the next instrument in the list or parks under a fermata until the window resets.
- R4.7: Per-score and global budget caps (USD and tokens), enforced before dispatch.
- R4.8: Priority queues and fair sharing across projects.

### 6.5 Reliability and guards

- R5.1: All performance state is durable; the concertmaster and chairs recover after a restart without losing parts.
- R5.2: Each part checkpoints at section boundaries (MVP) and at agent turn boundaries where the instrument supports it (v1).
- R5.3: **Thrash detection**: flag a part when the same test fails N times, the diff oscillates (A→B→A), tokens are spent with no new motif, or a wall-clock budget is exceeded.
- R5.4: Escalation ladder for a flagged part: retry → bigger model tier → different instrument → fermata (human).
- R5.5: Hard quality gates are deterministic checks (tests, lint, typecheck). LLM judges are advisory unless the score opts them into gating.
- R5.6: Merge queue serializes merges per repo and rebases or reruns tests on conflict.

### 6.6 Sandboxing and security

- R6.1: Sections can request a sandbox: Docker/Podman (MVP), with gVisor, Firecracker, E2B or Daytona later.
- R6.2: Sandbox network policy: `deny`, `allowlist`, `open`.
- R6.3: **Secret broker**: credentials live in the concertmaster (encrypted at rest). A section receives short-lived scoped credentials only if the score grants them (`credentials: [github_push]`). Agents never see long-lived tokens.
- R6.4: Untrusted input (issue bodies, PR comments) is tagged; sections that consume it run sandboxed by default (prompt-injection containment).
- R6.5: An append-only audit log records every dispatch, credential grant, approval, merge and config change.
- R6.6: Auth: local accounts plus OIDC (v1), RBAC with roles owner / operator / viewer.
- R6.7: mTLS between concertmaster and chairs.

### 6.7 Cues (intake) and outputs

- R7.1: Cues: CLI, web UI, inbound webhook, cron, GitHub issues/PR comments (MVP); Linear, Jira, GitLab (v1).
- R7.2: Outputs: PRs, issue comments, artifacts, notifications.

### 6.8 Notifications and chatops

- R8.1: Notifier plugins: Discord, Slack, Telegram, generic signed webhook (MVP: Discord + webhook). Consider Apprise for breadth.
- R8.2: Event filters per channel (failures only, fermatas, daily digest, ...).
- R8.3: **Two-way**: approve/reject a fermata, retry, pause and resume a performance from Discord/Slack buttons or slash commands (v1).
- R8.4: Daily and weekly digest: tasks, PRs merged, spend, top failures.

### 6.9 Interfaces

All three are clients of one public API (gRPC/Connect + REST/JSON gateway, with an OpenAPI spec).

- **CLI (`cm`)**: everything scriptable. `cm perform <score> --task ...`, `cm ps`, `cm logs -f`, `cm approve`, `cm chairs`, `cm stats`, `cm score validate|dry-run`. Supports `--json` output.
- **TUI (`cm tui`)**: a `top`-style live view of performances, chairs, queue and spend; drill into logs; approve fermatas. Built to work over SSH.
- **Web UI**: dashboard, score editor (visual DAG plus YAML, editing the same file), performance trace viewer, chair management, analytics, settings.
- **MCP server**: exposes concertmaster tools (create task, query queue, request review, read motifs) so an orchestration section can itself be an agent driving Concertmaster.

### 6.10 Plugins

- R10.1: Extension points: instruments, notifiers, cues, motif schemas, sandbox providers, sections (custom step types).
- R10.2: Plugins run out of process (exec or gRPC), so they can be written in any language and a crashing plugin can't take down the core.
- R10.2a: Inline score hooks use embedded Starlark (v1). Durable contracts over performances use the optional Geas plugin (v1/v2).
- R10.3: The **Program registry** (v2) holds shareable score templates and plugins, starting as a git repo index.

## 7. Analytics ("Review")

### 7.1 Data model

Every event is OpenTelemetry-shaped, using the GenAI semantic conventions (`gen_ai.*`) where they apply.

- **Spans**: performance → section → part → instrument turn → tool call
- **Attributes**: project, repo, score hash, section, instrument, model, chair, attempt, cue
- **Metrics**: tokens in/out/cached, USD, duration, queue wait, exit reason, motif produced

### 7.2 Dashboards and questions answered

| Area | Metrics |
|---|---|
| **Usage and cost** | Tokens and USD by stage / instrument / model / project / chair; subscription window burn plus a forecast of when the cap is hit; **cost per successful outcome** (merged PR, closed issue) |
| **Performance** | Section duration p50/p95, queue wait, chair utilization, throughput (performances/day, PRs/day), issue → PR lead time, bottleneck section |
| **Quality** | Pass rate per section, retries per part, escalation rate, human-intervention rate, PR survival (merged vs reverted vs rejected) |
| **Failures** | Taxonomy: rate limit, timeout, test fail, merge conflict, thrash, sandbox crash, auth expired, instrument error; auto-clustered with exemplars |
| **Comparisons** | Instrument leaderboard per repo and task type (pass rate, cost, time); before/after for a score or prompt change; regression alerts |
| **Drill-down** | Waterfall trace per performance with logs, diffs, motifs; replay a part with a different instrument |

### 7.3 Implementation

- Storage: SQLite (single node, MVP) → Postgres for state, plus ClickHouse or DuckDB for analytics at scale (v1).
- OTLP export so users can send everything to Grafana, Datadog, Langfuse or Phoenix.
- Export to CSV/Parquet, plus a read-only SQL console for power users.
- Surfaces: web dashboards, `cm stats --since 7d --by section`, a TUI summary pane, Discord digests.
- **Feedback loop** (v2): the scheduler uses analytics to pick the instrument with the best pass rate per dollar for each task type.

## 8. Architecture

```
                 ┌──────────────────────────────────────────────┐
  Web UI ───┐    │                CONCERTMASTER                 │
  TUI ──────┼──► │  API (gRPC/Connect + REST)   Auth / RBAC     │
  CLI ──────┤    │  Score compiler + validator  Secret broker   │
  MCP ──────┘    │  Scheduler (leases, quotas, budgets, labels) │
                 │  Performance state machine (durable)         │
  Cues ────────► │  Cue ingest (webhooks, cron, GitHub)         │
  (GitHub,       │  Notifier bus ──► Discord / Slack / webhook  │
   cron, hooks)  │  Telemetry pipeline ──► Analytics store      │
                 │  Artifact store (motifs, logs)               │
                 └───────────────▲──────────────────────────────┘
                                 │ outbound gRPC over TLS / mTLS
               ┌─────────────────┼──────────────────┐
               │                 │                  │
        ┌──────┴─────┐    ┌──────┴─────┐     ┌──────┴─────┐
        │  Chair A   │    │  Chair B   │     │  Chair C   │
        │ same VM    │    │ GPU box    │     │ sandbox VM │
        │ labels:    │    │ labels:    │     │ labels:    │
        │  any,docker│    │  gpu,ollama│     │  sandbox   │
        │ instruments│    │ instruments│     │ instruments│
        │  claude,   │    │  ollama,   │     │  shell,    │
        │  codex, git│    │  hermes    │     │  docker    │
        └────────────┘    └────────────┘     └────────────┘
```

### 8.1 Technology choices (proposed)

| Concern | Choice | Rationale |
|---|---|---|
| Language | **Decided: Go** | Single static binary that cross-compiles to linux/macOS on amd64/arm64; strong concurrency; mature gRPC, TLS, SQLite, OTel and TUI ecosystems. The workload is IO bound (agents take seconds to minutes per turn), so the GC is irrelevant and Rust/C++ would add cost without any visible speedup. Dusk is reserved for plugins and instruments (see 8.3) |
| RPC | Connect-Go (gRPC compatible) | gRPC for chairs plus browser-friendly JSON from the same definitions |
| State store | SQLite (default) / Postgres | Zero-config single node; Postgres for HA |
| Durable execution | **Decided:** built-in lease-based state machine on SQLite/Postgres behind an `Engine` interface | Keeps the one-binary install; Temporal, Restate or Geas can be dropped in later without touching scores |
| Agent protocol | ACP (+ CLI headless fallback) | Standard adapters for Claude Code and Codex already exist |
| Sandbox | Docker/Podman API | Ubiquitous; behind a `SandboxProvider` interface |
| TUI | Bubble Tea + Lip Gloss | Best-in-class Go TUI |
| CLI | Cobra | Standard |
| Web UI | **Decided:** React SPA built with Vite, plus TanStack Router + TanStack Query, Tailwind + shadcn/ui, React Flow for the score DAG editor; static build embedded via `go:embed` | Shipped inside the binary, no Node at runtime. Next.js rejected: its server features need a Node process, and a static export keeps none of its advantages |
| Telemetry | OpenTelemetry SDK, OTLP | Standard and exportable |
| Notifications | Native Discord + webhook; Apprise sidecar optional | Breadth without writing 100 integrations |

Open choice: whether Geas becomes the durable-execution engine. Decide after the MVP proves out the `Engine` interface.

### 8.3 Extension languages

- Core stays pure Go. Dusk is not used in the project for now, so contributors only need Go and TypeScript.
- Plugins run out of process (exec JSON lines or go-plugin gRPC), so authors can use any language.
- **Starlark** is the inline scripting language for score hooks (routing, gates, templating), v1.
- **Geas** runs the server's internal obligations (part run deadlines, credential revocation, the output saga, approval waits) in the server's `geas` flavor, with a pure-Go twin behind the same interface. Its generated C is vendored, so contributors don't need the Geas toolchain, and chairs, CLI and TUI stay pure Go. User-written contracts come later as the optional `cm-plugin-geas`. See ARCHITECTURE.md sections 7.6 and 12.2.

## 9. MVP cut

**MVP theme:** "One score, many chairs, runs overnight, tells me on Discord what happened and what it cost."

### In MVP (v0.1)

| Area | Scope |
|---|---|
| Concertmaster | Single binary, SQLite, REST/Connect API, token auth |
| Chairs | `cm chair` join via token, labels, capacity, lease plus heartbeat, reschedule on loss |
| Scores | YAML, linear plus conditional `on_fail.goto` with `max_loops`, validate, budget caps |
| Motifs | Built-in types only, stored on disk |
| Instruments | `claude-code`, `codex` (ACP or headless CLI), `shell`, `git` |
| Scheduling | Label match, capacity, failover list, park on quota (simple reset timer) |
| Guards | `max_attempts`, wall-clock timeout, basic thrash detection (same failure N times) |
| Sandbox | Docker with network `deny` / `open` |
| Cues | CLI, inbound webhook, cron, GitHub issue label |
| Outputs | GitHub PR |
| Notifications | Discord webhook + generic signed webhook (one-way) |
| Interfaces | **CLI** full; **TUI** read-only `top` view plus approve; **web UI** read-only dashboard |
| Analytics | Token/USD/duration per part in SQLite; `cm stats`; one web page with cost, failures and duration by section |
| Security | Encrypted secrets, scoped credentials per section, audit log, TLS |

### v1

Web score editor (visual DAG), two-way Discord/Slack chatops, Telegram, OIDC + RBAC, mTLS, more instruments (Antigravity, Hermes, Gemini, Ollama), custom instrument protocol, plugin system, merge queue, OTLP export, Postgres + ClickHouse/DuckDB analytics, failure clustering, adapter leaderboard, Linear/Jira/GitLab cues, MCP server, turn-level checkpoints.

### v2

Program registry (templates + plugins), analytics-driven routing, replay with a different instrument, Firecracker/E2B/Daytona sandboxes, HA concertmaster, multi-tenant teams, cost forecasting.

## 10. Milestones (MVP)

| # | Milestone | Done when |
|---|---|---|
| M0 | Skeleton | Repo, Go module, CI, `cm version`, proto definitions, SQLite migrations |
| M1 | Core loop | Concertmaster + one local chair runs a 2-section score (`shell` → `shell`) end to end, durable across a restart |
| M2 | Agents | `claude-code` and `codex` instruments produce a diff motif; token/cost events recorded |
| M3 | Distributed | A second chair on another VM joins; label placement works; killing a chair reschedules its part |
| M3b | Geas flavor | `-tags geas` server runs PartRun, CredentialGrant, OutputSaga and Approval on libgeasrt; parity suite green against the pure-Go twin |
| M4 | Unattended | Budgets, quota parking, failover, thrash guard, Docker sandbox test section, cron + GitHub cues, PR output |
| M5 | Visibility | Discord notifications, `cm stats`, TUI top view, read-only web dashboard |
| M6 | Dogfood | Concertmaster runs its own issue → PR score for 7 days unattended |

## 11. Success metrics

- **Dogfood:** 7 consecutive days unattended with no lost parts and no manual restarts.
- **Install:** a new user goes from zero to first performance in under 10 minutes (timed).
- **Reliability:** ≥ 99% of parts reach a terminal state (pass, fail, fermata); none are orphaned.
- **Efficiency:** thrash guard cuts wasted tokens on failing parts by ≥ 50% compared with no guard (measured on dogfood).
- **Adoption (post-launch):** GitHub stars, external plugin or instrument contributions, shared scores.

## 12. Competitive positioning

| | Concertmaster | LoopForge | Cezar | Conductor | Gas Town |
|---|---|---|---|---|---|
| Multi-stage pipelines | ✅ | ✅ | ✅ | ❌ | partial |
| Stages across machines | ✅ | partial | ❌ | ❌ | ❌ |
| Load balancing across machines | ✅ | ❌ | ❌ | ❌ | ❌ |
| Quota/budget-aware scheduling | ✅ | ❌ | partial | ❌ | ❌ |
| Custom instruments / plugins | ✅ | ❌ | ❌ | ❌ | ❌ |
| Web + TUI + CLI | ✅ | web + CLI | web + CLI | desktop | CLI |
| Two-way chatops | ✅ (v1) | ❌ | one-way | ❌ | ❌ |
| Analytics + adapter comparison | ✅ | ❌ | ❌ | ❌ | ❌ |
| Self-hosted, OSS | ✅ | ✅ | ✅ | ❌ | ✅ |

Positioning line: *"Run coding agents like an orchestra, not a pile of terminals."*

## 13. Risks

| Risk | Impact | Mitigation |
|---|---|---|
| Scope explosion | Never ships | Strict MVP cut; dogfood first; plugins absorb long-tail requests |
| Vendors ship their own background agents | Less differentiation | Stay multi-vendor, self-hosted, distributed; lean on analytics and comparisons |
| Agent CLIs change flags or output | Broken instruments | ACP first; version-pinned instruments; contract tests per instrument |
| ACP maturity gaps | Missing usage/cost data | CLI fallback; parse usage from CLI JSON output |
| Runaway spend | Real money lost | Budgets enforced before dispatch; kill switch; alerts |
| Prompt injection from issues | Repo or credential compromise | Untrusted tagging, sandbox by default, scoped short-lived creds |
| Unattended slop merges | Bad code in main | Deterministic gates, fermata before merge by default, PR survival tracking |

## 14. Open questions

1. ~~Name~~ Decided: Concertmaster under `saembit`. Still to check: domain, npm scope `@saembit`.
2. ~~License~~ Decided: MIT.
3. ~~Durable execution~~ Decided: built-in engine behind an `Engine` interface.
4. ~~Web stack~~ Decided: React + Vite SPA.
5. **Subscription ToS:** running consumer Claude/ChatGPT plans headless 24/7 may violate provider terms. Plan: API keys are the documented default; subscription login is supported "as is" per instrument, with a warning, and never pooled.
6. Monorepo layout: `cmd/cm`, `internal/...`, `proto/`, `web/`, `instruments/`?
7. Should the MVP web UI be read-only, or include the fermata approve button?

## 15. Appendix: references

- Agent Client Protocol: https://zed.dev/acp
- OpenTelemetry GenAI semantic conventions: https://opentelemetry.io/docs/specs/semconv/gen-ai/
- LoopForge: https://github.com/Tencent/LoopForge
- Cezar: https://github.com/open-mercato/cezar
- Conductor: https://docs.conductor.build/
- awesome-agent-orchestrators: https://github.com/andyrewlee/awesome-agent-orchestrators
