# tm 第二包 · tm 独立服务 ＋ /platform 推送 ＋ 控制台（结论页）

> 施工日 2026-12-08；当日验收通过、合并 main（merge `9f04b3f`）；push 冻结。
> 「现在该怎么做」以 [doc/109](../../109-记忆独立产品与模型配置.md)（尤其 §12.4）与代码为准；本页只提炼这次做了什么、怎么验的。

## 问题

记忆产品要能独立部署（别的系统接进来用），三件事缺一不可：tm 得是**独立进程**（说 mem0 自托管 REST 协议）；tako 里的配置真源（哪一格用哪个模型、密钥是什么）得**推给 tm 的副本**；运营得有个**控制台**看记忆、查日志、改部署设置。不做的后果：记忆永远长在 tako 进程里，换宿主就要重写一遍；tm 拿不到配置就解析不出「这个人此刻该用哪个模型」；出问题只能翻引擎日志。

## 完成线（doc/109 §11 第二包六条）→ 结果

| # | 完成线 | 结果 |
|---|---|---|
| 1 | tako 改一格 → tm 副本跟着变；批量幂等；旧版本不覆盖；全量重推不重复 | ✅ 活体场 1 ＋ 快闸（版本序、reconcile 不重复） |
| 2 | mem0 客户端走完增列搜改删历史；字节与实采一致 | ✅ 活体场 2 逐字对照（机器真源＝真 mem0ai 2.2.1 实采 25 条） |
| 3 | 两组织互读不到 | ✅ 活体场 3 |
| 4 | 控制台免登录、搜删记忆、无模型设置页、两页有数据 | ✅ 活体场 4（换票 15 分钟短期票） |
| 5 | console typecheck/build 绿 | ✅ |
| 6 | APMPlus 改完不重启生效 | ✅ 热换机制验证（端到端等真 AppKey，如实注记） |

## 动了什么（6 主题 → 两仓 8 commit）

- 子仓 `third_party/yk-tako-mem`：`tm/`（mem0 协议、/platform、双 token、console API、APMPlus 热换）、`cmd/tm/`（独立进程）、`console/`（Vue 五页）、memory/（表搬 tm schema、SearchMemories、写后同步向量化）、calllog/（取消保护）
- 宿主 `yk-tako-eino`：`tmpush.go`（推送＋对账）、auth.go 换票端点与钩点、117 三件套、main.go（删 TAKO_MEMORY_MODEL）、验收脚本与实采真源
- commit 映射与验收总账见 [doc/109 §12.4](../../109-记忆独立产品与模型配置.md)；业务码 122001–122009 见 [doc/40 §4.2j](../../40-响应信封统一.md)
- **提交说明有一处写少了（不改历史，在此记档）**：子仓第一条 commit `90cd587` 的说明只提了「推送日志主键」这一个修复，代码里还包含下面第 2、3 条（mem0 三端视图拆分、tm 信封键序）——代码本身是全的，只是说明漏了这两项。

## 验收

活体五场 68/0（`scripts/acceptance/tm_pack2_live.sh`，参数化隔离环境）；宿主 `go test ./internal/runengine` 193.8s 绿；子仓全量绿；console typecheck/build 绿；check-expected 85 用例一致；**变异 7 次全打红、还原 SHA 一致**。

**施工＋验收期共修四个真产品 bug 和一个脚本缺陷**（都有回归测试和变异验证；完整归因见 [evidence/交付报告.md](evidence/交付报告.md) 与 [handoff.md](handoff.md) 顶部更正注）：

1. **推送日志只剩一行**：`LogPush` 不填主键，每行都落空串主键，第二行起撞键被丢（活体场 1 打出）。修法：主键用 ulid。回归 `TestPushLogTwoRows`。
2. **mem0 响应形状与实采不符**：tm 的列表、单条、搜索三个端点共用同一个宽视图，与真 mem0 实采的三种形状都对不上（活体 run 8 打出）。修法：拆成 `mem0ListView` / `mem0MemoryView` / `mem0AllView` 三个视图。回归：协议测试加三端严格键序断言。
3. **tm 信封键序违反 doc/40**：`writeEnv` 用 map 序列化，写成 `code,data,message`，而 doc/40 规定固定顺序是 `code` → `message` → `data`（活体 run 8 打出）。修法：改成 struct `tmEnvelope`。回归 `TestEnvelopeKeyOrder`。
4. **对账快照每小时清空副本里的组织格**：打包侧把 `orgSlots` 写死成空数组，而 tm 按「快照里没有的活行＝真源已删」软删（用户问「对账为什么不覆盖最新配置」时查出）。修法：快照从租户运行时配置读出组织两格。回归：`tmpush_test.go` 两条，加子仓 `TestReplicaReconcileNoDuplicates` 的组织格两腿。由此立横切契约**「平台→副本的对账快照必须完整」**（doc/16 §2c）：tm 按缺席即删执行，tako 打包侧为完整性负责——查询失败就放弃整轮，绝不推半份。

脚本缺陷（不是产品问题）：活体脚本没配 `apmAppKey`，导出器起不来，场 5 的热换日志出不来；脚本已补上。

## 拍板记录（2026-12-08 用户定）

- **删 `TAKO_MEMORY_MODEL`**（走不到的配置项）；**halfvec 维持不开**（>2000 维需求出现再议）；**组织两格落独立表**（根因级修法，迁移归第三包，doc/109 §5.4）；APM AppKey 用户迟些申请。
- commit 粒度＝六主题；merge 进 main；worktree 保留；push 冻结。

## 关联真源

[doc/109](../../109-记忆独立产品与模型配置.md)（§5.4 组织格独立表、§7.3/§7.4 落地注记、§11.1 闭环台账、§12.4 落点）、[doc/40 §4.2j](../../40-响应信封统一.md)（122xxx）、[doc/16](../../16-能力复刻总规划.md)（6b 行、§2c 对账契约）、[doc/110 §5](../../110-记忆线施工路线图.md)（下一包路线）、契约用例 117（19v6-04＋expected.json＋contract_test.go）、`scripts/acceptance/{expected_mem0.json,tm_pack2_live.sh,capture_mem0_baseline.py}`。
