# batonboard / backend-go

Go backend for batonboard — a system where humans and AI agent CLIs (Claude Code, Codex) collaborate on tasks from a web dashboard. Agents run on daemons on remote (or local) machines. Two product surfaces: a **Board** (task lifecycle todo → running → review → done) and **Chat** (free-form multi-agent conversations over a project directory).

The same Go code produces three entrypoints: a central **server**, a per-machine **daemon**, and a macOS **desktop** app (Wails) that runs both in one process with no login.

## Architecture

Two long-running binaries plus a shared protocol layer:

```
┌──────────────────────────────────────────────────────────────────────┐
│                          batonboard-server                          │
│                                                                      │
│  Browser ──cookie──▶ /api/*         REST (email+password auth)       │
│  Browser ──cookie──▶ /ws/dashboard  realtime task / runtime events   │
│  Daemon  ──token───▶ /ws/daemon     RPC + streaming events           │
│                                                                      │
│  SQLite (WAL, pure-Go) OR MySQL 8.0 (DB_DRIVER=mysql)                 │
│    ← users, sessions, runtimes, agents, tasks, messages,             │
│      conversations, watchers, marketplace_sources, app_settings …    │
│  Self-migrates on boot (no external migration tool)                  │
│  SPA + browser-extension embeddable into the binary (build tags)     │
└──────────────────────────────────────────────────────────────────────┘
          ▲  WebSocket (JSON frames, pkg/protocol)
          │
┌─────────┴────────────────────────────────────────────────────────────┐
│                          batonboard-daemon                          │
│                                                                      │
│  Connects to server WS with a persistent token; reconnect loop       │
│  Probes `claude --version` / `codex --version`, reports capabilities │
│  Receives run_task / chat_message / cancel commands                   │
│  Spawns agent subprocess → parses stream-json → emits task_events    │
│  Dir-browse RPC (gated by browse_roots); team-mcp stdio bridge       │
└──────────────────────────────────────────────────────────────────────┘
```

### Key Concepts

| Concept | Description |
|---------|-------------|
| **Runtime** | A machine running the daemon. Belongs to one user. Tracks online/offline + capabilities (which harnesses it can run). |
| **Agent** | A **portable capability manifest** — name, capabilities (marketplace plugin IDs), harness (claude/codex), sandbox toggle, model, max-concurrent. **Not bound to a runtime or working dir**; the per-task workspace is built from the manifest at dispatch. Creating an agent is a pure DB insert (no daemon needed). Agents are `private` or `public` (shared read-only to everyone). |
| **Task** | A unit of work (todo → running → review → done). Has messages (chat history), an assigned agent, a reviewer, and a conclusion. |
| **Conversation** | Chat mode: a free-form multi-agent thread over a shared project dir. Always on in the desktop build; team servers opt in via `CHAT_ENABLED`. |
| **Watcher** (auto-import rule) | Admin-owned, team-wide rule that periodically pulls Jira issues / GitHub PRs by query and imports them as tasks. |
| **Pairing** | How a daemon registers: daemon gets a code, user approves in the SPA, daemon claims a token. |

### Package Layout

