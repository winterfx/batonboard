# batonboard — Runtime 与全流程（Onboard / Task Lifecycle / Chat）

> 本文档完整描述 batonboard 的运行时架构与端到端流程：daemon **配对/上线（onboard）**、agent **manifest 与落地**、task **生命周期**（todo → running → review → done → archive）、**chat 模式（多 agent 会话）**、capability/plugin、以及 watcher 自动导入。所有引用均指向 `backend-go/`（`backend/` 为 Node 遗留参考，不在此列）。
>
> 配套架构图：`backend-go/docs/architecture-flow.png`（注意：图为 Board 模式早期版本，agent 解耦 runtime、chat 模式尚未入图）。

---

## 0. 三个进程，一句话各自的职责

| 角色 | 入口 | 职责 |
|---|---|---|
| **Server** | `cmd/server/main.go` | HTTP（chi）+ 两个 WebSocket hub。持有 SQLite / MySQL，不跑 agent。 |
| **Daemon** | `cmd/daemon/main.go` | 单二进制。与某个 server 配对后，用一条 WS 长连接挂上去，按需在本机 spawn `claude` / `codex` 跑 task 或会话 turn，并把事件流回传。 |
| **Frontend** | `frontend/src/` | Vite SPA。cookie 鉴权连 `/ws/dashboard`，看板 + 聊天 + agent/watcher 管理。 |

（第三形态 **desktop**：`cmd/desktop/` 用 Wails 把 server+daemon 跑在一个进程的 loopback 端口上，无登录，chat 常开。）

数据模型核心关系：

```
user 1─┬─N runtime（一台配对的 daemon = 一个 runtime；只是执行资源池）
       ├─N agent（可移植 manifest：capabilities/model/harness/sandbox/visibility，
       │         不绑定 runtime，可设 preferred_runtime_id 偏好）
       │        └─N task（todo→running→review→done→archive，dispatch 时才选 runtime）
       ├─N conversation（chat 模式：共享 workspace + 多 agent 会话）
       └─N watcher（轮询 Jira/GHE → INSERT OR IGNORE 成 task）
```

两条 WebSocket：

```
browser ──cookie──▶ /ws/dashboard ─┐
                                    ├─ Server（hub + dispatcher + SQLite/MySQL）
daemon  ──Bearer──▶ /ws/daemon  ───┘
```

帧信封统一为 `pkg/protocol/messages.go` 的 `Frame{ Type, RequestID?, Payload }`，`Payload` 是 `json.RawMessage`。`RequestID` 仅用于 RPC 请求/响应配对。

---

## 1. Daemon 配对与上线（Runtime Onboard）

这是「runtime onboard」的核心。分两段：**一次性配对（pairing handshake，拿 token）** 与 **每次启动的上线（connect + register）**。

### 1.1 端点总览（`internal/pairing/pairing.go`）

```
POST /api/daemon/pairing/start    (public)  daemon → 注册 callback，拿 13 字符 code + approve URL
GET  /api/daemon/pairing/preview  (authed)  SPA    → 用 code 拉取元数据（hostname/os/arch）
POST /api/daemon/pairing/approve  (authed)  SPA    → 创建 runtimes 行，code 置为 approved
POST /api/daemon/pairing/claim    (public)  daemon → 消费 code，换取明文 daemon token
```

### 1.2 配对握手（一次性，浏览器回调式）

Daemon 侧入口 `internal/daemoncli/login.go` `Login(serverURL)`：

```
daemon                                  server                         browser(SPA)
  │ 1. 起 localhost:PORT/callback 监听
  │ 2. POST /pairing/start ───────────▶ handleStart
  │     {callback_url,hostname,os,arch}   生成 13 字符 base32 code
  │                                       INSERT pairing_codes(status=pending,
  │                                                expires_at=now+10m)
  │    ◀───── {code, approve_url} ───────
  │ 3. 打开浏览器 approve_url（/pair?code=…）
  │                                       ◀───── 用户登录并 GET /pairing/preview
  │                                       ─────▶ handleApprove（用户填 runtime 名）
  │                                                INSERT runtimes(status=offline)
  │                                                UPDATE code: approved, 绑定 user/runtime
  │ 4. 浏览器 302 回 localhost/callback?code=…
  │ 5. POST /pairing/claim(code) ──────▶ handleClaim
  │                                                校验 approved & 未过期
  │                                                生成明文 token = "mdt_"+base64(32B)
  │                                                INSERT daemon_tokens(token_hash=sha256)
  │                                                UPDATE code: consumed
  │    ◀── {daemon_token, runtime_id, server_url}   ← 明文 token 仅此一次返回
  │ 6. 落盘 ~/.config/batonboard/credentials.json (0600)
```

