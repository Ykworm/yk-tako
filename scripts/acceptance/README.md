# scripts/acceptance —— 可机器重跑的验收

这里的脚本是**资产**，不是台账：它们进版本库，跟着仓库走，换机器也能跑。
（`tmp/` 下的东西是本地执行台账，不入库——验收脚本放那里等于没有，见 AGENTS.md「文档状态与真源」。）

## 里面有什么

| 文件 | 干什么 | 要不要模型 |
|---|---|---|
| `expected.json` | 契约字节的**机器真源**：每条 = 用例号 + 请求 + 期望 HTTP 码／业务码／文案／data 字段序 | — |
| `assert_contract.py` | 读 `expected.json` 逐条打引擎比对，红打 ❌、失败非零退出 | 核心用例不要；model 层要 |
| `matrix.py` | 19v6-04 用例矩阵**实跑**：逐字节打印真实响应，供人肉对齐期望字节 | 要 |
| `spotcheck.sh` | doc/28 多租户 / doc/35 项目目录 / doc/32 media_offload 的**活体抽验**（shell + jq） | 要 |
| `taskboard_crash.sh` | doc/41 任务看板**活得过崩溃**的活体验收：`kill -9` 引擎 → 重启 → `resume` → 崩前建的看板行一条没丢、续跑在同一张表继续建行、run 收到 terminal 帧 | 要 |
| `tenant_gate.sh` | doc/43 租户并发闸的**活体验收**：上限 2 的租户并发打 4 次 `POST /api/runs` → 恰好 2 个 `202` + 2 个 `429`（响应体逐字 `{"code":113001,…}`），库里 run 行数与会话行数都 = 上限 | 要 |
| `question_crash.sh` | doc/47 问/方案**挂起中活得过崩溃**的活体验收：`ask_user` 挂起 → `kill -9` → 重启 → `resume` → 帧重发（指回同一行）→ `answer` → run complete、runlog 里答案逐字注回；另钉一答终答 409 `115101` | 要 |
| `sse_reconnect.sh` | **SSE 重连自愈**的活体验收（doc/46 §7.5）：对着一个 access token 只有 20 秒的隔离引擎，让页面静静不动直到 token 过期，再重启引擎制造断线 → 断线后 401 次数有界、事件流恢复。**自带引擎与 vite，不用手工准备**；未修复时判红退出 | — |
| `run_stream_live.sh` | doc/31 §11.3(a) run 流端点的 **curl 级**活体：自起自停一台 `-batch-window 3` 的隔离引擎，三场——金路径（`id:` 严格 +1 无重复、首块 `start`、末块 `terminal`、terminal 后零字节、服务端正常 EOF、帧总数与 frames 拉路翻页拉全的总数对账）、`Last-Event-ID: 2` 续传首块 `id: 3`、不存在的 runId 恰好 13 字节 `event: gone\n\n`。所有流读取带 **4 MiB 硬上限**，超限立即关闭并判红（回归实现会全速重复写，只设时间上限等于放任落文件） | 要 |
| `run_stream_ui_live.sh` + `run_stream_ui_check.mjs` | doc/31 §11.3(b) web 前端切流的**浏览器级**活体：自起隔离引擎 + Vite，Playwright 驱动五场——金路径（出现 `GET /api/runs/<id>/stream` 且响应头 `content-type: text/event-stream`、全程零 `/frames` 请求、收口前气泡文本至少被观察到两次不同长度、收口后页面文本 = log 里 root 的 assistant 行）、刷新重建、断网恢复（offline 提示 → 5 秒内重新接管、文本继续增长）、`kill -9`（租约过期后气泡变「继续这一轮」、重启后点它收口）、单标签页 5 会话并发（稳态在飞 run 流 ≤ 1、其它请求不饿死）。随机账号的密码只落 0600 临时文件，不进命令行、日志与交付证据 | 要 |
| `durable_chat_live.sh` | doc/106 durable 形态最小一场（不拨 Postgres / Redis，本机 SQLite）：聊天 → `kill -9` → 重启不自己跑完、原 user 行还在 → `resume` 收口；**首场 complete run 仍在保留窗时挂一次 `GET /api/runs/<id>/stream` 存量重放**（首块 `start`、末块 `terminal`、id 严格 +1 无重复、terminal 后零字节、服务端 EOF）并与 frames 拉路全帧对账。默认端口 8971（拒绝 8901），用 `TAKO_BASE` / `TAKO_STATE` / `TAKO_WORKSPACE` 换 | 要 |
| `memory_pipeline_live.sh` | doc/65 `pipeline` 模式活体：真 Redpanda + 真模型，记住 → 改口 → 删除 → 每回合召回，inrun 受理（工具回执「已受理」）与 postrun 收拢（EndRun 登记） | 要 |
| `memory_redpanda_crash.sh` | doc/65 消费者崩溃活体：`kill -9` 正在抽取的引擎 → 重启补投——恰好一次（不重复写）、epoch/attempts 留痕、A→B→A 不被去重吞掉、召回命中 | 要 |
| `memory_markdown_live.sh` | doc/65 `markdown` 模式活体：**无 broker**，真实写 `USER.md` / 项目 `MEMORY.md`，改口删除下一场读到新快照，`memory_jobs` 全程为零 | 要 |
| `memory_migrate_live.sh` | doc/65 迁移与双向互切活体：旧结构升级、pipeline↔markdown、失败预检（活 run / pending / failed）、重放幂等。**自己起停引擎**，不打模型、不连 broker | 不要 |
| `memory_file_race.sh` | doc/65 + doc/71 多副本文件写入竞争：跨进程锁串行、写前版本拒绝、原子替换可见性、崩溃释放锁。**自己起停两台隔离引擎**共库共 workspace | 不要 |
| `memory_project_delete_live.sh` | doc/65 第 3.3 节项目删除级联：scope=workspace 的记忆两层都清、该项目 jobs 清掉；scope=user 的行、`USER.md`、运行档案不动 | 要 |
| `dialogue_hybrid_workspace_lifecycle_live.sh` | doc/104 批次 1：会话改项目（move）与删项目（delete）必须把 ES／Milvus 元数据收敛到与 PG 一致；脚本自起隔离 hybrid 引擎，不打模型、不调 `/api/dev/reset` | 不要 |
| `agent_task_single_live.sh` | doc/70 单件 Task 活体：真模型领件 → run → `submit_task_result` → 组收口 → 来源会话交付**恰好一次**；同创建请求重打不加行 | 要 |
| `agent_task_dag_live.sh` | doc/70 固定 DAG 活体：A/B 并行写文件交结果 → C 读上游合成 final → 依赖序断言（C 不早于父任务完成）+ 交付恰好一次 | 要 |
| `agent_task_busy_live.sh` | doc/70 §9.2 忙会话交付活体：来源会话 `ask_user` 挂起中收口 → 通知保持 pending 不铸交付 run → 答题空闲后消费、恰好一场交付 run | 要 |
| `agent_task_crash_live.sh` | doc/70 §10 崩溃活体：A 执行中 `kill -9` → 重启后 interrupted → 显式 resume 同代接续（epoch+1）→ 旧代交不上结果 → 交付一次 | 要 |
| `agent_task_two_replicas_live.sh` | doc/70 §6.2 多副本领取活体：两台隔离引擎共库同时抢同一批 ready Task——每件恰好一个执行会话、恰好一场执行 run、通知与交付各恰好一次 | 要 |
| `project_layout_live.sh` | doc/76 项目容器活体：content／runtime 分流（执行证据经发布才进 content）、媒体别名 `.media/…` 读回原字节、项目记忆落在 runtime、shared／isolated 两种模式、删除 cleanup done／pending | 要 |
| `project_layout_migration_live.sh` | doc/76 §8 存量迁移活体：未迁移入口 409 `117116`、用户文件进 content、字节哈希不变、幂等、故障／并发／kill -9 对账、配额 | 要 |
| `goal_replan_live.sh` | doc/75 重规划活体：同组修订不建继任组、继任创建与 handoff／复用快照（副本逐字节）、原组未终态先停后激活、不可行／不确定／错版本／链外拒绝、8 层预算、删除原项目后继任组仍可读 | 要 |
| `goal_replan_crash_live.sh` | doc/75 §8 双副本与崩溃活体：两副本并发创建只成功一个、同键并发回同一组、PG 插入前 kill -9 后重试收敛（孤儿目录不成组）、插入后 kill -9 由调度对账补齐并激活、原组收口后执行与交付各一次 | 要 |
| `agent_task_live_lib.sh` | 五个 agent_task 脚本共用的底座（注册 / 拉帧 / SQL / 等待与断言帮手），**source 用，不直接执行** | — |
| `flow_publish_live.sh` | doc/89 Flow 结果发布活体：正常发布（content/ 文件 + 头部 flowId + 详情 published + 来源会话 file_ref 日志行）／kill -9 补发（pending 残留、publishing 超时残留、真实 kill+重启+resume）／同名 -2 不覆盖／blocked 只读目录 republish 重试与 400 120106 | 要 |
| `flow_net_wait_live.sh` | doc/95 §9「一直等」活体（自起停隔离引擎 + fake 模型，不打真模型）：长挂 >190s 不被沙箱／出站客户端／代理／门控任何一层掐断、allow 后放行；SQL 置 run 收场 → 终态收口器删行 + SSE `resolved(flow_ended)`；迟到点击 404 `120301`。要 `TAKO_PG_DSN`（空隔离库）与 `TAKO_PSQL` | 不要 |
| `memory_live_lib.sh` | 六个 memory 脚本（外加 `run_stream_ui_live.sh`）共用的底座（注册 / 拉帧 / SQL 断言），**source 用，不直接执行**；`ml_signup` 在保留 `TOK`/`TEN`/`ML_UID` 的同时另输出 `ML_EMAIL`/`ML_PASSWORD`——给浏览器级活体把随机账号填进登录框用，只作脚本内部输入，不写日志、不落交付证据，既有调用方行为不变 | — |
| `check-expected.sh` | 守「19v6-04 散文」与「`expected.json`」的用例号集合一致 | — |
| `harness.py` | 三个脚本共用的底座：HTTP 调用、.env 取密钥、psql 补丁、断言计数 | — |
| `mcp_fetch_server.py` | doc/52 B3 的活体验收夹具：最小的 stdio MCP server（JSON-RPC 2.0，工具 `fetch_probe(url)`），在租户 MCP 的围栏里 `curl` 一个 URL 并回报 HTTP 码——用来打「租户 MCP 与 bash 同一条 profile、出站开、入站关」。配进租户 `mcp.json` 后由模型经 `tool_search` 激活再调用 | 要 |
| `provider_page_live.sh` | doc/111 §11.2 模型供应商页活体：页面配置闭环（目录→启用供应商→级联保存→生效视图与 tm 副本行带档位）＋ LLM 与搜索抓取分家实证（LLM 走套餐、web_search/web_fetch 仍走 DeepSeek）。预起引擎＋tm（头注有参数） | 要 |
| `gateway_live.sh` | doc/112 §11 网关活体：代配闭环（成员零操作真 run 走网关+VK）＋预算拒绝（402→`http_402` 错误行）＋用量对账（网关 per-VK vs 本地 per-key_fp 并排）。预起引擎＋tm＋**Bifrost**（`./scripts/dev.sh` 默认连 Bifrost 一起起，setup token 在 `tmp/dev/bifrost-setup-token`；或手动 `BIFROST_SETUP_TOKEN=<串> npx -y @maximhq/bifrost`，头注有参数） | 要 |