```
cmd/
├── server/       HTTP server entrypoint
├── daemon/       On-host daemon (login, run, status, logout, team-mcp bridge)
└── desktop/      Wails v3 macOS app (server + daemon in-process, no login)

internal/
├── config/          Env-based config (.env supported)
├── auth/            Email+password register/login, session cookies, RequireAuth
├── pairing/         Daemon pairing flow (start → preview → approve → claim)
├── daemoncli/       Daemon CLI helpers: credentials file, login flow
├── db/              Schema + boot-time self-migration; SQLite + MySQL dialects
├── server/          chi router + all REST handlers (tasks, agents, watchers,
│                    marketplace, conversations, settings, team, reset …)
├── daemonws/        Server-side WS hub: daemon/dashboard conns, heartbeat
│                    watchdog, RPC dispatch, task_event ingestion
├── daemonrt/        Daemon runtime: WS client, reconnect, capability probing,
│                    dir browser, task runner, team-mcp bridge
├── capabilities/    Discover installed plugins/skills/MCPs; marketplace shell-outs
├── taskspace/       Per-task workspace construction
├── ticketprovider/  Jira/GitHub fetch clients
├── watcher/         Auto-import runner (scan, cursor, dedup, 3-tier assign)
├── notify/          Teams webhook notifications (task-ready-for-review card)
├── secretbox/       Per-user integration-token encryption (ENCRYPTION_KEY)
├── desktop/         In-process stack for the Wails build
├── webui/           Embedded SPA serving
└── extbundle/       Embedded browser-extension serving (GET /extension.zip)

pkg/
├── protocol/        Shared JSON frame envelope + all message types
└── agentkind/       Agent backend abstraction + Claude / Codex / Mock impls
```

## Prerequisites

- Go (version pinned in `backend-go/go.mod`; CI builds on the internal Go 1.24 FIPS image)
- Node.js ≥ 20 (for the frontend, when serving/embedding the SPA)
- `claude` and/or `codex` CLI on the daemon machine, already logged in

There is **no Google OAuth** — auth is email + password (self-registration). Local dev can bypass login via `DEV_AUTH_BYPASS_EMAIL` (`/dev/login`).

## Quick Start

All commands run from the **repo root** (parent of `backend-go/`).

### Dev mode (three terminals)

```bash
# Terminal 1: backend server (local email login, no OAuth)
make dev-server EMAIL=you@example.com

# Terminal 2: Vite SPA with HMR (proxies /api to :8787)
make dev-frontend

# Terminal 3: pair + run the daemon
make dev-daemon-config                       # safe default: only /tmp/agents
#   make dev-daemon-config BROWSE_ROOTS=$HOME/Developer/myproject   # expose a real project
make dev-daemon-login                        # optional explicit (re)pair
make dev-daemon
```

Open http://localhost:5173. With `DEV_AUTH_BYPASS_EMAIL` set, hit `/dev/login` to sign in without a password.

### Single terminal (no HMR)

```bash
make dev-once EMAIL=you@example.com
```

### Build

```bash
make build            # server + daemon + SPA
make build-server     # → backend-go/bin/server
make build-daemon     # → backend-go/bin/daemon
make server-embed     # single self-contained server (SPA + extension embedded)
make release          # cross-compile all platforms → dist/ + checksums (VERSION=v1.2.3)
```

Desktop app: `scripts/build-desktop-app.sh` → `dist/Open Kanban.app` (see repo-root README).

### Install / cross-compile

```bash
make install                          # → ~/.local/bin/batonboard-{server,daemon}
make install PREFIX=/usr/local        # system-wide
make dist-daemon GOOS=linux GOARCH=amd64   # → dist/batonboard-daemon-linux-amd64
```

## Configuration

The server reads env vars (optional `.env` in cwd). Everything has a sane default — it boots with none set.

| Variable | Default | Description |
|----------|---------|-------------|
| `PORT` / `HOST` | `8787` / `127.0.0.1` | Listen address |
| `DATA_DIR` | `~/.batonboard/data` | SQLite location (`server.db`) |
| `SERVER_URL` | `http://localhost:8787` | Public URL behind a reverse proxy |
| `DASHBOARD_URL` | = `SERVER_URL` | SPA origin (deep-links, notifications) |
| `COOKIE_SECURE` | `false` | Set `true` behind HTTPS |
| `CHAT_ENABLED` | `false` | Open chat mode on a team server (desktop always has it) |
| `ADMIN_EMAIL` | bootstrap admin | Account allowed to edit team-wide settings / watchers |
| `DB_DRIVER` | `sqlite` | `mysql` + `DB_SERVICE_*` for MySQL 8.0 |
| `DB_SERVICE_HOST/USER/PASSWORD/SSL…` | — | MySQL connection (when `DB_DRIVER=mysql`) |
| `ENCRYPTION_KEY` | — | base64(32B); enables per-user integration-token storage |
| `FRONTEND_DIR` | `../frontend/dist` | Built SPA path (when not embedded) |
| `DEV_AUTH_BYPASS_EMAIL` | — | Enables `/dev/login` (dev only; also flips the build into single-user "local mode") |