- 代码生成：`handleStart` 取 8 随机字节 → base32 无填充 = 13 字符；TTL `pairingTTL = 10m`。
- Token 格式：`mdt_` 前缀 + 32 随机字节 base64url。**只存 SHA256 哈希**（`daemon_tokens.token_hash`），明文只在 claim 时返回一次。
- 配置落盘（`internal/daemoncli/`，`Credentials` 结构）：

```json
// ~/.config/batonboard/credentials.json  (mode 0600)
// 也可被 $XDG_CONFIG_HOME / $OPEN_TICKETS_CONFIG_DIR 覆盖
{
  "server_url":   "https://example.com",
  "daemon_token": "mdt_…",
  "runtime_id":   "<uuid>",
  "user_email":   "you@example.com"
}
```

### 1.3 每次上线（connect + register）

Daemon 侧 `internal/daemonrt/client.go` `Run` → `connectOnce`：

1. `daemoncli.Load()` 读 credentials。
2. `toWS(serverURL,"/ws/daemon")` 把 http(s)→ws(s)，`websocket.Dial` 带 `Authorization: Bearer <token>`，10s 超时，读上限 64 MiB（archive 时 transcript 可能很大）。
3. `caps := ProbeCapabilities(ctx)`——探测本机 `claude --version` / `codex --version`（`probe.go`），并从 `~/.config/batonboard/daemon.yaml` 读 `browse_roots`（见 `dirbrowse.go`）。探测到的 CLI 决定该 runtime 广告哪些 **harness**（server 派发时按 harness 匹配 runtime）。
4. **连上后发送的第一帧是 `register`**（`TypeRegister`）：

```go
protocol.Register{
  RuntimeID, Hostname, OS, Arch,
  Capabilities,            // 探测到的 CLI 版本（claude / codex）
  DaemonVersion,
}
```

5. 进入读循环（处理 server 下发的 `run_task` / `chat_message` / `run_conversation_turn` / `cancel_*` / RPC 等），并：
   - 每 **15s** 发 `heartbeat`；
   - 每 **5min** 重新探测 capability，若有变化发 `agents_changed`。

Server 侧 `internal/daemonws/hub.go` `HandleDaemon`：

1. 取 `Authorization: Bearer` → `pairing.LookupRuntimeByToken(db, token)`（SHA256 比对 `daemon_tokens`，`revoked_at IS NULL`）。失败 401 `bad_token`。
2. 升级 WS（读上限 64 MiB），建 `daemonConn{ userID, runtimeID, caps, lastSeen … }`，注册进 `hub.byRuntimeID[runtimeID]`。**同一 runtime 重连会把旧 socket 以 `superseded` 关闭**。
3. 收到 `register` 帧（`handleFrame`）：
   - 校验帧里的 `runtime_id` 与 token 解析出的一致，否则 `runtime_mismatch` 关闭；
   - 更新内存 `caps`/`lastSeen`；
   - `UPDATE runtimes SET status='online', last_seen_at, hostname/os/arch(COALESCE)`；
   - 向该 user 的 dashboard 广播 `runtime_state`；
   - 触发 `onRuntimeOnline` 回调——**重新 Notify 那些早于 daemon 上线就排进 todo 的 agent**（修复「server 先排队、daemon 后到」的竞态）。
4. `heartbeat` 帧只刷 `lastSeen` + DB `last_seen_at`（不广播，避免噪声）。
5. 看门狗 `sweepStaleHeartbeats`：每 5s 扫一遍，空闲 > 45s（漏 3 次心跳）的 socket 以 `heartbeat_timeout` 关闭，并 `UPDATE runtimes SET status='offline'`。

### 1.4 在线状态如何呈现

dashboard 客户端连上时，`hub.SnapshotForUser(userID)` 从 DB 读全部 runtime，再用 `byRuntimeID` 里的活连接覆盖（活连接强制 `online` + 实时 capability），逐个以 `RuntimeState` 帧推给浏览器。即：**DB 是持久态，内存 hub 是真态，活连接覆盖 DB**。

---

## 2. Agent：可移植 manifest（不绑定 runtime）

一个 agent = 一份 **manifest**：名字、角色描述、capabilities（marketplace plugin ID 列表）、model、harness（claude/codex）、sandbox 开关、visibility（private/public）、max_concurrent。**没有 working_dir，也不绑定 runtime**——工作区在每次 dispatch 时由 daemon 现场构建，runtime 在 dispatch 时按 harness + 在线状态挑选（可用 `preferred_runtime_id` 表达偏好）。

