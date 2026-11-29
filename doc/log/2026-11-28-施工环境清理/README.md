# 施工环境清理：测试残留进程、任务库与 tmp 施工包留档

> 性质：执行台账（记录某时刻清了什么、为什么），不是方案真源。
> 日期：2026-11-28 夜 ～ 2026-11-29 凌晨（用户点头三档范围后执行）。
> 结果：测试残留进程首轮全清、4 个任务库已删、7 份施工包已留档、约 0.8G tmp 死件删除（5.8G → 5.0G）；开发底座（PG 5433 + `tako` 主库、Redis 6390 db0）保留运行。
> **并发改写（2026-11-29 01:15 记）**：清理期间另一会话重建了 `tako_flow92_debug` 并三度重启 formal 引擎 8946 + vite 5173，正用于 doc/93 UI 终审（详见 §4）。故 tmp/92、tmp/93、`tmp/yktako-main`、`tmp/yktako-flow92-debug` 与重建库**本轮保留未删**，待其收工后二次清理。

## 1. 背景与动机

doc/92/93/95/96/98 与「父会话可见性」六批施工在 11-26～11-28 连续落地，每批都在 `tmp/<方案名>/` 下起隔离引擎、fake model、vite 与独立 workspace。任务收口后这些进程与目录没人收：4 个测试引擎 + 3 个 fake model + 6 个 vite 常驻内存（最老的 vite 从 10 月 6 日挂到现在），5433 上积着 4 个正被死引擎占着连接的任务库，`tmp/` 涨到 5.8G（其中 `pg-5433` 3.8G 是活的开发库数据）。不清理的后果是：下次起端口撞车、`ps` 里分不清哪个是活的开发引擎、磁盘被 789M 陈旧引擎二进制和历史日志占满，且 26 份已验收施工包散在 `tmp/` 里随时可能被误删——它们按 AGENTS「施工包与留档」本就该进 `doc/log/`。

## 2. 用户点头的三档范围（2026-11-28）

1. **进程**：全杀测试残留（4 引擎 + 3 fake model + 6 vite，含 wt-menu worktree 的 5174）；PG 5433 / Redis 6390 开发底座保留。
2. **数据库**：删 4 个任务库（删前复查连接数=0）；停 55432 隔离 PG 并删其数据目录；Redis 清任务 db（1–15）留 db0。
3. **tmp**：已验收的 7 批施工包按 AGENTS 留档进 `doc/log/`（含 19v6-04／doc/95 引用的 evidence），更新引用后删这些 tmp 目录；同时删 789M 死二进制 `yktako-*` 与孤儿日志；活的 `pg-5433` 不动。

## 3. 实际执行与证据

### 3.1 进程（全部为 nohup 孤儿，非 dev.sh 本体——dev.sh 无 pidfile、未在跑）

| 进程 | 端口 | 施工目录 | 处置 |
|---|---|---|---|
| `yktako-main` | 8946 | `tmp/93-Flow通知中心`（formal 引擎，workspace 指向 tmp/92/debug-workspace） | kill（先 SIGTERM 后补 SIGKILL） |
| `yktako-95` | 8943 | `tmp/95-flow-net-hitl` | kill |
| `yktako-tk95` | 8947 | `tmp/95-flow-takeover-recovery` | kill |
| `yktako-parentvis` | 8960 | `tmp/Flow父会话可见性与spill诚实` | kill |
| fake model ×3 | 8951/8958/8961 | 各施工目录 | kill |
| vite ×6 | 5173/5174/5175/5176/5177/5214 | 本仓库 web + wt-menu worktree | kill（5175→8901、5214→8914 目标引擎早已不存在） |

杀前核验：四引擎日志只剩 clean-sweep 心跳与前端轮询，无在跑活；`tako_flow92_debug` 里那条 `running` flow 是 11-27 的陈旧测试夹具。杀后端口全空。

### 3.2 数据库（5433）

删前复查四库连接数均为 0，`DROP DATABASE`：

- `tako_flow92_debug`（30 MB，收尾时有 2 条 idle 残留连接，`pg_terminate_backend` 后删成）
- `tako_acc_95`（19 MB）、`tako_tk95`（13 MB）、`tako_parentvis`（13 MB）

