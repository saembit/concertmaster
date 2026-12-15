# Concertmaster campus: shared GB10s for students

| Field | Value |
|---|---|
| Status | Plan v0.1, phase 1 done |
| Fork of | [saembit/concertmaster](https://github.com/saembit/concertmaster) |
| Owner | Layer Zero (UNLV) |
| Last updated | 2026-12-14 |

So the goal here is turning Concertmaster into the layer that sits on top of the GitHub OAuth and vLLM setup university IT runs on the two donated Nvidia GB10s (DGX Spark, aarch64, 128GB unified CPU/GPU memory each, linked by a cable). A student logs in, their **sector** (their workspace, agent setup, tasks and limits) loads in a sandboxed container, connects to the models on vLLM, and when their capped time runs out it **ramps down**, saving a handoff and its state so the next login picks up where it stopped.

Anything generic gets built so it can be PR'd back to upstream, and only campus config (org name, GB10 images, linked mode) stays here.

## Terms

| Term | Meaning |
|---|---|
| Sector | A user's unit: owner, members, config (instruments, model, LoRA, image, permissions, memory cap, time quota, scores). Its id is the `project` string performances already carry |
| Session | A loaded sector running on a chair, with a deadline. Its own leased entity, not a part, since parts have a 45m wall clock and retry semantics |
| Ramp down | The ladder a session walks as its deadline nears, ported from cman (the low battery wind down tool for Claude Code) |
| Handoff | The note an agent writes when it winds down; shown and fed back on the next session |
| Box A / Box B | Shared inference box / bookable box, or both together in linked mode |

## Ramp down ladder

The deadline is the earliest of every trigger: time quota left, session cap, an admin or maintenance ramp down, a mode switch, memory pressure, an upcoming booking. Deadlines only ever move earlier, except when an admin clears a ramp down.

| Stage | Default | What happens |
|---|---|---|
| `warn` | T-15m | Student is warned (web, Discord, SSH stderr) |
| `wind_down` | T-10m | Agents are told to finish the current step, start nothing new and write a handoff, by hook or by the model gateway injecting the message |
| `checkpoint` | T-2m | `SIGUSR1` to every process in the container so jobs checkpoint |
| `term` | T-0 | `SIGTERM`, snapshot of workspace and home volume |
| `kill` | T+30s | `SIGKILL`, memory released |

A session that opens with its deadline already close jumps straight to the right stage.

## Phases

### Phase 1: openai instrument, sectors, ramp down core

> **Status:** done on `campus/phase-1`. Sessions keep the config they opened with, so reapplying a sector only changes later sessions. Every sector call still runs as the single operator token, so any operator can change any sector until phase 2 adds per user roles.

No GPU, podman or GitHub needed; pure logic and stored state behind tests with SQLite and a fake clock.

- `internal/instrument/openai.go`: a tool-less instrument that POSTs to `{base_url}/chat/completions` for triage, summary and judge sections; usage from the response, 429/503 to `ReasonRateLimited` with `Retry-After`, the model name doubling as the vLLM LoRA adapter name
- Agent harnesses (codex, opencode over ACP) keep doing tool use, pointed at vLLM by a chair `endpoints:` block that sets `OPENAI_BASE_URL`/`OPENAI_API_KEY`; we do not write our own tool loop
- `internal/sector/`: sector YAML parse and validate
- `internal/rampdown/`: the ladder, deadline math, agent states (`busy`, `idle`, `parked`, `unknown`) and the wind down messages
- Store: migration `0010_sectors.sql` with `sectors`, `sector_members`, `sector_sessions`, `handoffs`
- Engine: apply a sector, open a session (deadline respects quota already used), sweep ramp downs (each stage journaled and notified once), record handoffs, end a session
- API and CLI: `SectorService`, `cm sector apply|list|get|rampdown|sessions`

### Phase 2: GitHub OAuth, RBAC, tenancy

- `internal/auth/`: hashed API tokens, GitHub OAuth web flow plus device flow for `cm login`, org membership check (`read:org`), team to role mapping, owner/operator/viewer per sector plus fleet admin
- The auth interceptor resolves static or DB tokens to a principal; static tokens stay so `cm dev` works without GitHub
- One `scopeFilter(ctx)` used by every handler, and a test that calls every RPC as a foreign user
- Migration `0011_auth.sql`: `users`, `api_tokens`, hash chained `audit`

### Phase 3: sessions on chairs, ramp down delivery, model gateway

- Chairs lease sessions the same way they lease parts (they still pull, the server never dials out); `SessionHeartbeat` reports agent state and memory pressure and gets back the stage and deadline
- `internal/chair/podman.go`: rootless podman with a cgroup memory cap, arm64 images, `cm` mounted read only for `cm hook`
- `internal/gateway/`: an OpenAI reverse proxy on each chair that meters tokens per sector, injects the wind down message from `wind_down` on, and marks agents busy while requests are in flight
- Snapshots: workspace to `refs/cm/sector/<id>/snap/<session>` on the relay (the pre-receive allowlist has to grow), home volume as a capped tar
- Sector containers reach the gateway and nothing else: a third sandbox network mode

### Phase 4: SSH gateway

- `internal/sshgw/` on `golang.org/x/crypto/ssh`: `ssh <sector>@host`, keys from `github.com/<login>.keys` for owners and members, `ed25519` and `sk-ssh-ed25519` only
- Only `session` channels with `pty-req`, `shell`, `exec`, `window-change`; `direct-tcpip`, `tcpip-forward`, agent and X11 forwarding are refused
- The chair opens an `Attach` stream to carry the PTY, so the server still never dials a chair
- Keys and tokens revoked on the GitHub `organization` `member_removed` webhook; every connection audited
- Ramp down warnings on stderr, channel closed at T-0

### Phase 5: sharing the two boxes

- Memory aware admission: sections and sectors declare `resources: {memory}`, chairs report free unified memory (MemAvailable minus a reserve for vLLM), the scheduler admits by memory, memory pressure becomes a ramp down trigger
- Bookings: `cm book`, a booked box refuses other sectors, an upcoming booking feeds the deadline
- Linked mode: a `fleet_mode` of `split` or `linked`, switching only after a fleet wide ramp down reaches T-0, chairs picking up new labels from the lease response

## Known conflicts with upstream design

1. Chairs pull: the SSH PTY needs a chair initiated `Attach` stream
2. Sessions are a new entity next to parts
3. The relay ref allowlist (`refs/cm/perf/`) grows `refs/cm/sector/`
4. Agents in containers closes the M4 gap, and the sandbox gets a third network mode
5. Chairs on the boxes require podman
6. The new time quota is `time_quota`, kept apart from the per instrument `quota`
7. `ARCHITECTURE.md` mentions buf, `make gen` actually uses protoc

## Open questions for IT

- vLLM `--tool-call-parser` setting, which decides whether agent tool calls work
- Rootless podman with cgroup v2 memory delegation on the boxes
- Remote access through the campus VPN only, and whether SSH into sectors is allowed
- How free unified memory is best read on GB10 (`nvidia-smi` is unreliable there)

<!--TODO: research plan (graceful agent preemption, memory aware admission), metrics, IRB-->