### 2.1 创建 / 编辑（`internal/server/handlers_agents.go`）

`POST /api/agents` / `PATCH /api/agents/{id}`：

- 字段：`name, description, capabilities[], visibility, max_concurrent(1–5), sandbox, model, harness`。
- 校验：`harness ∈ {claude, codex}`；**sandbox 是 claude-only**（codex agent 传 sandbox=true 直接 400）；capabilities 两个 harness 均支持（Phase 2 解禁，见 `docs/design-docs/2026-07-10-codex-plugin-capabilities-design.md`）。
- `model` 非空时最终作为 `--model` 传给 claude CLI（配合 cc-switch proxy 做 per-agent 供应商路由；模型下拉的数据来自 `GET /api/cc-switch/models`，优先调激活 provider 的 `/v1/models`）。
- 编辑改 harness 会重置该 agent 的会话记忆（session 与 CLI 强相关）。

角色落地不再发生在创建时：`description` 在**每次 dispatch** 时由 daemon 写进 per-task workspace 的 `CLAUDE.md`（task 模式，`taskspace.WriteRole`），或经 `--append-system-prompt` 注入（chat 模式，不写共享 workspace 的文件）。

### 2.2 删除（`DELETE /api/agents/{id}`）

- 先数未归档 task（`archived_at IS NULL`），**> 0 则拒绝删除**。
- `DELETE FROM agents …`，再 `dispatch.Notify(id)` 收掉该 agent 的 dispatcher goroutine。agent 没有自己的目录，无需删目录。

---

## 3. Task 生命周期（todo → running → review → done → archive）

状态机：

```
              ┌──────────── chat ────────────┐
              ▼                               │
 todo ──start──▶ running ──(agent result)──▶ review ──complete──▶ done ──archive──▶ (出板)
   ▲              │                              ▲
   └─ send 失败回滚 │                              └─ cancel 也落 review
                  └─ daemon 掉线 → done(conclusion=daemon_disconnected)
```

### 3.1 创建（`handlers_tasks.go`，`POST /api/tasks`）

`createTaskReq{ title, description, priority, assigned_agent_id, … }` →
`INSERT INTO tasks (…)`，**status 默认 `todo`**。watcher 导入的 task 额外带 `external_source` / `external_key`（见 §7）。任务可带**附件**（图片/文件，`POST /api/tasks/{id}/attachments` 上传，dispatch 时随帧下发）。
若带 `assigned_agent_id`，立即 `dispatch.Notify(agentID)` 唤醒该 agent 的 dispatcher。

### 3.2 启动与派发（`internal/server/dispatcher.go`）

- `POST /api/tasks/{id}/start`：校验 status='todo'，解析 agentID，`dispatch.Notify(agentID)`。
- **每个 agent 一条 dispatcher goroutine**（首次 `Notify` 时创建）。`consume` 循环：收唤醒 → 合并抖动 → 反复 `dispatchOne`。
- `claimNextTodo` 用**原子 SQL**（SQLite 走 `UPDATE…RETURNING`，MySQL 走事务）完成「挑最高优先级 todo → 置 running → 容量闸门」：
  - 优先级序：high(1) < medium(2) < low(3) < else(4)，再按 `created_at`；
  - 容量闸门：`(SELECT COUNT(*) … status='running') < agents.max_concurrent`（**只有 running 占额，review 释放额度**）。
- `pickOnlineRuntime(...)` 按 **harness 匹配**挑在线 runtime（优先 `preferred_runtime_id`，其次 task 已用过的 runtime，最后任意广告了该 harness 的在线 runtime）；没有可用 runtime 则不 claim。
- `hub.SendToRuntime(runtimeID, TypeRunTask, RunTask{ TaskID, AgentID, Capabilities, CapabilityMarketplaceURLs, AgentDescription, Prompt, ResumeSessionID, Sandbox, Model, Harness, Attachments })`——**帧里没有路径**：workspace 由 daemon 自行推导。
- **发送失败回滚**：`UPDATE tasks SET status='todo', started_at=NULL …`。

### 3.3 Daemon 执行（`internal/daemonrt/tasks.go` + `pkg/agentkind/`）