Integrations — set the whole group to enable:

| Var(s) | Enables |
|---|---|
| `ATLASSIAN_DOMAIN`, `ATLASSIAN_EMAIL`, `ATLASSIAN_API_TOKEN` | Jira auto-import |
| `GITHUB_TOKEN` | GitHub Enterprise auto-import (PRs awaiting review) |

The daemon reads `~/.config/batonboard/daemon.yaml`; absent → safe default (`/tmp/agents` only). Credentials live in `~/.config/batonboard/credentials.json` (written by `login`, cleared by `logout`).

```yaml
browse_roots:
  - /tmp/agents                      # throwaway workspaces (auto-created)
  - ~/Developer/myproject            # one entry per project you want agents to touch
```

### `browse_roots` — the daemon's filesystem allow-list

`browse_roots` is the **only** filesystem permission boundary the daemon enforces. The server has no filesystem access of its own; every dir-related action (browsing for a working dir, validating a working dir, removing a working dir on agent delete) is a WS RPC to the daemon, and the daemon refuses any path that doesn't fall under one of the configured roots.

**What it protects.** Three RPC entry points are gated by it (`internal/daemonrt/dirbrowse.go::resolveSafe`):

| RPC | What it does | Where it's called from |
|---|---|---|
| `req:list_dir` | Returns a one-level directory listing | Create-Agent "Browse" picker |
| `req:validate_dir` | Stats / mkdir-on-request a candidate workspace | Create-Agent submit |
| `req:remove_dir` | `rm -rf` a directory | Delete-Agent with `delete_workdir=true` |

**How a path is accepted.** `resolveSafe(p)`:

1. Expand a leading `~` to `$HOME`. Reject non-absolute paths.
2. `filepath.Clean` — strips `..` segments, resolves `/a/./b`, etc. A traversal like `~/Developer/../../etc/passwd` collapses to `/etc/passwd` before the next check.
3. **Prefix match** against every configured root: the cleaned path must equal a root, or start with `root + "/"`. Anything else → `path outside browse_roots`.
4. `os.Lstat` — reject if the top-level entry is a symlink. Cheap defense against `~/Developer/safe -> /etc` shortcuts. Inner directory listings also skip symlinks (`readDirSafe`).

**Default root and auto-create.** With no `daemon.yaml` the daemon's only root is `/tmp/agents` (`DefaultBrowseRoots`) — agents can ONLY operate inside throwaway workspaces, nothing in `$HOME` is reachable. `/tmp/agents` is `MkdirAll`-ed at startup (any `/tmp/*` root is, via `autoCreateRoot`); `$HOME` paths are never auto-created — they have to exist already to make it into the resolved root list. Nonexistent / unreadable configured roots are silently dropped, so a `daemon.yaml` listing a project that's missing on this machine still lets the daemon start, just with fewer roots.

Granting an agent access to a real project is an explicit decision: add a line to `daemon.yaml` per project. The default keeps the blast radius at "the AI can `rm -rf` its own sandbox" and nothing more.

**Extra rules in `req:remove_dir`.** `RemoveDir` is the only RPC that mutates dramatically, so on top of `resolveSafe` it also:

- **Refuses to delete a configured root itself** — `/tmp/agents` stays, but `/tmp/agents/<slug>` can go. So even with an over-broad `browse_roots: [/]`, the daemon won't `rm -rf /`.
- Treats a missing target as success (idempotent).
- Requires the target to be a directory (rejects regular files).

