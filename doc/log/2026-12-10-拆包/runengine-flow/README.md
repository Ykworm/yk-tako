# runengine 拆包 · 第 1 拆 flow（结论页）

> 施工日 2026-12-10；当日验收并提交（分支 `feat/113-split-flow`，基线 main `0640dd4`；**子仓 `third_party/yk-tako-mem` 零改动**）；push 冻结。
> 「现在代码长什么样」以 [doc/92](../../../92-动态工作流Flow-项目进程与用户触发恢复.md) 第 10 节落点与代码为准；本页只提炼做了什么、怎么验的。原始施工包冻结在 [build.md](build.md)。

## 问题

`internal/runengine` 单包 74k 行，同时装着对话引擎与 Flow 执行器：flow 族 31 个产品文件 19,376 行挤在里面，改动互相牵动、包边界名存实亡。目标：flow 族拆出独立包 `internal/flow`，方向**单向**（flow → core，core 永不 import flow），行数净增受预算约束。

## 拍板（阶段 0 耦合矩阵后）

- D1–D5 照方案；C1＝a：flow 契约视图 DTO 留 core（`contract_test.go` 零字节改动是硬验收）。
- 行数红线：全仓非测试净增 ≤400，**豁免清单制**（`scripts/package-size-exemptions.tsv`，声明值是上限）。
- core 侧协调钩子测试迁去 flow 包（core 里靠替身覆盖为空，实现测试必须跟实现同包）。

## 动了什么

- **迁移**：31 个产品文件 `git mv` 进 `internal/flow`（rename 可追溯）；新增 4 个胶水（`coordination/handlers/mounts/web_tools.go`）；core 侧留 3 个新文件（`contract_views.go` 契约 DTO、`run_box.go` ctx 身份盒、`export_aliases.go` 31 条单向导出别名）。
- **M5 四刀**：P0 修复（flow schema 迁移调用点在拆包中丢失，上移到组合根 `internal/app` 并加机器断言）；17＋8 个测试文件迁 `internal/flow`；别名清理（实测 31 条全有引用，零删除）＋死 helper 清除；size 闸（`scripts/check-package-size.sh`＋豁免 TSV）＋单向边界规则进 `check-package-boundaries.sh`。
- **装配**：`app.OpenStore`/`app.Migrate` 接 flow 迁移；main.go 装配段走 `flow.NewStore → assembleFlowRuntime → flow.NewHandlers → Attach*`。
- **加刀（doc/109 遗留，用户拍板并线）**：`internal/app` 三个红测试修绿——两个测试欠账（calllog 核对、fixture 种子按 public 找表）＋**一个真产品缺陷**：`-memory-migrate-to` 入口 `memory_migrate.go` 12 处裸表名 SQL 在 tm 库上系统性坏。修法＝`runengine.MemorySchemaName`（app init 注入）＋ `memoryTable()` 12 处前缀；`tableExists` 裸名探测故意不动（语义＝探 public 老结构）。
- **doc**：doc/92/93/16/README 四文件 8 处现行落点同步到新包位置（历史条目不搬家）；`scripts/acceptance/README.md` 补隔离库引擎 env 全集（Flow 活体前置）。

## 验收（全部实测）

| 项 | 结果 |
|---|---|
| 契约全量 `assert_contract.py` | 当前 **798/3/2**＝基线 0640dd4 同一份 expected.json 同口径（3 红是 memory SQL，main 既有，不属本线）→ **契约层零字节变化成立** |
| 包内测试 | `internal/app`（8.2s）/ `internal/runengine`（158.6s，含 contract_test 786 字节断言）/ `internal/flow`（37.9s）**三包全绿**；子仓 test/vet 绿、git 干净；web typecheck/build 绿 |
| 空库建表 | 空库起引擎 12 张 flow 族表全建，`run_tasks_source_flow_once` 局部索引在 |
| flow 活体 | net_wait **PASS 10/0**；publish 可判部分全绿（3 红定性为脚本过期/环境缺陷）；crash **47/48**（唯一红＝macOS boot_id 漂移，main 既有，见下）；multireplica **55/55 全绿**；single 未判绿（脚本过期＋env 前置，已补 README） |
| 机械闸 | size 闸：净增 **+420** − 豁免 52 ＝ **368/400（余 32）**；判红演示（加 60 行 → 退出码 1 → 还原后 shasum 一致）；单向边界＋五检查脚本全绿 |
| 行数对账 | 全仓非测试 +420（两种口径一致）；逐目录：flow +19,811 / runengine −19,428 / app +22＋加刀净增，其余 0 |

## 已知边界（不属本线，记档）

- **macOS boot_id 脆弱点**：`/var/run/com.apple.boot.boottime` 被系统移除后 boot 身份 fallback 换源，同机重启的新引擎把旧执行当「异机」跳过对账（代码与基线逐字一致，main 既有；Linux 单一来源无此问题）。修复方向＝boot 身份多源一致性，引擎线另行处理。
- `flow_single_live.sh` / `flow_replica_live.sh` / `flow_security_live.sh` 在 main 上就是坏的（查不存在的列、传不存在的 flag），判 113 红绿无效；修复属脚本线。
- 两个离线入口（`-migrate-project-layout` / `-memory-migrate-to`）不建 flow 族 schema（core 不得 import flow），普通启动路径由 `app.OpenStore` 覆盖——可接受，点名记档。
- `internal/app` 三个 main 既有红测试已随本线加刀修绿（见上）。

## 将来 k8s 化的设计推演（2026-12-10 讨论，未施工）

把 Flow 执行搬上多 node k8s 时，对账问题会**变简单**，但当前裸机实现直接搬会有缺口：

- **身份该记 pod 不是 node**：Flow 子进程组跑在引擎 pod 容器里，pgid 只在该 pod 的 PID namespace 内有意义；host_id 记 pod 名（代码 `HostID = hostname` 在 k8s 里天然等于 pod 名，指向恰好正确）。
- **容器边界即清理边界**：pod 死＝整棵进程树必死（kubelet 兜底）。「杀孤儿」整个消失，对账退化为**只补账**（PG 状态收敛），判定＝「账上的 pod 名不在存活 pod 列表 ⇒ 直接补账」，连 PID 核验都可省。
- **当前实现的缺口**：新 pod 扫到旧 pod 的记录会走「异机跳过」分支，而旧 pod 已不存在、永远没人补账 → Flow 卡 running 鬼影。boot_id 也救不了：容器共享宿主内核，读到的是 node 的 boot_id，同 node 新旧 pod 同值，判不出 pod 换代。
- **boot_id 在 k8s 基本退役**：pod 名天然唯一且不可复用，身份锚用 pod 名即可。

## 关联真源

- 方案与拍板：施工前讨论稿（随 tmp/113-拆包/ 清理），结论沉淀在本页与 build.md。
- 落点：[doc/92](../../../92-动态工作流Flow-项目进程与用户触发恢复.md) 第 10 节、doc/README现行真源表。
- 机械闸：`scripts/check-package-size.sh`＋`scripts/package-size-exemptions.tsv`＋`scripts/check-package-boundaries.sh`。
- Flow 活体前置：`scripts/acceptance/README.md`「怎么起一个隔离引擎」节。