1. `handleServerFrame` 收 `TypeRunTask` → `taskRunner.Run`。
2. `registry.Lookup(harness)` 选 backend（`ClaudeBackend` / `CodexBackend` / mock）。
3. `runDir := taskspace.ComputePath(taskID)`（`~/.batonboard/tasks/<taskID>`，确定性，chat/retry 复用同一目录）→ `taskspace.Prepare`（幂等 mkdir）→ `taskspace.WriteRole`（角色写入 CLAUDE.md）→ 物化附件到 `attachments/` 并在 prompt 后追加路径提示 → 把 workspace 绝对路径经 status task_event 回报 server 持久化（UI 深链）。
4. `caps.ResolvePluginDirs(ctx, capabilities, marketplaceURLs)`：把 agent 声明的 plugin 解析成 pocket-home cache 路径（`pluginDirs`），经 `Run.PluginDirs` → `--plugin-dir` 注入本次 run，**不写任何 settings 文件，不修改 installed_plugins.json**（见 §6）。
5. 任务受墙钟预算约束（默认 45min，`OPEN_TICKETS_TASK_TIMEOUT` 覆盖），`cancel_task` 随时可中止。
6. `ClaudeBackend.Execute`（`pkg/agentkind/claude.go`）拼命令（核心 flags）：

```
claude -p --input-format stream-json --output-format stream-json --verbose \
       --exclude-dynamic-system-prompt-sections \
       --setting-sources project \
       [--plugin-dir <pocket/plugins/cache/…>]…  \
       [--dangerously-skip-permissions | --permission-mode plan] \
       [--settings <sandbox overlay>] [--max-turns N] \
       [--model M] [--resume <sessionID>]
```

   - `cmd.Dir = workspace`；task 模式 `--setting-sources project` 只加载 workspace 自己的 settings（隔离 daemon 宿主机配置）；
   - 每个 resolved plugin dir 产生一个 `--plugin-dir` flag（session-only 加载，不写 settings）；task 模式与 chat 模式使用相同的 `--plugin-dir` 路径（同一 pocket cache，同一 `ResolvePluginDirs` 实现）；
   - sandbox 开启时经 `--settings` 注入 OS 级文件系统沙箱 overlay（只能写 workspace 和 pocket home）；
   - **spawn env 合约**（`ClaudeBackend.buildEnv`）：`StripEnv(MergeSettingsEnv(os.Environ()), "CLAUDE_CONFIG_DIR")` — 先叠加真实 `~/.claude/settings.json` 的 `env` 块（auth token / API base / proxy），再剥掉所有 `CLAUDE_CONFIG_DIR`，最后注入 `CLAUDE_CONFIG_DIR=<pocket>`；防御性 strip 确保 daemon 以污染 shell 启动时也不会把宿主机的 home 带进子进程。
7. `CodexBackend`（`pkg/agentkind/codex.go`）走 codex **app-server**（JSON-RPC over stdio）：`thread/start` 或 `thread/resume`（带 cwd/model/developerInstructions），事件流映射成同一套 TaskEvent；多个并发 run 经 `codexhome.go` 协调 per-run `CODEX_HOME`。
8. 流式解析：`assistant`→ text / thinking / tool_use；`user`→ tool_result；`result`→ status（meta 带 usage/session_id）；终止 emit `TaskEventDone`（status `review` 或 `failed`）。

### 3.4 事件回流与落库（`internal/daemonws/hub.go` `ingestTaskEvent`）

- `text/tool_use/tool_result/error` → `INSERT INTO messages (task_id, role, kind, content, meta)`（role=agent，error 为 system）。
- `TaskEventDone`（终止帧）：
  ```sql
  UPDATE tasks SET status=?(默认 review),
      finished_at=now, updated_at=now,
      conclusion=COALESCE(?,conclusion),
      agent_session_id=COALESCE(?,agent_session_id)   -- 捕获 session_id 供 --resume
  WHERE id=?
  ```
  然后 `BroadcastTaskUpdate` + `fireTerminal`；若 `review` 还触发 `onTaskReview`（Teams 通知等）。
- 每个 TaskEvent 都 `BroadcastToUser` 扇出到该 user 的所有 dashboard。
- 终止事件经 `onTaskTerminal` 回调再 `dispatch.Notify(agentID)`，让 dispatcher 取下一条 todo。

### 3.5 Review / Chat（`POST /api/tasks/{id}/chat`）

- 校验 status ∈ {review, done} 且未归档。
- `INSERT message(role=user)` + `UPDATE tasks SET status='running'` + `BroadcastTaskUpdate`。
- 下发 `TypeChatMessage{ Content, ResumeSessionID=agent_session_id, Capabilities, …, Attachments }`；daemon `RunChat` 转成同形 `RunTask`，走同一执行路径（同一 workspace、`--resume` 续上下文）。

### 3.6 Complete（review → done）

`POST /api/tasks/{id}/complete`：校验 status='review' → `UPDATE status='done', conclusion='completed', finished_at` → `BroadcastTaskUpdate` → `dispatch.Notify(agentID)` 释放 agent。

