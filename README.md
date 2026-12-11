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
- **Safe by default**: the server refuses to listen beyond loopback without tokens, and chair and operator tokens are separate audiences
<!--TODO: agent instruments (ACP), sandbox, quotas, analytics, web UI, TUI, Discord-->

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

### Across machines

```sh
# On the server
export CM_OPERATOR_TOKEN=$(openssl rand -hex 32) CM_CHAIR_TOKEN=$(openssl rand -hex 32)
cm server --listen 0.0.0.0:7600 --db /var/lib/cm/cm.db

# On every worker
cm chair --server http://server:7600 --chair-token "$CM_CHAIR_TOKEN" --labels docker --slots 4

# From your laptop
export CM_SERVER=http://server:7600 CM_TOKEN="$CM_OPERATOR_TOKEN"
cm perform --wait score.yaml
```

TLS isn't built in yet, so for now run it over Tailscale or WireGuard, or put it behind a reverse proxy that terminates TLS.

### Commands

| Command | What it does |
|---|---|
| `cm dev` | Server and one chair in one process |
| `cm server` | Control plane |
| `cm chair` | Worker that leases and runs parts |
| `cm perform <score>` | Start a performance (`--wait`, `--key`, `--priority`, `--project`) |
| `cm ps` / `cm get <id>` / `cm cancel <id>` | Inspect and stop performances |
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