**Other layers around it.** The server adds its own per-runtime ownership check (`userOwnsRuntime`) so users can't address a runtime they don't own, plus a 409 `agent_busy` short-circuit if a task is currently running on the agent being deleted. Those are policy, not filesystem safety — the daemon's `browse_roots` is what guarantees a hostile or buggy server **can't** point at `~/.ssh` and get a rm.

**Tightening.** To narrow the blast radius, set `browse_roots` explicitly in `daemon.yaml` to just the directories you want the dashboard to touch on this machine. Especially: drop `/tmp/agents` from the list if you don't use the throwaway-workspace flow.

## API Overview

### Auth (email + password)
- `POST /auth/register` — Create an account
- `POST /auth/login` — Sign in (sets session cookie)
- `POST /auth/logout` — Destroy session
- `POST /auth/token` — Issue/exchange a token
- `GET /dev/login` — Dev bypass (only when `DEV_AUTH_BYPASS_EMAIL` is set)

### REST (cookie-authed, selection)
- `GET /api/me`, `GET /api/version`, `GET /api/health`
- `GET|POST /api/agents`, `PATCH /api/agents/{id}`, `POST /api/agents/{id}/visibility`, `DELETE /api/agents/{id}` (`?delete_workdir=true` also rm -rf's the workspace via the daemon)
- `GET|POST /api/tasks`, `/api/tasks/{id}/{start,chat,cancel,retry,complete,archive,messages,attachments}`
- `GET|POST /api/conversations`, `/api/conversations/{id}/{message,cancel,archive,reports}`
- `GET|POST /api/watchers`, `/api/watchers/{id}`, `/api/watchers/{id}/run`, `/api/watchers/sources` (admin-only mutations)
- `GET|POST /api/marketplace/sources`, `/api/marketplace/sources/{id}/{plugins,sync}`
- `GET /api/runtimes/{id}/{list-dir,capabilities}`, `POST /api/runtimes/{id}/{mkdir,marketplace/install}`
- `GET /api/settings` / `PUT`, `GET /api/team/{members,runtimes}`, `POST /api/reset`

### WebSocket
- `/ws/daemon` — Daemon connection (Bearer token). Frames: register, heartbeat, task_event, agents_changed, RPC (list_dir, validate_dir, remove_dir, team-mcp)
- `/ws/dashboard` — Browser connection (session cookie). Receives: runtime_state, task_event, task_update

### Pairing (daemon registration)
- `POST /api/daemon/pairing/start` · `GET …/preview` · `POST …/approve` · `POST …/claim`

## Database

SQLite (WAL) by default, or MySQL 8.0 (`DB_DRIVER=mysql`). Schema self-migrates on boot from `internal/db` (no external tool). MySQL 8.0 is required for the MySQL path (expression column defaults + CHECK constraints). Core tables include:

`users` · `sessions` · `runtimes` · `daemon_tokens` · `pairing_codes` · `agents` · `tasks` · `messages` · `conversations` · `watchers` · `marketplace_sources` · `user_seeded_marketplaces` · `app_settings`

```bash
make db          # sqlite3 shell on the dev DB
make tables      # list tables
make reset-db    # wipe DB + daemon creds for a clean start
```

## Testing

```bash
make test        # go test ./... -count=1
make test-short  # skip slow tests
```

CI runs `go test ./...` + golangci-lint on every PR (see `../docs/CICD.md`). MySQL DDL parity test: see `../deploy/README.md` (`TestMySQLMigrations`).

## Agent Backends

The daemon supports pluggable backends via `pkg/agentkind.Backend`:

- **Claude** — Spawns `claude` in stream-json mode; parses streaming JSON events; `--resume` for chat follow-ups.
- **Codex** — Drives OpenAI's `codex app-server` over stdio (`app-server --listen stdio://`), modern raw-v2 notification protocol.
- **Mock** — Canned responses for tests (no real CLI needed).

The daemon probes installed CLIs at startup and re-probes periodically, reporting capabilities so the dashboard knows which harnesses each runtime supports.