## 怎么起一个隔离引擎（靶子）

**别拿开发库当靶子**——脚本会注册账号、建项目、删默认工作区、留会话。
按下面这套起一个隔离实例：独立 PG 库 + 独立 Redis db + 独立 workspace。

```bash
# 1) 隔离 PG 库（dev.sh 的 PG 实例在 5433）
#    createdb / psql 不在 PATH 时用绝对路径，例如
#    PGBIN="$HOME/dev/ykcode/learn-golang/otel-ch-native/bin/postgres/bin"
"$PGBIN/createdb" -h 127.0.0.1 -p 5433 tako_acc 2>/dev/null || true

# 2) 装 pg_search 扩展——**少了它引擎起不来**（对话召回要它）
"$PGBIN/psql" -h 127.0.0.1 -p 5433 -d tako_acc -c "CREATE EXTENSION pg_search CASCADE;"

# 3) 隔离引擎（Redis db 7、workspace 落在 tmp/ 下）
cd yk-tako-eino
PATH="$HOME/sdk/go1.27.0/bin:$PATH" \
TAKO_JWT_SECRET='dev-only-jwt-secret-change-me-32bytes' \
TAKO_DATA_KEY='data-key-aaaaaaaaaaaaaaaaaaaaaaaa32' \
go run ./cmd/yktako \
  -engine 127.0.0.1:8943 \
  -pg "host=127.0.0.1 port=5433 dbname=tako_acc sslmode=disable" \
  -redis "redis://127.0.0.1:6390/7" \
  -workspace ../tmp/workspace-acc
```