### 3.7 Archive（done → 出板 + 持久化 transcript）

`POST /api/tasks/{id}/archive`：

1. 若是 claude task 且有 session：RPC `req:read_session_jsonl`（daemon 优先读 pocket home 下的 `projects/<cwd>/<sid>.jsonl`，迁移前会话回退至真实 `~/.claude/projects`），原子写到 `<ArchiveDir>/<taskID>.jsonl`（codex task 的归档由 daemon 从 codex 会话存档提取，失败可容忍）。
2. `DELETE FROM messages WHERE task_id=?` + `UPDATE tasks SET archived_at=now`。
3. `dispatchTaskWorkspaceCleanup` 发 `TypeCleanupTaskWorkspace`，daemon 调 `UninstallProjectPlugins`（legacy cleanup；口袋模型下通常无事可做——真实 home 的遗留条目对新会话已无效；新 `--plugin-dir` 路径不写 installed_plugins.json）再 rm 掉 per-task workspace（best-effort）。
4. 之后可 `GET /api/tasks/{id}/report.jsonl` 取归档文件做客户端 trace 渲染。

---

## 4. Chat 模式（Conversations，多 agent 会话）

Chat 与看板并列（conversation 没有 kanban 生命周期），核心对象是 **conversation**：一个**共享 workspace**（真实项目目录，经 daemon `browse_roots` 校验）+ 若干被 @ 进来的 agent。桌面版常开；团队 server 用 `CHAT_ENABLED=true` 开启。

- **会话与 session**：每个 (conversation, agent) 对保留独立的 CLI session（`conversation_agent_sessions`），turn 之间 `--resume` 续上下文；不 @ 任何人的消息按**粘性路由**送达上一个目标 agent。
- **Turn 派发**（server `conversation_orchestrate.go` → daemon `RunConversationTurn`）：不建 per-task workspace、不写共享目录的 `CLAUDE.md`——角色经 `--append-system-prompt` 注入，`--setting-sources ""` 不加载磁盘 settings，plugin 经 **`--plugin-dir`** 会话级注入（多 agent 共享一个目录而 plugin 集互不污染）。runtime 按 harness 每 turn 挑选。
- **Handoff baton**：一个 agent 的 turn 开始前，server 从已落库消息拼一段「你上次回复之后发生了什么」前置到 prompt（近 6 条、每条 400 字符截断；超长条目全文经 `HandoffFiles` 落盘到 workspace 的 `.handoff/`，baton 引用路径）。
- **Team MCP 工具**：daemon 起本地 team-MCP 端点，turn 经 `--mcp-config` 注入 `delegate`（把子任务交给会话内的另一个 agent）与 `list_teammates`；调用带 **per-turn token**（server 是唯一 token 权威，turn 结束吊销）。为防误用，注入 team MCP 的 claude turn 同时 `--disallowedTools SendMessage`（屏蔽 CLI 内建的 agent-team 工具）。工具调用走 `req:team_call`/`resp:team_call` RPC 由 server 仲裁。
- **附件**：用户上传的文件暂存 `conversation_attachments`，随 batch 第一个 turn 写进共享 workspace 的 `attachments/`。
- **归档**：conversation archive 时导出 per-agent JSONL 报告；累计 token/cost 随事件累加展示。

---

## 5. Per-task Workspace（taskspace）

`internal/taskspace/taskspace.go`（daemon 侧）：

- `ComputePath(taskID)`：`~/.batonboard/tasks/<taskID>`——**只由 task id 决定**，chat/retry 天然复用；绝对路径经 status 事件回报 server 持久化。
- `Prepare(taskDir, taskID)`：幂等 mkdir（已存在即返回）。workspace 从空目录开始，内容由 agent 自己拉（clone 等）或由附件/角色写入。
- `WriteRole(dir, role)`：把 agent description 以 `## Agent Role` 段追加进 `CLAUDE.md`（按标题幂等）。
- `WriteAttachments(dir, atts)` / `WriteHandoffFiles(dir, files)`：分别写 `attachments/`（用户上传，返回相对路径供 prompt 提示）与 `.handoff/`（会话 baton 超长全文），均做 basename 拍平防路径穿越。
- `Cleanup(taskDir, taskID)`：archive/delete 时整目录移除。

---

## 6. Capability 与 Plugin / Marketplace

> 关键约束：**capability 子系统跑在 daemon 上**（它能读本机文件系统），server 一律经 WS RPC 代理，自己从不直接读 `~/.claude` 或 `~/.codex`。plugin 支持 **claude 和 codex 双 harness**（Phase 2 落地，codex 派发时 `EnsureCodexPlugins` 按需装进口袋 + per-spawn managed `[plugins]` 门控 + normalize；probe `plugin_support` 软门控旧版 codex）。