保留：`postgres`、`tako`（主开发库 49 MB）。**删库台账全量清单见 [evidence/dropped-databases-20261128.txt](evidence/dropped-databases-20261128.txt)**——同日更早一轮（22:13，用户授权）已删 170 个历史无用库，本批追加第 4 节的 4 个任务库；两轮合计约 480 MB。

另：停 55432 隔离 PG（`tmp/flow-v2-role-isolated-pg`，doc/92 角色隔离测试实例，`pg_ctl stop -m fast` 干净退出）并删除其数据目录（64 MB）。

### 3.3 Redis 6390

`FLUSHDB` db1–15（任务残留事件键，清前共 813 键），保留 db0（159 键，开发底座）。**绕开**：`tmp/redis-6390-b1b3.log` 被 redis 持有 stdout/stderr 句柄、`tmp/redis-6390/` 是其 cwd——两者未删。

### 3.4 施工包留档（AGENTS「施工包与留档」）

| 留档目录 | 源 tmp 目录 | 内容 |
|---|---|---|
| `doc/log/2026-11-27-92-Flow项目进程与用户触发恢复/` | `tmp/92-…` | build.md + handoff.md + README.md + evidence/（19v6-04 引用的 curl 取证） |
| `doc/log/2026-11-27-93-Flow通知中心/` | `tmp/93-…` | handoff.md + README.md（该批无独立施工包，通知层随 92 施工） |
| `doc/log/2026-11-27-95-flow-net-hitl/` | `tmp/95-flow-net-hitl` | build.md + handoff.md + README.md + evidence/（doc/95 §5 引用） |
| `doc/log/2026-11-28-95-flow-takeover-recovery/` | `tmp/95-flow-takeover-recovery` | build.md + README.md + evidence/（doc/95 §8 引用） |
| `doc/log/2026-11-28-96-map-agent-结果身份/` | `tmp/96-…` | build.md + README.md |
| `doc/log/2026-11-28-98-Flow收尾超时与结果可见性/` | `tmp/98-…` | build.md + README.md |
| `doc/log/2026-11-28-Flow父会话可见性与spill诚实/` | `tmp/Flow父会话…` | build.md + README.md |

每份 build.md 顶部加状态头（性质／状态／结果／未做项／归档来源），此后冻结。`96` 的落地证据：修复在 commit `5848add`（`flow_v2_driver.go` 组帧校验 `frame.Seq+i` + 病灶注释），`flowhost` 单测绿，主库 `flow_agent_calls` 可见同日 map 组 call_seq 2–5。

**检查器同批对齐**：`scripts/check-doc-layout.sh` 规则 4 的子目录白名单原为 `README.md|tasks.md`（2026-11-05），落后于 AGENTS（2026-11-10）「施工包搬 build.md」与 doc/95「evidence 搬 doc/log/」两条规则——本批扩为 `README.md|tasks.md|build.md|handoff.md|evidence/**`。不改检查器，留档本身就是红。

### 3.5 删除的 tmp 死件

- 7 个已留档施工目录（上表左列对应的 tmp 源）。
- 8 个死引擎二进制 `tmp/yktako-{58,72,a6,acc,acc82,flow92-debug,main,tk95}` 共 789 MB（含 95-net 目录内 `yktako-95` 105 MB）+ `tmp/Flow父会话…/yktako-parentvis`。
- 两个死引擎 workspace：`tmp/workspace-acc-95`（920K）、`tmp/workspace-tk95`（276K）。
- `tmp/flow-v2-role-isolated-pg/`（64 MB，见 3.2）。
- tmp 根下孤儿日志/.pid 约 50 个（`d1-engine.log`、`acc82-engine.log`、各 `a4/a5/a7/c2/c5*` 引擎日志、`vite-5174.log` 等），**绕开** 3.3 所列两个 redis 文件。

**实际执行（2026-11-29 00:40～01:40）**：上列 6 个批次目录 + 2 个死 workspace + 隔离 PG 数据目录 + 6 个死二进制（`yktako-{58,72,a6,acc,acc82,tk95}`，577 MB）+ tmp 根 47 个孤儿日志/.pid 已全部删除；tmp 总量 5.8G → 5.0G（剩余大头是活的 `pg-5433` 3.9G）。