两个容易踩的点：

- **Redis 的 db 索引要用 URL 形式**（`redis://host:port/db`）。写 `127.0.0.1:6390/7` 会被当成主机名，引擎报 `lookup tcp/6390/7: unknown port`。
- **`pg_search` 扩展没装，引擎直接退出**（不是降级，是 fail fast）。隔离库要单独装一次。

**Flow 活体（single / crash / multireplica）还要多给一组 env（缺一个 agent 子进程就秒死）**（2026-12-10 113 线实测定案）：

- `TAKO_FLOW_ROLE_ADMIN_DSN`／`TAKO_PG_DSN`＝**指向这个隔离库**（和 `-pg` 同库）。`.env` 里的这份指向开发库 `tako`——它对「引擎连开发库」是对的，但隔离库场景 `.env` 值就错位了：角色是集群级对象、`GRANT USAGE ON SCHEMA flow_private` 是按库的，agent 拿开发库当模板就报 `permission denied for schema flow_private` 秒死（进程环境非空时 godotenv 不覆盖，显式导出即可）。
- `TAKO_FLOW_WORKSPACE_ROOT`＝与 `-workspace` 同一个绝对根。
- 要 fake 模型时：`TAKO_PROVIDER_DEEPSEEK_BASE_URL=http://127.0.0.1:<fake端口>`（fake 用 `flow_v2_fake_model.py` 独立起，key 走 `TAKO_FLOW_FAKE_KEY`，先 export 再起）。
- crash 套件另外要：`TAKO_FLOW_CRASH_CONTROL=<0700 目录>` ＋ `TAKO_FLOW_ACCEPTANCE=1`（**只设 CONTROL 不够**，缺 `=1` 时 claim 每 tick 拒绝）。
- mid-suite 重启命令（`TAKO_ENGINE_RESTART*`）必须带同一套 env，且写法要用分组：`cd yk-tako-eino && { ENV… nohup ./cmd/yktako … & echo $! >"$PID_FILE"; }`——`cd && ENV nohup X & echo $!` 会因 `&&` 优先级把整段后台成子壳，pid 文件记错进程。