- `internal/capabilities/`（daemon 侧 `Service`）：
  - `Discover(workspacePath)` 返回 Global（`<pocket>/…`）与 Project（`<workspace>/.claude/…` + `.mcp.json`）两个 scope 的 plugins/skills/MCPs；当 `WithConfigDir(pocket)` 设置后，global scope 指向 daemon 专属 claude 口袋 home 而非宿主机 `~/.claude`；
  - `ListMarketplacePlugins` / `InstallMarketplacePlugin` / `UpdatePluginsFromMarketplace`：封装 `claude plugin …` CLI（输出走临时文件规避 macOS 64KiB 截断，带缓存）；所有 shell-out 以 `CLAUDE_CONFIG_DIR=<pocket>` 运行，安装落入 pocket cache；
  - **`ResolvePluginDirs(capabilities, marketplaceURLs)`**（claude track，task 模式与 chat 模式统一路径）：把 plugin ID 解析成 claude pocket-home cache 下的本地目录，经 `Run.PluginDirs` → `--plugin-dir` 会话级注入；**不写任何 settings 文件，不生成 `installed_plugins.json` 条目**；两种模式共享同一实现（已由 Task 9 完成迁移）；
  - **`EnsureCodexPlugins(declared, marketplaceURLs)`**（codex track）：把每个 declared key 确认已装进 codex 口袋（`<homes/codex>`）；对缺失 key 在 `CodexHomeLock` 内依次执行 `codex plugin marketplace add` + `codex plugin add` + `NormalizeCodexPluginTables`（归一化，防 TOML 重复表）；返回最终已装集合供 dispatcher 计算门控表；
  - `InstalledCodexPlugins()`：扫描 codex 口袋 `config.toml` 的 `[plugins.*]` 表头 + `plugins/cache/<mkt>/<name>/` 目录，返回排序后的已装 key 集合；
  - `UninstallProjectPlugins`（legacy cleanup）：保留仅为 wire 兼容；口袋模型下通常无事可做。
  - `WithConfigDir(dir)` / `WithCodexConfigDir(dir)`：分别把 Service 重定向到 claude / codex daemon-owned pocket home；所有 shell-out 注入对应的 `CLAUDE_CONFIG_DIR` / `CODEX_HOME`，读写完全隔离于宿主机个人 home。详见 `docs/design-docs/2026-07-10-codex-plugin-capabilities-design.md`。
- **codex 派发路径（`daemonrt/tasks.go`）**：`EnsureCodexPlugins` 装好后，daemon 读 `InstalledCodexPlugins` 全集，构建门控表（agent capabilities → true，其余 → false），写入 codex 口袋 config.toml 的 managed `[plugins]` 区段（`pkg/agentkind/codexhome.go` 的 `writeManagedCodexBlock`），在 `codexHomeCoordinator` 的写→spawn 窗口序列化锁内 spawn codex 进程——codex 仅在进程启动时读一次 config.toml，因此 per-spawn 写表等价于进程级注入。spawn 后解锁；run 结束时 `endRun` 清理 managed block（最后一个并发 run 出时触发）。
- **probe 软门控**：`ProbeCapabilities` 探测 `codex plugin --help` 是否退出 0（plugin 子命令存在性）；结果以 `plugin_support` 布尔字段随 `register` 帧上报 server；server 可据此向 UI 传递软门控信号（无 plugin 子命令的旧版 codex 仍可派发，只是 capabilities 不生效）。
- HTTP → RPC 往返（server 代理）：`GET /api/runtimes/{id}/capabilities` → `req:discover_capabilities`；`GET …/marketplace/plugins` → `req:marketplace_list`（合并 user 的 `marketplace_sources`）；install/remove/update 同理。
- **`GCPlugins(ctx, keep []string)`**（Phase 3 落地，`internal/capabilities/gc.go`）：对照 keep 集合，卸载口袋内无人引用的 plugin。触发点有两处：server 发送 `req:gc_plugins` RPC（HTTP PATCH 编辑/删除 agent 后，server 计算 agentCapabilitiesUnion 再通过 `gcPluginsAllRuntimes` 触发），以及 `capabilities-changed` / `delete` 事件经 `gcPluginsAllRuntimes` 扇出——两条路径最终都 fan-out 到**全部**在线 runtime（不限 user）；daemon 端 handler 在 `internal/daemonrt/client.go` 的 `handleServerFrame` 中处理 `TypeReqGCPlugins`，调用 `GCPlugins`。keep 集合 = **跨 user 全体 agent** 的 capabilities 并集（口袋是 runtime 级共享资源，若以 per-user 并集计算 keep，会误删其他 user 的 agent 仍引用的 plugin）。两 harness 分别处理（best-effort，一 key 失败不影响其余）：claude pocket 读 `installed_plugins.json` 取 user-scope 条目，执行 `claude plugin uninstall <key> --scope user -y`；codex pocket 先检查 `CodexHomeActive`（有活跃 run 则整批跳过、设 `CodexSkipped=true`），再在 `CodexHomeLock` 内二次检查，对每个多余 key 执行 `codex plugin remove <key>`，完成后调 `NormalizeCodexPluginTables`。GC 结果记录到 slog，不阻塞调用方（fire-and-forget）。