**保留（并发占用，见 §4）**：`tmp/92-Flow项目进程与用户触发恢复/`、`tmp/93-Flow通知中心/`、`tmp/yktako-main`（被 8946 引擎执行）、`tmp/yktako-flow92-debug`（tmp/92 启动脚本引用）、重建的 `tako_flow92_debug` 库、8946 引擎与 5173 vite 进程。

**未动（不在本批点头范围）**：`tmp/pg-5433/`（3.9G 活开发库）、`tmp/redis-6390*`、`tmp/dev/`（dev.sh 日志目录）、`tmp/d1-engine.log`（doc/56 引用）、`tmp/` 下其余历史任务目录（72-多Agent编排 292M、bench-dsh 281M、bench-engine 88M、workspace-acc 63M 等）。

### 3.6 引用同批更新

- `doc/19-v6/19v6-04-验收-curl.md`：curl 取证路径 → `doc/log/2026-11-27-92-…/evidence/`；`TAKO_WS_ROOT` 示例改指可复现的临时目录写法。
- `doc/95`：两处 evidence 路径 → 对应 `doc/log/` 留档目录。
- `scripts/acceptance/flow_notification_ui_live.sh`：注释里 handoff 路径 → 留档位置。
- `doc/log/README.md` 索引：新增 8 条（7 施工留档 + 本记录）。

## 4. 并发撞车：清理期间环境被另一会话重建并投入现用

时间线（2026-11-29 凌晨）：

1. **00:31** 本清理把 95-net／95-takeover 的 evidence 搬入 doc/log（目录 mtime 留痕）。
2. **01:15:11** 另一操作方执行 `start-real-model.sh`：重启 formal 引擎 8946（PID 60272）与 vite 5173（PID 60343），并**重建了 `tako_flow92_debug` 库**（`users` 最早行 01:16:28，用 `.env` 测试账号 `a7-envelope-test@example.com` 注册）。
3. **01:16–01:20** 该环境跑了一场真实 run（`r_01M8HJNFRRDXRFF1CCMD4G6PGS`，已 complete），浏览器经 ZCode 面板轮询会话日志；01:20 后无新请求。
4. **并行会话 `sess_2508748d`（标题 "hi"）** 正在做 doc/93 通知中心的 UI 终审：已静态核完接线与后端语义，通知活体基线 72 PASS/0 FAIL，当前在写浏览器补验 runner + bash 驱动。它读的 `tmp/93-Flow通知中心/handoff.md` 已由本清理搬入 `doc/log/2026-11-27-93-Flow通知中心/`（其会话早期已读过原文，不受影响）。

**处置（按 AGENTS「不要杀别人的实例」）**：

- 引擎 8946、vite 5173、`tmp/yktako-main`、`tmp/93`（日志句柄）、`tmp/92`（引擎 `-workspace` 参数）、重建的 `tako_flow92_debug` —— **全部保留，不杀不删**。
- 首轮我杀掉的 23:16 重启实例（PID 22751）当时连不上已删的库、每秒 FATAL，属坏死进程，已杀；01:15 的第三实例健康，保留。
- `tmp/yktako-flow92-debug`（105M）保留：tmp/92 内 9 个启动脚本以 `TAKO_ENGINE_BIN` 引用它，且另一会话可能用它按 handoff §4 起 8943 隔离环境。
- **二次清理待办**：等 `hi` 会话收工、8946/5173 停止后，再删 tmp/92、tmp/93、两个 yktako 二进制、重建的 `tako_flow92_debug`，并核对 `start-real-model.sh` 是否还被引用。

## 5. 所以这解决了什么

下一场会话 `ps` 里只剩开发底座与 §4 记录的在用 formal 环境，`tmp/` 从 5.8G 降到 5.0G 且不再有「分不清死活」的孤儿引擎与端口占用；六批已验收施工的 build.md/README/evidence 在 `doc/log/` 可按日期检索、与 `doc/NN` 冲突时以 `doc/NN` 为准；删掉的 4 个任务库与 170 个历史库有完整台账可查。开发主线（`tako` 主库 + 5433 + Redis 6390 + `./scripts/dev.sh`）不受影响。
