# tako

> **中文版本：[README.zh-CN.md](README.zh-CN.md)**

tako is an **AI Agent feature exploration project**. It studies the path from an agent that "can hold a conversation" to one that "can independently finish a long piece of work" — and how each class of problem along that path should be solved: how to use tools safely, how to compress when context runs out, how to split one long job across multiple agents, how to keep running after a process crash, and how to remember what was said.

Every class of problem is built as an implementation that actually runs, not left as a design: each feature has landed code and design documents that spell out the trade-offs (`doc/`), and the critical paths additionally have acceptance scripts that can be re-run against a real engine (`scripts/acceptance/`). This document first covers which features have been explored, then which technical decisions stand behind them.

For example, you say: "Research two options, modify this project, run the build, and finally give me a report; I may ask other questions while the build is running." The main agent can modify files directly, advance two research Tasks according to their dependencies, leave the long build in the background; actively wait when results are needed, then verify and publish the report when they arrive. The page shows tool calls, task progress, and changed files — not just a single "processing…" message.

If the goal itself is a fixed orchestration — "A and B research in parallel, and when both finish, hand off to C to summarize" — use `/flow`: the model writes the orchestration as a Starlark program, the engine starts a separate subagent process to execute it, and the panel shows it in real time; when one step fails, it first wraps up and then waits for a person to return to the session, and the main agent decides whether to fix it or start over — it never silently auto-retries.