## 怎么跑

```bash
# 契约断言（机器真源这一侧）：红了退出码非零
TAKO_BASE=http://127.0.0.1:8943 TAKO_ENV=yk-tako-eino/.env \
  python3 scripts/acceptance/assert_contract.py

# 只跑不需要模型的核心用例（快，几秒）
... python3 scripts/acceptance/assert_contract.py --tier core

# 矩阵实跑（打印真实字节，人肉对齐用）
TAKO_BASE=... TAKO_ENV=... python3 scripts/acceptance/matrix.py

# 活体抽验（doc/28 / doc/35 / doc/32）
TAKO_BASE=... TAKO_ENV=... TAKO_MODEL=... bash scripts/acceptance/spotcheck.sh

# 散文 ↔ 机器真源的用例号一致性
bash scripts/acceptance/check-expected.sh
```

三条硬约束（2026-11-30 实踩，每条都值几小时）：

1. **本机跑 shell 活体统一加 `LC_ALL=C`**：`LC_ALL=C bash scripts/acceptance/xxx_live.sh`。
   /bin/bash 3.2 在 UTF-8 locale 下会把 `$pid）` 的全角括号首字节并进变量名，
   `set -u` 直接杀死脚本，报 `pid�: unbound variable` 这种乱码错误。
2. **hybrid 活体不能和任何其它 hybrid 引擎并行**：所有 hybrid 引擎共享 Redpanda
   topic 与消费组（tako-dialogue-es-v1 / tako-dialogue-vector-v1），并行会互抢消息，
   表现为「索引任务 180s 未收敛」「ES 文档数只有 1/N」。跑之前 `ps aux | grep yktako`
   确认没有别的 hybrid 引擎（包括之前为契约断言起的隔离引擎）。
3. **`memory_migrate_live.sh` 与 `project_layout_migration_live.sh` 必须显式传
   `TAKO_PG_DSN`（空隔离库）和 `TAKO_PSQL`（psql 绝对路径）**，缺了脚本第 2 秒
   退出（EXIT=2）。

