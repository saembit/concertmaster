<div align="center">

# 🎻 Concertmaster

**Run coding agents like an orchestra, not a pile of terminals.**

Self-hosted control plane that splits LLM-driven development into an assembly line of stages, runs each stage on any machine you own, and keeps it going 24/7.

[![CI](https://github.com/saembit/concertmaster/actions/workflows/ci.yml/badge.svg)](https://github.com/saembit/concertmaster/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

</div>

<!--TODO: demo gif of a performance running overnight-->

## 📖 About

So the idea is pretty simple, you write a **score** (a pipeline file) made of **sections** like plan, code, test and review, and Concertmaster hands each section to a **chair** (a worker) on whatever machine fits it, the same VM, a GPU box, a sandbox VM, anything that can reach the server. Chairs pull work, so load balancing falls out for free, and every lease is fenced so a chair that drops off the network can never clobber the result of the chair that took over.

Now the long term goal is plugging in agents like Claude Code, Codex, OpenCode and Hermes as **instruments**, scheduling around rate limits and budgets, catching agents that loop, and telling you on Discord what happened and what it cost. The full plan lives in [docs/PRD.md](docs/PRD.md) and [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

> **Status:** early. M0 and M1 from [docs/TASKS.md](docs/TASKS.md) are in: the core loop runs shell sections across chairs, durably, with retries and loops. Agent instruments, the web UI and the TUI come next.

## ✨ Features

- **One binary**: `cm` is the server, the chair, the CLI and dev mode
- **Durable**: every state change is one SQLite transaction plus a journal entry; restart the server mid-run and the performance still finishes
- **Fenced leases**: chairs heartbeat; a lost chair's lease expires and the part moves to another chair, and the old holder's late result is refused
- **Retries that make sense**: `max_attempts` for real failures, and a separate budget for platform failures like a chair restarting, so a reboot doesn't fail your run
- **Loops**: `on_fail: { goto: build, max_loops: 3 }` sends a failed test back to the coding stage a bounded number of times
- **Labels**: sections ask for `chair: { labels: [gpu] }` and only matching chairs take them
- **Agents as instruments**: **Claude Code** and **Codex** run over the [Agent Client Protocol](https://agentclientprotocol.com) when the adapter is installed, or headless through their CLIs when it isn't
- **Feedback loops**: when a test section fails and loops back, its output lands in the coding agent's next prompt
- **Permissions per section**: `read_only`, `edit` or `full`, enforced on ACP permission requests and mapped to each CLI's own modes
- **Diffs and spend**: every part records the diff it left behind and the tokens and dollars it used; `cm diff` and `cm get` show them
- **Quota aware**: a rate limited agent is out of quota on every chair until the provider's hint (else 5m, 15m, 60m), and `fallback: [claude-code]` switches instruments instead of waiting, all without using up attempts
- **Thrash guard**: when a section keeps failing the same way across loops (3 in a row, with timings, hashes and ports ignored), the performance stops instead of burning tokens; `guard: { same_failure: N }` tunes it and applies it to plain retries too, `0` turns it off
- **Sandboxes**: `sandbox: { image: golang:1.26, network: deny }` runs a shell section in a locked down container (no network, no capabilities, your uid, only the section's env) on any chair with Docker or Podman
- **Budgets**: `budget: { usd: 5, tokens: 2000000 }` fails a performance that spends past it, and `cm server --daily-usd 50` stops all leasing for the rest of the day (UTC)
- **Work moves between machines**: give a score `workspace: { repo: ..., ref: main }` and every part gets a fresh checkout; its result goes back to the server's git relay as a commit, so the next section can run on any chair
- **Merges for fan in**: a section that needs two others starts from both of their results merged; a real conflict fails it once instead of retrying the same merge
- **Safe by default**: the server refuses to listen beyond loopback without tokens, and chair and operator tokens are separate audiences
<!--TODO: sandbox, quota failover between agents, PR output, analytics dashboards, web UI, TUI, Discord-->

## ⚙️ Installation

You need Go 1.27 or newer.

```sh
git clone https://github.com/saembit/concertmaster
cd concertmaster
make build        # writes .bin/cm
```

<!--TODO: release binaries, container image, Homebrew tap, AUR package-->

## 🚀 Usage

### Try it on one machine

```sh
.bin/cm dev                                   # server + a local chair on 127.0.0.1:7600
.bin/cm perform --wait examples/scores/hello.yaml
.bin/cm ps
.bin/cm get <performance-id>
```

### A score

```yaml
name: hello
sections:
  - name: build
    instrument: shell
    run: echo "hello from build" > artifact.txt
  - name: test
    instrument: shell
    needs: [build]
    max_attempts: 2
    on_fail: { goto: build, max_loops: 2 }
    chair: { labels: [docker] }
    run: grep -q "hello from build" artifact.txt
```

Check one without a server: `cm score validate score.yaml`.

### Agents

```yaml
name: fix-issue
sections:
  - name: code
    instrument: claude-code          # or codex
    model: sonnet
    permissions: edit                # read_only | edit | full
    prompt: "Task: {{ .Params.task }}. Keep the change small and add a test."
  - name: test
    instrument: shell
    needs: [code]
    run: go test ./...
    on_fail: { goto: code, max_loops: 3 }   # the failing output goes into the next prompt
```

```sh
cm perform examples/scores/fix-issue.yaml -p task="add a /healthz endpoint" --wait
cm diff <part-id>                    # what the agent changed
```

A chair offers `claude-code` when it finds `claude-agent-acp` or `claude-code-acp` (ACP) or `claude` (CLI) on its PATH, and `codex` when it finds `codex-acp` or `codex`. The `agents:` block in the chair config pins a mode or a custom command, see [`examples/config/chair.yaml`](examples/config/chair.yaml).

> Running a consumer subscription unattended around the clock may break your provider's terms; API keys are the safe path.

### Notifications

Add a `notify` block to the server config and Concertmaster tells Discord, or any HTTPS webhook, when a run fails, opens a pull request or trips a guard, plus a daily digest:

```yaml
notify:
  - name: discord
    discord: { url: "https://discord.com/api/webhooks/<id>/<token>" }
    digest_at: "09:00"           # UTC
  - name: ops
    webhook: { url: "https://hooks.example.com/cm", secret: "<random string>" }
    events: [performance.failed, performance.succeeded, output.done, output.failed, guard.tripped]
```

A notification is written in the same transaction as the event it reports, so none are lost across a restart, and Discord rate limits are waited out. Webhook calls carry `X-CM-Timestamp` and `X-CM-Signature` like cue webhooks, so you can check them the same way.

### Cues

Register a score and it starts on its own:

```yaml
name: triage
cues:
  - cron: "0 3 * * *"                               # UTC
    params: { task: "sweep the flaky tests" }
  - webhook: {}                                     # POST /hooks/<project>/triage, HMAC signed
  - github_issue: { repo: you/your-repo, label: agent }
sections:
  - name: code
    instrument: claude-code
    permissions: read_only
    prompt: "Look into {{ .Params.issue_title }}: {{ .Params.issue_body }}"
```

```sh
cm score apply triage.yaml --project web       # prints the webhook URL and secret once
cm server --github-webhook-secret "$SECRET"    # then point a GitHub issues webhook at /hooks/github
cm perform triage --project web                # or run it by hand
```

Add an output and a run that succeeds becomes a pull request:

```yaml
output:
  github_pr:
    repo: you/your-repo
    title: "fix: {{ .Params.issue_title }}"
    body: "Closes #{{ .Params.issue_number }}"
    draft: true
```

The server pushes the last section's result to `cm/<performance>` and opens the PR with `--github-token` (a fine grained token limited to the repos you mean). `cm get <id>` shows the link.

A cron cue skips a tick while its last run is still going, and a webhook `key` or a GitHub redelivery never starts the same work twice. Issue text is written by whoever opened the issue, so treat it as untrusted in prompts.

### Across machines

```sh
# On the server
export CM_OPERATOR_TOKEN=$(openssl rand -hex 32) CM_CHAIR_TOKEN=$(openssl rand -hex 32)
cm server --listen 0.0.0.0:7600 --db /var/lib/cm/cm.db --tls-cert cert.pem --tls-key key.pem

# On every worker
cm chair --server https://server:7600 --chair-token "$CM_CHAIR_TOKEN" --labels docker --slots 4

# From your laptop
export CM_SERVER=https://server:7600 CM_TOKEN="$CM_OPERATOR_TOKEN"
cm perform --wait score.yaml
cm chairs
```

A private certificate works too: pass it to chairs and the CLI with `--ca-cert cert.pem` (or `CM_CA_CERT`).

Every flag can live in a YAML file instead, keyed by flag name: `~/.config/cm/server.yaml`, `~/.config/cm/chair.yaml`, or `--config path`. Flags and `CM_` variables win over the file.

Without `--tls-cert` the server speaks plain HTTP, which is fine on loopback, Tailscale or WireGuard; it warns when you serve plain HTTP off loopback.

The server keeps a git relay next to its database (`--relay-dir`, or `--no-relay` to turn it off). It fetches each score's `workspace` repo with its own git credentials, so chairs never need GitHub access; chairs fetch and push over the same port with their chair token. You can look at any part's result with plain git:

```sh
git fetch https://x:$CM_TOKEN@server:7600/git/default.git refs/cm/perf/<performance-id>/parts/<part-id>/<lease-epoch>
```

With no `workspace`, a performance starts from an empty repository; with the relay off, sections fall back to sharing a scratch directory on one chair.

### Commands

| Command | What it does |
|---|---|
| `cm dev` | Server and one chair in one process |
| `cm server` | Control plane |
| `cm chair` | Worker that leases and runs parts |
| `cm perform <score>` | Start a performance (`--wait`, `-p name=value`, `--key`, `--priority`, `--project`) |
| `cm ps` / `cm get <id>` / `cm cancel <id>` | Inspect and stop performances |
| `cm diff <part-id>` | The diff a part left in its workdir |
| `cm score apply <score>` / `cm score list` / `cm score remove <name>` | Register a score so its cues start it |
| `cm stats [--since 7d] [--by section\|instrument\|model\|project\|chair\|score\|day]` | Cost, tokens, pass rates, durations and failures |
| `cm chairs` | Chairs the server has seen, their labels and how many parts they hold |
| `cm score validate <score>` | Check a score offline |
| `cm version` | Build info |

Every client command takes `--json`.

## 🛠️ Development

```sh
make test     # unit + integration tests
make race     # same, with the race detector
make cover    # coverage across packages
make lint     # golangci-lint
make gen      # regenerate protobuf and Connect code (needs protoc)
```

The layout and the reasoning behind it are in [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md), and the milestone checklist is in [docs/TASKS.md](docs/TASKS.md).

## 📜 License

[MIT](LICENSE) © Saembit