---

## 7. Watcher 自动导入

`internal/watcher/runner.go`：

- `Run` 后台循环，`TickInterval` 默认 15s。`tick` 选出到期 watcher：
  ```sql
  SELECT … FROM watchers
  WHERE enabled=1 AND (last_run_at IS NULL
        OR strftime('%s','now')-strftime('%s',last_run_at) >= interval_sec);
  ```
- `runOne`：按 `source` 取 adapter，`Fetch(FetchRequest{UserID,Query,Cursor,Creds})`，逐 `Item` `insertItem`，成功 `recordOK`（推进 cursor + last_run_at），失败 `recordError`。
- `insertItem`：`INSERT (OR) IGNORE INTO tasks (… ,'todo', external_source, external_key)`，靠唯一索引 `idx_tasks_external (user_id, external_source, external_key)` 让重复发射变 no-op。若 `auto_start && agent_id` 有效：`Notifier.Notify(agentID)` 直接排进 dispatcher。
- `cursor` 对 runner 不透明，由 adapter 定义格式，仅在非空时推进：
  - **Jira**（`jira.go`）：用户写原始 JQL，包成括号再 `AND updated >= "<cursor>"`；cursor = 最大 issue 的 `updated`（UTC，分钟粒度）。
  - **GitHub Enterprise**（`github.go`）：query 是 `{base_url, org, event}`，event = `review_requested`(默认) 或 `authored`；搜索串 `updated:>={cursor}`，cursor = PR 的 `updated_at`(ISO8601)。
- HTTP（`handlers_watchers.go`）：CRUD + `POST /api/watchers/{id}/run`（置 `last_run_at=NULL`，下个 tick ≤15s 立即触发）。集成凭据现为**团队全局**（`app_settings`，`secretbox` 加密）。

---

## 8. 协议帧速查（`pkg/protocol/messages.go`）

信封：`Frame{ Type, RequestID?, Payload(json.RawMessage) }`。

**Daemon → Server（主动）**
| Type | 时机 | 关键字段 |
|---|---|---|
| `register` | 连上后第一帧 | RuntimeID, Hostname, OS, Arch, Capabilities[], DaemonVersion |
| `heartbeat` | 每 15s | RuntimeID, Sent |
| `agents_changed` | capability 变化 | RuntimeID, Capabilities[] |
| `task_event` | 执行产物（task 或会话 turn） | TaskID / ConversationID+MessageID+TurnID, Kind, Content, Status, Meta |

**Server → Daemon（主动）**
| Type | 用途 | 关键字段 |
|---|---|---|
| `ping` | 探活 | Sent |
| `run_task` | 派发一次 task 执行 | TaskID, AgentID, Capabilities(+MarketplaceURLs), AgentDescription, Prompt, ResumeSessionID, Sandbox, Model, Harness, Attachments |
| `chat_message` | review 中续聊 | 同上 + Content |
| `run_conversation_turn` | chat 模式一个 turn | ConversationID, MessageID, TurnID, AgentID, WorkspacePath, Prompt, TurnToken, PluginDirs 来源字段, HandoffFiles, Attachments, Model, Harness |
| `cancel_task` / `cancel_conversation_turn` | 中止在飞 | TaskID / ConversationID |
| `cleanup_task_workspace` | 拆 per-task workspace | TaskID, TaskWorkspacePath |
| `forget_credentials` | 解绑 daemon | — |

**RPC（RequestID 配对）**
`req|resp:list_dir`、`validate_dir`、`remove_dir`、`discover_capabilities`、`marketplace_list|install|remove|update`、`uninstall_project_plugins`、`resolve_workspace_file`、`read_session_jsonl`、`agent_plan`（planner 只读模式）、`team_call`（daemon→server：team MCP 工具仲裁）。