参数：

| 变量 | 默认 | 说明 |
|---|---|---|
| `TAKO_BASE` | `http://127.0.0.1:8943` | 引擎地址 |
| `TAKO_ENV` | `<仓库根>/yk-tako-eino/.env` | 取模型密钥的 .env |
| `TAKO_MODEL` | `deepseek/deepseek-flash` | 租户里配的模型 ref（`matrix.py`、`assert_contract.py`、`spotcheck.sh` 用） |
| `TAKO_PG_DSN` | 空 | 直连 PG 的 DSN。**`4-busy-rejected` 那条要它**（要造「running + 活租约」的忙闸）；不给就跳过并明说，不假装跑过 |
| `TAKO_PSQL` | `psql` | psql 可执行文件路径 |
| `TAKO_WS_ROOT` | `<仓库根>/tmp/workspace-acc` | 引擎的 workspace 根；`op=seed_ws` 往项目目录造文件要用 |

`taskboard_crash.sh` 与 `question_crash.sh` 自己还多要三个（没有就不跑）：

| 变量 | 说明 |
|---|---|
| `TAKO_ENGINE_PIDS` | 要 `kill -9` 的引擎进程 PID（空格分隔）——**只指隔离实例**，别指 dev.sh 起的那个 |
| `TAKO_ENGINE_RESTART` | 重启引擎的命令（一行 shell 片段，后台起） |
| `TAKO_LEASE_WAIT` | 等租约过期的秒数，默认 35（引擎 lease TTL 30s） |

`memory_redpanda_crash.sh` 用同一对 `TAKO_ENGINE_PIDS` / `TAKO_ENGINE_RESTART`（契约相同：RESTART 必须带与被杀实例相同的 `-pg` / `-redis` / `-workspace` / `TAKO_JWT_SECRET` / broker 环境）。

## 记忆活体（doc/65）怎么跑

六个脚本两类起法。公共纪律：注册密码随机生成（脚本里不出现密码字面量）；模型密钥与 broker 凭据只从环境变量读；kill 只打 `TAKO_ENGINE_PIDS` 指定的隔离 PID 或脚本自己起的进程；不调 `/api/dev/reset`。

**自起停类**（脚本自己起停引擎，不用预起；靶子库给空的隔离 PG 库）：

```bash
# 迁移与双向互切（不打模型、不连 broker；Redis db、引擎端口可在脚本头注给的变量里换）
TAKO_PG_DSN="host=127.0.0.1 port=5433 dbname=tako_mig sslmode=disable" \
TAKO_PSQL="$PGBIN/psql" \
  bash scripts/acceptance/memory_migrate_live.sh

# 多副本文件竞争（两台引擎共库共 workspace）
TAKO_PG_DSN="host=127.0.0.1 port=5433 dbname=tako_race sslmode=disable" \
TAKO_PSQL="$PGBIN/psql" \
  bash scripts/acceptance/memory_file_race.sh
```

**预起引擎类**（pipeline / markdown / crash / project_delete）：先按「怎么起一个隔离引擎」起一台，加模式与 broker。夹具目录脚本自己 `mkdir -p`（含 tenant/project 路径链），不用手建：

```bash
cd yk-tako-eino
set -a; source .env; set +a   # broker 凭据也放 .env——只进环境，不进任何文件
TAKO_MEMORY_MODE=pipeline \
TAKO_REDPANDA_BROKERS=<broker地址> TAKO_REDPANDA_USER=<用户> \
TAKO_REDPANDA_PASSWORD=<密码> TAKO_REDPANDA_MECH=SCRAM-SHA-256 \
TAKO_JWT_SECRET='dev-only-jwt-secret-change-me-32bytes' \
  go run ./cmd/yktako -engine 127.0.0.1:8943 \
    -pg "host=127.0.0.1 port=5433 dbname=tako_mem sslmode=disable" \
    -redis "redis://127.0.0.1:6390/10" -workspace ../tmp/workspace-mem
```