Tech stack: **Go 1.27 + [Eino](https://github.com/cloudwego/eino) + Gin + PostgreSQL/pgvector + Redis**, frontend **Vue 3 + Vite**; the LLM gateway is Bifrost, and the `pipeline` memory mode additionally uses Redpanda to dispatch jobs. The single service entry point is `yk-tako-eino/cmd/yktako`.

## Features

### First, keep these objects straight

These words recur throughout. Note that "task" has two meanings — don't mix them up: a **kanban task** is a step list inside one run, while a **Task** (capitalized) is a long-running job that can run independently in the background.

| Object | Does the caller wait? | Where its identity and records live | Main purpose |
|---|---|---|---|
| `session` | Not an execution unit | PostgreSQL `sessions`; plus a session directory | The owning conversation or execution for one Task |
| `run` | HTTP create returns immediately; the page observes afterwards | `runs`, runlog, journal, Redis ephemeral frames | One execution triggered by one user message: the model loops "call tool → see result → decide again" until it produces an answer |
| Direct tool | Waits for this tool's result | Calls and results go into run frames and history | Actions completable in the current context |
| Synchronous subagent | The parent agent waits for a result from an independent context | Independent model context; session `.tako/subagents/` wire | Isolate intermediate steps, and get the result immediately to continue |
| Kanban task | Not an independent execution unit | PostgreSQL `run_tasks` | Show the current run's steps and results; not part of DAG scheduling |
| Persistent Task | You can leave, or `wait_task` | PG Task/dependencies/notifications + independent session/run | Background progress, dependencies, independent recovery, and whole-group delivery |
| Flow | Leave after submitting; watch progress in the panel and notification center | PG `flow_*` tables; the Driver and each subagent are independent OS processes | Deterministically orchestrate multiple subagents with a Starlark program |
| Background bash | Leave after the wait window, or `bash_output` | PG `background_jobs` + runtime output + owner process | Long builds, long tests, and continuous output |

### Model–tool loop and sandbox

Within a run, the main agent can run bash, read and write project files, search the web, fetch pages, browse same-session history, and call MCP tools (stdio local servers). Output is streamed back to the page as frames.

- **Sandbox**: the model can run commands and change files; out-of-bounds actions are rejected directly by an OS-level sandbox — seatbelt on macOS, bwrap on Linux; MCP processes get the same fence. Reading files outside the project or writing into someone else's directory fails at the system-call layer — not by relying on the model's discipline, nor on after-the-fact auditing. The Linux implementation has landed; its live script still needs a real run on a Linux machine.
- **PII redaction**: a single pass before three sinks — tool return values, model input, and memory ingestion. Secret-like values are rejected whole; ID-like values are masked.
- **Concurrent writes to the same file**: before writing, file fingerprints are compared inside a lock; if the file was never read, or was modified by someone else after it was read, the write is refused so the model re-reads it. Actual disk writes go through atomic replace ("temp file in the same directory + rename"). When two parallel tasks edit the same file, the later write cannot blanket-overwrite the earlier one with a stale version.
- **Visibility**: every tool call on the page is drawn as a card — a one-line summary, expandable for arguments and receipt; the model's thinking appears in its own collapsible block.

### Long commands: when the foreground wait runs out, move to the background

Builds and tests routinely take minutes. When bash's foreground wait window (default 30 seconds, configurable) times out, the process is not killed — it becomes a background job; the model gets a `bj_…` handle, with which it can later read output, wait with limits, and stop the whole process group. Background jobs have an owner lease with loss-of-contact reconciliation: after an engine restart, commands are not replayed; status `interrupted` only means "the connection broke", not "still running".

### Context management: making long conversations survivable

- **Compaction**: after a run ends, the history is folded into a summary and the next run starts from it (compact); within a run, long stretches also fold in place (mid-run fold); if it is still too long after folding, a further overflow-rescue layer keeps collecting. Compaction only changes "what the model sees" — the history on the page does not change by a single character.
- **Big things don't enter context**: images are written to disk and only their path is kept in the conversation, restored to an image when the model needs to see it; `read_file` reads in pages, so long files are readable in the middle; long bash output keeps only the tail, with the full text written to disk and its path returned.
- **Skill bodies step aside once used**: see the "Skills" section below.

### Subagents: delegate work that would blow up the context

Reading large documents, sweeping through piles of files — doing that inside the main agent's context would blow it up. The main agent can delegate the work to a **subagent**: the subagent has its own independent model context, and when it finishes, only the final answer comes back to the parent agent; intermediate tool calls are not returned, folded into a single record. The parent agent waits in place for the result — this is context isolation, not a background task.

Two factory specs ship with different permission boundaries: `coder` can change code, but its tool whitelist blocks history search and web search; `researcher` can search, but cannot run bash. Each subagent instance keeps a full append-only record, so you can keep asking it questions after it finishes.

### Persistent Tasks and multi-agent orchestration: split long work into dependent pieces

Work like "research A, research B, and write a report when both are done" will hit the context ceiling and close the page if pushed through a single run start to finish. The main agent dispatches one piece with `delegate_task`, or builds a whole dependency-linked Task group at once with `create_orchestration`:

- **Dependency-driven progress**: each Task has its own session and run; downstream starts only after all upstream work finishes, one failure blocks downstream, and the group delivers exactly once to the originating session. The execution history can be reviewed from persistent records.
- **Human-in-the-loop**: a Task can ask the person questions mid-execution; the Q&A is persisted.
- **Bounded revision**: the plan can be revised within limits — not written once in stone.
- **Workspace isolation**: parallel Tasks each get their own work site (a Git worktree or a directory copy); results are first frozen into an immutable version, and only after verification published back to the project's `content/`. Currently within a group, `shared` runs serially and `isolated` runs up to two in parallel.
- **Replanning**: when the goal can no longer proceed — if the final node hasn't started, revise within the same group; only if the original group has delivered and the goal is judged still feasible, create a successor group that reuses the previous group's results and receives a handoff note.

External side effects are not promised to happen exactly once.

### Flow workflows: write the orchestration as a program

When the orchestration itself is deterministic — "A and B research in parallel, and when both finish, hand off to C to summarize" — use `/flow`: the model writes the orchestration as a Starlark program, the engine starts a separate Driver process to execute it, and each subagent is an independent OS process; subagents and the Driver exchange results and progress through a shared data area in PostgreSQL (called the "blackboard" in the project docs). Progress is visible in the panel in real time; waits and terminal states go to the notification center.

- **Three-tier network policy**: confirm before network access / autonomous mode / full access, chosen by the user at launch; outbound calls needing approval hang and wait for a click.
- **Output constraints**: a script can declare a JSON output structure for a call; the request carries `response_format`, and when the model wraps JSON in a Markdown fence, the fence is stripped before validation.
- **Failure handling**: when any step fails, it first waits for in-flight sibling steps to end, clears the process group, then enters `waiting_user` to wait for a person; after that, the main agent decides how to take over (see technical decision 10).
- **Results**: published as readable Markdown in the project's `content/`.

On macOS, contract and live acceptance both pass; on Linux only cross-compilation is done — resource limits (cgroup) on real hardware have not been exercised. No same-script replay, and no recovery inside the engine.

### Memory: remember conclusions, and find the original words

Two separately managed pieces:

- **Long-term memory** (conclusions and preferences, e.g. "this project uses pnpm"): the model extracts worth-keeping items from the conversation into records, split into two layers — the **resident layer** goes fully into the system prompt every run, the **recall layer** is retrieved only when needed. Retrieval candidates are the union of a lexical and a vector channel, merged by rank. At startup you pick one of two run modes: `pipeline` (PG two-layer + async extraction jobs + BM25 recall; `search_memory` can query points in time and history chains) and `markdown` (synchronously writes the user's `USER.md` and the project's `MEMORY.md`, no message queue needed).
- **Dialogue verbatim retrieval** ("what exactly was said at the time"): every turn of dialogue is stored as retrieval chunks, retrieved with hybrid lexical + vector search — PG lexical by default, switchable to ES lexical + Milvus vector, merged with RRF. It is not injected into the model every turn; instead the model calls `search_dialogue` when it judges it needs it; hits must carry their source and a "for reference only" note, and if the vector channel returns zero hits, nothing is injected.

The memory kernel, model configuration, and call logs live in the git submodule `third_party/yk-tako-mem`.

### Human participation: the model asks a person

Three entry points: `ask_user` follow-ups (with optional quick options); Plan review (once the model enters plan mode, file writes and execution are hard-blocked, the plan goes to a person for approval, and only a pass unblocks them); skill-installation confirmation. The Q&A scene is persisted, so after the process is `kill -9`ed and restarted, it can reconnect and keep waiting.

### Skills (Agent Skills): manuals written in Markdown

A skill is a `SKILL.md` package with frontmatter; you can upload a local package, give a GitHub source URL, or paste an `npx skills add …` command (parsed, not executed). At run assembly, available skills' names and descriptions are composed into a catalog for the main agent; the main agent reads the body with `use_skill`, executes it itself, and breaks the body's steps into kanban tasks. Once the tasks are created, the whole body is swapped for a single placeholder line — on compaction the body can fold, the tasks don't. Ordinary subagents can't see skills; skills can declare dependencies (e.g. ffmpeg), and a missing one is called out in the receipt asking for an upload.

### Task kanban and crash recovery

- **Task kanban**: the model uses four tools — create, edit, list, query — to record a job's steps into the database table `run_tasks`, and the page shows the board. After a `kill -9` and resume, not a single row created before the crash is lost.
- **Crash recovery**: every run holds a lease and an execution generation; each step's intent and result are written to the journal. If the process dies, the page offers "continue this round"; on resume the old executor can no longer write in — tool calls that already got results are replayed directly, and calls with only an intent and no result are marked interrupted and handed to the model to judge.

## System Architecture

```mermaid
flowchart LR
    U[User] --> WEB[Vue Workbench]
    WEB --> API[Gin access & identity]
    API --> WORKER[run worker]
    WORKER --> LOOP[Eino model-tool loop]
    LOOP --> MODEL[Model provider]
    LOOP --> TOOLS[Tools & sync subagents]
    LOOP -->|create persistent work| SCHED[Task scheduling & notification]
    SCHED --> TRUN[Independent Task session/run]
    TRUN --> LOOP
    SCHED --> PROVIDER[Work site & result publishing]
    PROVIDER --> FS[(Shared persistent volume<br/>content / runtime / sessions / users)]
    LOOP -->|/flow submit script| FLOWENG[Flow engine<br/>scheduling Claims & supervisor]
    FLOWENG --> DRV[Driver process<br/>script host + subagent processes]
    DRV --> PG
    DRV --> FS
    FLOWENG --> PG
    WORKER --> PG[(PostgreSQL<br/>authoritative business records)]
    WORKER --> REDIS[(Redis<br/>process frames / epoch / Streams)]
    SCHED --> PG
    SCHED --> FS
    LOOP --> MEMORY[Memory dual-mode]
    MEMORY --> PG
    MEMORY --> RP[Redpanda<br/>memory pipeline dispatch / dialogue index delivery]
    MEMORY --> FS
    WORKER --> OTEL[OTel<br/>APMPlus]
    REDIS -->|process frames & change notifications| WEB
    PG -->|re-pull authoritative state| WEB
    FS -->|final files & output| WEB
```

No authoritative run state lives in a process. PostgreSQL owns business facts and transaction coordination, Redis owns ephemeral process frames, execution generations, and change notifications, the shared persistent volume owns real files, and Redpanda only handles `pipeline` memory dispatch and dialogue index delivery. A normal run after a crash is explicitly resumed by the user; Tasks, Flows, background commands, and memory jobs each have their own recovery rules — they cannot be lumped together as "another replica auto-replays".

## Technical Decisions

These are not "how a particular feature works" but the rules every feature must obey. Each item states three things: what was decided, what goes wrong without it, and what it costs.

### State and recovery: does it still hold with two replicas?

**1. Authoritative state never lives in a process.** Which run is executing, which Task depends on what, what a person answered — these facts are all in PostgreSQL; real files are on the shared persistent volume; Redis holds only ephemeral state that can be rebuilt if lost — in-flight frames, execution generations, change notifications. Without this: mutexes added inside a process, waiters hung on a `chan`, in-memory event caches — all break the moment a second replica is deployed; a lock taken by replica A cannot stop replica B. The cost is that every state change must be written to the database.

**2. "Can it run?" is decided by the database, not by counting in the application layer first.** Only one run per session at a time is guaranteed by a partial unique index on the `runs` table: if two replicas both try to start a run for the same session, the second insert simply fails. Concurrency caps work the same way — counting and admission happen in one transaction, holding an advisory lock shared by all replicas during it. Without this: both requests read "not full yet" and both proceed; measured cap of 2 admitted 4. The cost is possibly one more lock wait at admission. See [doc/43](doc/43-租户并发闸入DB.md), [doc/61](doc/61-并发控制设计.md).

**3. Page history, model input, and recovery records are three separate datasets, each with its own job.** `runlog_entries` stores what actually happened (that's what the page shows), `run_model_messages` stores what the model should see next, `run_journal` stores each step's intent and result. Compaction only touches the second; recovery only uses the third. Without this: either the user refreshes and finds their own words replaced by a summary, or recovery can only lean on a chat history that has already been compacted. The cost is three datasets and one write discipline. See [19v6-03](doc/19-v6/19v6-03-存储形态与生命周期.md).

**4. Waiting-for-a-person scenes are persisted, not blocked in-process.** When the model wants to ask a person (`ask_user`) or wait for plan approval (`submit_plan`), it first inserts a row into `run_questions`, then emits a frame to notify the page, and the worker polls that table. Without this: crash the process and the pending question vanishes; the person answers and nobody receives it; with two replicas, who is waiting and where the person answers don't line up. The cost is one more write and poll per Q&A. See [doc/47](doc/47-Plan审核与追问澄清.md).

**5. After a crash, never blindly redo external side effects; resume is explicitly triggered by a person.** On resume the execution generation increments, and the old executor can no longer write; tool calls that already got results are replayed directly, and calls with only an intent are marked interrupted for the model to decide against the current state of the files whether to redo them. A crashed normal run is offered on the page and a person clicks "continue this round"; the server does no automatic patrol and takeover. Without this: auto-replaying a "write file" or "call an external API" once is a duplicate write or a duplicate call; auto-takeover keeps burning quota while nobody knows. The cost is that the side effects of that one call need a human or model judgment. See [doc/30](doc/30-崩溃续跑.md).

**6. Intermediate results are separated from final content.** The project directory is split into `content/` (user content and final published results) and `runtime/` (work sites, immutable results, outputs, media, project memory). Intermediate products of async jobs go only into `runtime/`; final results are verified and, inside a project-level transaction lock, published into `content/`. Without this: the user opens a file and sees a half-finished piece each of two parallel tasks wrote half of, and takes it for a deliverable. The cost is one extra freeze-and-publish step per delivery. See [doc/74](doc/74-并行任务工作区隔离.md), [doc/76](doc/76-项目内容目录与运行资源容器.md).

### How the agent uses its capabilities

**7. Out-of-bounds actions are hard-blocked by the sandbox at the system-call layer; no "framework intercepts for the model, popup asks the person" approval loop.** Out-of-bounds actions of bash, files, and MCP processes simply fail, so there are no scenes that need to hang and ask a person. Human-in-the-loop goes a different route: the model calls `ask_user` when it judges it should ask, or enters plan mode to hand the plan to a person for approval. Without this (asking a person via popup instead of sandbox rejection): approval popups become noise, and whether to block has to be guessed from command rules — miss one rule and there's an over-privileged read or write. See [doc/41](doc/41-任务看板与人工审批.md).

**8. Tool definitions are loaded on demand.** The model can only call tools declared in the current request, and every declaration costs context and dilutes attention. So tools come in two tiers: commonly used tools are declared on every model call; MCP tools are not declared by default — only after the model finds and activates them with `tool_search` (BM25 retrieval) do they enter the declaration for this run; activation lives only for one run, and a new run or crash-resume starts from zero. Without this: with enough tools, the definitions alone eat a large chunk of the window. The cost is possibly one extra retrieval call. See [19v6-05](doc/19-v6/19v6-05-tool-loop.md), [19v6-06](doc/19-v6/19v6-06-deferred-tools与缓存机制.md).

**9. Skills have no dedicated "skill agent"; the main agent reads the body and executes it itself.** A skill is a manual, not a special class of task; knowledge belongs in the context that can use it. The body's steps are broken into kanban tasks by the main agent, and once the tasks are created the whole body is swapped for a single placeholder line. Without this: reading and using are split by one delegation, adding an extra hop and a large return payload, plus two constraints — "can't ask a person, can't delegate again". See [doc/52](doc/52-技能.md).

**10. On Flow failure, wrap up first then wait for a person; no auto-retry.** When any step fails, it first waits for in-flight siblings to end, clears the process group, and Flow enters `waiting_user`; after that it does not retry or re-plan inside the engine — it waits for a person to return to the parent session, where the main agent decides: finish the remaining work in the session with a persistent Task, or open a new Flow to take over. Without this: the moment a Flow enters `waiting_user` it would auto-start a coordination round, burning model quota even when the user isn't there. See [doc/92](doc/92-动态工作流Flow-项目进程与用户触发恢复.md).

### Memory and verification

**11. Memory conclusions and dialogue verbatim are stored separately; the recall entry point is a tool, not per-turn auto-injection.** Conclusions are extracted into items; verbatim words are only a retrieval index — the index is derived data and can be rebuilt from `runlog_entries` if broken. Finding verbatim words is the model calling `search_dialogue`: previously every turn was auto-injected, and measurement showed irrelevant conversation being pushed into context (ask about an actor, and a different "Gin vs go-zero" discussion gets mixed in). See [doc/65](doc/65-记忆两层方案.md), [doc/84](doc/84-历史对话混合检索方案.md), [doc/108](doc/108-对话召回改工具.md).

**12. Expected bytes for contracts have a machine-readable source of truth, and acceptance re-runs with one command.** Expected bytes for requests, responses, and frame formats live in `scripts/acceptance/expected.json`; the assertion script compares them against a real engine case by case and exits non-zero on red; `go test` carries another layer of checks that never calls a model. Without this: expectations exist only as prose, and when a contract changes nobody notices the docs are now wrong. Public benchmarks (GAIA L1 slice comparison) are only a reference point, not a ranking — see [doc/56](doc/56-Agent测试与基准选型.md).

## Getting Started

### 1. Start the development environment

Prerequisites:

- Go 1.27; the script adds `$HOME/sdk/go1.27.0/bin` to PATH.
- Node.js >= 20.19.
- Working local Redis and PostgreSQL tools; if a port already has an instance it is reused, otherwise the script creates a local development instance.
- At least one usable model. You can configure a platform default model before startup, or register and then install a model key for the current tenant on the configuration page. When a tenant has no usable key, runs are rejected by design rather than quietly using someone else's key.

From the repository root:

```bash
./scripts/dev.sh
```

Default addresses:

- Frontend: <http://127.0.0.1:5173>
- Engine: `127.0.0.1:8901`
- Redis: `127.0.0.1:6390`
- PostgreSQL: `127.0.0.1:5433/tako`
- Bifrost (LLM gateway, doc/112): <http://127.0.0.1:8080> — started by dev.sh by default (`TAKO_DEV_BIFROST=0` to disable; `BIFROST_PORT` to change the port), setup token in `tmp/dev/bifrost-setup-token` (0600)

`dev.sh` generates development values for `TAKO_JWT_SECRET` and `TAKO_DATA_KEY` automatically. When starting the engine manually, you must supply both yourself, at least 32 bytes each.

### 2. Register and configure a tenant

On first use you can register via the API; registration creates a personal tenant, password at least 8 characters:

```bash
curl -s -X POST http://127.0.0.1:8901/api/auth/signup \
  -H 'Content-Type: application/json' \
  -d '{"email":"you@example.com","password":"changeme123"}'
```

Then open the frontend, install a model key for the current tenant on the configuration page, log in, and send your first message. The full business chain is: **register → configure the current tenant's model → log in → send a message**.

### 3. Choose a memory mode

The default `pipeline` mode uses PostgreSQL two-layer memory, Redpanda async extraction, and BM25 recall. Background extraction requires `TAKO_REDPANDA_BROKERS / USER / PASSWORD / MECH`; without a broker the engine still starts, but extraction jobs sit in the queue waiting — do not treat that as done.

If you want one fewer MQ dependency, set before startup:

```bash
export TAKO_MEMORY_MODE=markdown
```

This mode synchronously maintains the user's `USER.md` and the project's `runtime/memory/MEMORY.md`, and starts neither Redpanda nor BM25. Both modes share dialogue-chunk recall.

Dialogue verbatim retrieval defaults to PG (`pg_search`) with no extra components; to enable hybrid ES lexical + Milvus vector retrieval (doc/84), set `TAKO_DIALOGUE_RETRIEVAL=hybrid` and configure `TAKO_ES_* / TAKO_MILVUS_* / TAKO_DIALOGUE_EMBEDDING_*` — missing config is a clear startup refusal, not a silent downgrade.

**Local development does not use docker**: Redpanda uses a broker on the server, configured via `TAKO_REDPANDA_BROKERS` in `yk-tako-eino/.env` (the engine reads it via godotenv; connectivity verified reachable on 2026-11-28); `dev.sh` recognizes this config, so pipeline mode starts normally even without docker/podman on the machine.

### Common development commands

```bash
./scripts/dev.sh status
./scripts/dev.sh stop
./scripts/dev.sh restart

ENGINE_PORT=8905 WEB_PORT=5180 REDIS_ADDR=127.0.0.1:6392 PG_PORT=5434 ./scripts/dev.sh
```

### Tests and build

```bash
cd yk-tako-eino
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test ./internal/runengine
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go vet ./internal/runengine
PATH="$HOME/sdk/go1.27.0/bin:$PATH" go build ./cmd/yktako

cd web
npm run typecheck
npm run build
```

Unit tests never call a model and need no API key. For contract and live acceptance see [scripts/acceptance/README.md](scripts/acceptance/README.md); use an isolated engine, and never do a full reset against the development database.

## Troubleshooting SOP

When investigating any "behavior is wrong", the first step is always **confirming which engine process, which database, and which binary you are talking to**. It is common to have several engine instances running locally at once (dev on 8901, acceptance on 8943/8947…), and this repository's three most frequent false failures are exactly location errors: **changed code but didn't restart (running an old engine)**, **connected to the wrong database / reproduced a new problem against stale DB state**, **test data not cleaned up**. While debugging a Flow recovery-chain failure on 2026-11-28, the first two steps nearly steered the whole investigation into a "there's a bug in the code" dead end — the code was already fixed and the engine simply hadn't been restarted; a binary string comparison finally ruled it out.

### Step 0: locate the trio — who's running, which database, who owns the port

```bash
ps aux | grep yktako | grep -v grep     # all engine instances: PID, start time, binary path, the DB -pg points at
lsof -tiTCP:8901 -sTCP:LISTEN           # who actually owns the port you think you're using
```

- The command line's `-pg dbname=…` directly tells you which database each instance is connected to. Pin down "which database does the phenomenon occur in" first, before anything else — reproducing a dev-database phenomenon on the acceptance database (or vice versa) leads to a night of code reading in two different worlds.
- If a port is occupied, `lsof` it first: it may be an instance you left running yourself — switch ports, don't kill someone else's process.
- **Restarts use a new shell**: exports from the last start (e.g. `TAKO_MEMORY_MODE`) don't carry over — a broken environment alone can make the engine "fail to start". Compare the two startups' environments before suspecting the code.

### Step 1: is the engine stale (changes not in effect)?

```bash
ls -l <binary path copied from ps>                              # binary build time
ls -lt yk-tako-eino/internal/runengine/*.go | head -5           # most recent source changes
```

- Binary older than source = you're running old code: `./scripts/dev.sh restart` (which rebuilds). For `go run`, look at the parent process's start time — same criterion.
- Last resort (confirm whether a feature exists in the binary): `LC_ALL=C grep -a -c "<characteristic string>" <binary>`, e.g. use a new error message as a probe.
- Without this step: the whole investigation hunts a bug in code that no longer exists.

### Step 2: the error scene, three checks — DB, event chain, logs

Flow-type problems (`host_protocol` / `agent_failed` and similar error codes) are checked in order (`$PG` points at your local psql; if it's not in PATH use the copy in the PG bin directory):

```bash
$PG -h 127.0.0.1 -p 5433 -d <db> -c "SELECT id,status,error_code,left(error_message,120),created_at
  FROM flow_executions WHERE flow_id='<flowId>' ORDER BY created_at;"
$PG … -c "SELECT kind,text,payload,created_at FROM flow_events
  WHERE flow_id='<flowId>' ORDER BY event_seq;"                    # event chain: what was the last frame before it died
$PG … -c "SELECT count(*) FROM flow_agent_calls WHERE flow_id='<flowId>';"
```

- `error_message` is the single source of truth. Bare gorm text like `record not found` means the error wasn't wrapped and can only be inferred: zero call rows = the intake transaction rolled back (died in the intake phase); "last frame before death + missing next frame" in the event chain brackets which two frames it died between.
- Engine logs: instances started by `dev.sh` print to your terminal (close the terminal and the logs are gone; for important experiments use an isolated instance with logs written to `tmp/<instance>/*.log`); for run/session problems likewise check `runs` / `runlog_entries` / `run_questions`.
- Events and state are written in the same transaction (see [doc/92](doc/92-动态工作流Flow-项目进程与用户触发恢复.md)), so the event chain doesn't lie; your impression from the terminal does.

### Step 3: data state — cleaned or not, dirty or not, which model is being hit

- **Never call `DELETE /api/dev/reset`**: it TRUNCATEs the whole database, has no auth, and can't delete a single test account — it wipes the development database's conversation history, accounts, and tenant configuration together (this happened on 2026-10-21). To clear your own test data use table-level `DELETE`s (along with child tables, e.g. `flow_agent_calls` → `flow_executions` → `flow_runs`).
- Suspect "the phenomenon is caused by old data": fire the same request at a **fresh one-shot database on an isolated instance** to compare (how to start one: `scripts/acceptance/README.md`). A fresh database has no history or residue — one comparison rules out the whole "dirty database" class.
- Confirm whether the instance is wired to the fake model (`TAKO_MODEL=flowfake/fake-model`) or real tenant keys. "Thought I was hitting the fake, actually hit the real model" both burns quota and pollutes the comparison.

### Step 4: change one thing, reproduce once, then localize

- When static investigation reaches "same code, different outcome" (identical code, one green and one env one red), stop guessing at data — wrap the bare error on the suspicious path (`fmt.Errorf("accept: recovery root %w", err)`), or start a one-shot instance with gorm debug and replay. Next failure, the error names the exact table and read.
- Change only one variable at a time (binary version / database / model route); otherwise even a successful reproduction won't tell you which variable did it.

## Project Structure

```text
yk-tako-eino/                  Go engine + Vue frontend
  cmd/yktako/                  The single service entry point and engineering flags
  internal/app/                Composition root: assembles the packages below into a runnable engine
  internal/httpapi/            Response envelope {code, message, data}
  internal/runengine/          Run engine: run lifecycle, model-tool loop, compaction & folding, Q&A, crash recovery, storage
  internal/orchestration/      Persistent Tasks, dependency graph, background commands, revision, delivery, workspace isolation & replanning
  internal/agents/             Subagents: specs, delegation, records & resume
  internal/skills/             Skills: scanning, reading, installation, scoping
  internal/sandbox/            bash / MCP sandbox & PII redaction
  internal/filetools/          File tools: paged reads, concurrent-write protection, atomic replace
  internal/nettools/           Web search, fetching, PDF text & tool_search
  internal/media/              Media persistence & on-demand restore
  internal/mcp/                MCP client
  internal/flow/               Flow: API, scheduling, state, network HITL & v2 execution
  internal/flowhost/           Flow Driver: script host, subagent processes & process groups
  internal/flowdriver/         Driver-side platform code (identify the peer process on the local machine)
  internal/dialogue/           Dialogue verbatim chunks, ES/Milvus indexing & RRF recall
  internal/memoryhost/         Memory host port (kernel in the submodule)
  internal/modelhost/          Model configuration host port
  internal/tenant/             Tenants, identity, model providers, LLM gateway
  internal/project/            Project container migration & cleanup
  internal/config/             Model provider catalog, model client & system prompts
  internal/observability/      OTel assembly
  internal/testpg/             One-shot PostgreSQL databases for tests
  third_party/yk-tako-mem/     Memory kernel / model config / call logs (git submodule, standalone module)
  agents/                      Factory specs: coder / researcher
  web/src/                     Vue workbench
doc/
  19-v6/                       Sixth-generation run engine document set
  70-多Agent编排与Task/        Persistent Task & orchestration design set
  assets/                      System explainer pages & overview posters
  html/                        Web versions of the docs (generated from md by build-doc-html.py)
  robots.txt                   Crawler rules (sitemap points at the build-time sitemap.xml)
  problems/                    Design decision archive
  log/                         Handoffs, build records & articles — not a build source of truth
  archive/                     Old lines & old engines superseded by a whole generation
scripts/
  dev.sh                       One-command dev environment
  sync-remotes.sh              Push GitHub first, then the AtomGit mirror
  acceptance/                  Machine-re-runnable contract & live acceptance
  bench/                       Public benchmark comparisons
  check-*.sh / *.go / *.mjs    Machine checks: package boundaries, line counts, doc layout, master-plan consistency, explainer-page links
  build-doc-html.py            doc/ tree → website (pandoc + link rewriting + per-page SEO meta)
  build-sitemap.py             Generate the sitemap (build-time artifact, not committed)
  notify-indexnow.py           Notify Bing and other indexers after publish (IndexNow)
  export-architecture-poster.sh  Export PNG from the overview HTML
.github/workflows/pages.yml    Publish doc/ as GitHub Pages
```

## Documentation and collaboration

- **Online documentation site**: <https://tako.docs.yktea.fun/> — five interactive explainer pages, plus web versions of every doc (one page per md, generated from md by `scripts/build-doc-html.py`; the md is authoritative). Local entry points are `doc/index.html` (site home) and `doc/html/index.html` (all-docs index); after cloning, open the same-named HTML under `doc/assets/` in a browser to view the explainers offline.
  - [System architecture overview](https://tako.docs.yktea.fun/assets/tako-architecture.html) (also an [overview poster](doc/assets/tako-architecture.png)), [Single-run lifecycle](https://tako.docs.yktea.fun/assets/tako-run-lifecycle.html), [Long tasks & multi-agent orchestration](https://tako.docs.yktea.fun/assets/tako-orchestration.html), [Data, state & storage](https://tako.docs.yktea.fun/assets/tako-data-model.html): who hands what to whom.
  - [Flow evaluation step driving](https://tako.docs.yktea.fun/assets/tako-flow-driver.html): a v1 historical page; the current source of truth for Flow execution and recovery is [doc/92](doc/92-动态工作流Flow-项目进程与用户触发恢复.md).
  - These pages are guided tours of the current docs, not a second build contract; on conflict, the code and the dedicated docs win.
- **Progress narrative** (one page for interviews / external audiences): [`brief/`](brief/) — what's done / how / gaps and next steps; locally `cd brief && python3 -m http.server 8765`. On conflict with `doc/16`, `doc/16` wins.
- [doc/README.md](doc/README.md): documentation index — current source of truth vs. historical records vs. archive.
- [doc/16-能力复刻总规划.md](doc/16-能力复刻总规划.md): capability master table, status snapshot, and next steps.
- [doc/19-v6/19-运行引擎架构-v6.md](doc/19-v6/19-运行引擎架构-v6.md): entry point for the sixth-generation run engine architecture; v6 is a generation number, not a service version.
- [doc/53-模块地图.md](doc/53-模块地图.md): module responsibilities and real code locations.
- [doc/56-Agent测试与基准选型.md](doc/56-Agent测试与基准选型.md): comparison methodology for public benchmarks.
- [doc/83-场景化Eval方案/README.md](doc/83-场景化Eval方案/README.md): scenario-based Eval (answering "was the work actually finished").
- [doc/problems/README.md](doc/problems/README.md): design problems, candidates, and trade-off archive.
- [AGENTS.md](AGENTS.md): build, acceptance, and documentation collaboration rules.
- [LICENSE](LICENSE): MIT license.