**Server → Dashboard**：`runtime_state`、以及 task / conversation 事件的扇出。

---

## 9. 服务端数据库（`internal/db/migrations/`）

每次启动跑嵌入式迁移（SQLite / MySQL 双方言目录，`schema_migrations` 记账）。核心表：

- `users` — email+password（bcrypt `password_hash`）自注册身份。
- `runtimes` — id, user_id, name, hostname/os/arch, **status('online'|'offline')**, last_seen_at, daemon_version。
- `daemon_tokens` — id, **token_hash(UNIQUE)**, user_id, runtime_id, revoked_at。
- `pairing_codes` — code(PK), **status('pending'|'approved'|'consumed')**, callback_url, expires_at。
- `agents` — user_id, name, description, **capabilities(JSON)**, **preferred_runtime_id**, **visibility**, is_default, max_concurrent, **sandbox**, **model**, **harness**。
- `tasks` — title, status, priority, **external_source/external_key（唯一索引去重）**, workspace_path, **agent_session_id**, conclusion, task_type, auto_start, started_at/finished_at, **archived_at**, usage 统计。
- `messages` — task_id, role(user/agent/system), kind, content, meta（archive 时按 task 清空）。
- `conversations` / `conversation_messages` / `conversation_agent_sessions` / `conversation_attachments` — chat 模式：会话（workspace_path、raw_session_id、archive 状态）、消息（author/target agent、kind、meta）、per-agent session、附件暂存队列。
- `watchers` — source, query, interval_sec, agent_id, title_tmpl/prompt_tmpl, **auto_start**, enabled, **cursor**, last_run_at/last_error。
- `app_settings` — 团队全局设置与集成凭据（`secretbox` 加密）。

---

## 10. 端到端时序总览（一图速记）

```
配对(一次)：daemon /start → SPA /approve(建 runtime) → daemon /claim(得 token) → 落 credentials.json
上线(每次)：daemon dial /ws/daemon(Bearer) → 发 register(含 harness capability) → runtime online + 广播
建 agent ：POST /api/agents → INSERT agents(manifest：capabilities/model/harness/sandbox)
跑 task  ：POST /tasks(todo) → Notify → dispatcher.claimNextTodo(原子+容量闸)
          → pickOnlineRuntime(按 harness) → SendToRuntime(run_task, 无路径)
          → daemon ComputePath+Prepare(~/.batonboard/tasks/<id>) → WriteRole → 附件落盘
          → ResolvePluginDirs(pocket cache) → claude -p --plugin-dir … / codex app-server
          → task_event 回流 → ingest 落 messages → Done(review)+ 捕获 session_id
续聊     ：POST /chat → status=running → chat_message(--resume sid) → 同执行路径
收尾     ：POST /complete(done) → POST /archive(拉 jsonl + 删 messages + 卸 plugin（legacy no-op）+ 清 workspace)
Chat 会话：@mention → orchestrate 拼 baton(+.handoff 落盘) → run_conversation_turn(共享 workspace,
          --plugin-dir + --append-system-prompt + team MCP per-turn token) → 事件按会话扇出
自动导入 ：watcher tick(≤15s) → adapter.Fetch(cursor) → INSERT OR IGNORE tasks → (auto_start?Notify)
```

---

### 附：关键文件索引

| 主题 | 文件 |
|---|---|
| Daemon CLI / 配对客户端 | `cmd/daemon/main.go`, `internal/daemoncli/login.go` |
| 配对服务端 | `internal/pairing/pairing.go` |
| Daemon WS 客户端 / 目录浏览 / 探测 | `internal/daemonrt/{client,tasks,dirbrowse,probe}.go` |
| Server WS hub | `internal/daemonws/{hub,daemon_conn,rpc}.go` |
| 派发器（每 agent 一 goroutine） | `internal/server/dispatcher.go` |
| Chat 编排 / handoff / team 工具 | `internal/server/conversation_{orchestrate,handoff,team,inflight}.go` |
| HTTP handlers | `internal/server/handlers_{tasks,agents,conversations,attachments,watchers,ccswitch}.go` |
| Agent 执行（claude / codex） | `pkg/agentkind/{claude,codex,codexhome}.go` |
| Per-task workspace | `internal/taskspace/taskspace.go` |
| Capability / marketplace / plugin 对账 | `internal/capabilities/capabilities.go` |
| Watcher | `internal/watcher/{runner,adapter,jira,github}.go`, `internal/ticketprovider/` |
| 协议帧 | `pkg/protocol/messages.go` |
| 迁移 / schema | `internal/db/migrations/{sqlite,mysql}/` |