```bash
# pipeline 活体——broker 不可达时明确报「缺 broker，未跑」并退出非零，不静默当通过
TAKO_BASE=http://127.0.0.1:8943 TAKO_ENV=yk-tako-eino/.env \
TAKO_PG_DSN="host=127.0.0.1 port=5433 dbname=tako_mem sslmode=disable" \
TAKO_PSQL="$PGBIN/psql" \
  bash scripts/acceptance/memory_pipeline_live.sh

# crash 活体——另给 TAKO_ENGINE_PIDS / TAKO_ENGINE_RESTART（见上表）

# markdown 活体——TAKO_MEMORY_MODE=markdown、不带 broker 变量，另必给 TAKO_WS_ROOT（= 引擎 -workspace）
# project_delete 活体——同 markdown 起法即可（级联在存储层，与模式无关）
```

```bash
TAKO_BASE=http://127.0.0.1:8943 TAKO_ENV=yk-tako-eino/.env \
TAKO_PG_DSN="host=127.0.0.1 port=5433 dbname=tako_acc sslmode=disable" \
TAKO_PSQL="$PGBIN/psql" \
TAKO_ENGINE_PIDS="$(pgrep -f 'yktako -engine 127.0.0.1:8943' | tr '\n' ' ')" \
TAKO_ENGINE_RESTART='cd <仓库根>/yk-tako-eino && nohup go run ./cmd/yktako -engine 127.0.0.1:8943 ... &' \
  bash scripts/acceptance/taskboard_crash.sh
```

依赖：`python3`、`curl`、`jq`；`psql` 只在要造忙闸时用。

## 持久 Task 活体（doc/70）怎么跑

五个脚本两类起法。公共纪律与 memory 活体相同（kill 只打隔离实例、不调 `/api/dev/reset`）。

**预起引擎类**（single / dag / busy）：按「怎么起一个隔离引擎」起一台，**调度循环要开着**——
默认 `-task-interval 1s` 就是开；契约断言那种 `-task-interval=-1s` 的引擎跑不了活体。
建议配 `TAKO_MEMORY_MODE=markdown`（免 broker；这几场不验记忆行为）：

```bash
TAKO_BASE=http://127.0.0.1:8943 TAKO_ENV=yk-tako-eino/.env \
TAKO_PG_DSN="host=127.0.0.1 port=5433 dbname=tako_acc sslmode=disable" \
TAKO_PSQL="$PGBIN/psql" \
  bash scripts/acceptance/agent_task_single_live.sh
# dag / busy 同参数。busy 另要 TAKO_PSQL 直连（要读 runs 租约）。
```

**crash（预起引擎类 + 崩溃对）**：靶子就是上面那台（single/dag/busy 跑完后跑它——它会把引擎 kill -9 再重启），
另给 `TAKO_ENGINE_PIDS` / `TAKO_ENGINE_RESTART`，契约与 `taskboard_crash.sh` 相同：
RESTART 必须带与被杀实例相同的 `-pg` / `-redis` / `-workspace` / `TAKO_JWT_SECRET`，调度循环要开着：

```bash
TAKO_BASE=http://127.0.0.1:8943 TAKO_ENV=yk-tako-eino/.env \
TAKO_PG_DSN="host=127.0.0.1 port=5433 dbname=tako_acc sslmode=disable" \
TAKO_PSQL="$PGBIN/psql" \
TAKO_ENGINE_PIDS="$(lsof -tiTCP:8943 -sTCP:LISTEN | tr '\n' ' ')" \
TAKO_ENGINE_RESTART='cd <仓库根>/yk-tako-eino && TAKO_MEMORY_MODE=markdown \
TAKO_JWT_SECRET="dev-only-jwt-secret-change-me-32bytes" \
nohup /tmp/yktako-acc -engine 127.0.0.1:8943 -pg "host=127.0.0.1 port=5433 dbname=tako_acc sslmode=disable" \
  -redis "redis://127.0.0.1:6390/7" -workspace ../tmp/workspace-acc >>/tmp/yktako-acc.log 2>&1 &' \
  bash scripts/acceptance/agent_task_crash_live.sh
```

**two_replicas（自起停类）**：脚本自己 `go build` 并起停两台引擎（共库、双端口），不用预起；
靶子库给**空的**隔离 PG 库，脚本自己在里面建 `pg_search` 扩展（端口默认 8956/8957，
可用 `TAKO_ENGINE_PORT_A/B` 换；Redis 默认 `redis://127.0.0.1:6390/11`）：

```bash
TAKO_PG_DSN="host=127.0.0.1 port=5433 dbname=tako_task sslmode=disable" \
TAKO_PSQL="$PGBIN/psql" \
  bash scripts/acceptance/agent_task_two_replicas_live.sh
```

## Flow v2 崩溃活体（doc/92）

`flow_crash_live.sh` 会真实杀死并重启隔离引擎，覆盖 launcher、Driver、Host、子代理和已落盘用量回执等窗口。运行前必须让同一套 PG、Redis 和 workspace 上**只有一个 Flow 调度器**：`launcher_before_release` 发生在 Claim 之前，此时还没有 Flow 身份，暂停的 launcher 与另一个调度器争领 `queued` Flow 是合法行为，会让“停止尚未提交的 Flow”场景失去固定前提。跨副本领取与停止竞争改用 `flow_multireplica_live.sh`，不要两台一起跑崩溃套件。

脚本要求 `TAKO_FLOW_CRASH_CONTROL` 指向当前用户独占的绝对 0700 目录，并要求真实崩溃探针、引擎精确 PID＋启动时间、重启命令和异机清扫证明助手；缺适配器就失败，不跳过窗口。普通模型／厂商密钥不得进入子进程环境，确定性模型由 Flow 验收底座单独配置。

## 期望字节在哪

- **机器真源**：`expected.json`。
- **人读版**：`doc/19-v6/19v6-04-验收-curl.md`（散文，用例 → curl → 期望字节）。

两份**同批改**。改了散文就要改清单，`check-expected.sh` 守着两边的用例号集合一致；
清单里 `declared_not_asserted` 显式登记「声明了但暂不断言」的用例与原因（不假装覆盖）。

### 清单怎么写

```jsonc
{
  "id": "3-unknown-session",
  "case": "用例 3",          // 必须与 19v6-04 的「用例 N」对得上
  "tier": "core",            // core=不需要模型，必须全过；model=要真跑一轮
  "desc": "未知 sessionId：三个端点一律 404 112001",
  "steps": [
    {
      "method": "GET", "path": "/api/sessions/s_nope",
      "auth": true,                    // 默认带 token；false = 不带（测 401）
      "capture": {"sid": "data.sessionId"},   // 存成变量，后面的 {sid} 引用
      "expect": {
        "http": 404,
        "code": 112001,
        "message": "找不到这场会话",
        "data": null,                   // 子集比对：只断点名的键
        "data_keys": ["a", "b"],        // 键集与键序必须逐字相同（要精确就写这个）
        "frame_kinds_contains": ["start", "terminal"],
        "rows_len_equals": "{rows_before}",
        "data_contains": {                // 只断「含某几段」，不逐字比全文
          "path": "output",               // 给**逐请求变**的字节用（例：bash 落盘提示行里的 run id）
          "contains": ["（stdout 完整输出已存到 .tako/bash/", "共 100000 字节"]
        }
      }
    }
  ]
}
```

步骤类型：`op=signup`（建账号+租户+配模型）、`op=wait_terminal`（等这场跑完出 terminal 帧）、
`op=wait_settled`（等**会话落定**——terminal 帧比 DB 翻终态早一拍，只等帧会撞出假失败）、
`op=seed_ws`（往**项目目录**里造文件/目录/符号链接——产出文件在文件系统上，SQL 造不出来；
目录布局 = `<workspace根>/tenants/<tid>/workspaces/<wid>/`，根由 `TAKO_WS_ROOT` 给）、
带 `sql` 的步骤（请求前先跑一句 SQL）。

用例级字段 `needs`：值 `pg` = 要直连 PG（造「忙」闸）、`sandbox` = 要 macOS 的 `sandbox-exec`
（bash 的围栏；Linux 上引擎对 bash fail closed，见 doc/35）。条件不满足时这条**跳过并说明原因**，
不假装跑过。

## 什么时候必须跑

- 改了契约字节（端点的请求/响应/帧格式/业务码）→ 跑 `assert_contract.py`，
  并同步 `doc/19-v6/19v6-04-验收-curl.md` 与 `expected.json`。
- 改了存储形态、游标语义、多租户可见性 → 跑 `spotcheck.sh`。
- 改了记忆两层（doc/65）的存储、抽取、召回、迁移或模式行为 → 跑对应的 `memory_*.sh`（改契约字节另走第一条）。
- 只改了模型侧的散文期望 → 也要跑 `check-expected.sh`，确认清单与散文没脱节。
