# 109 第三包 · 其余三种载体装配 ＋ `/entities` 与实体页 ＋ 组织两格独立表与即时推送（结论页）

> 施工日 2026-12-08；当日验收通过并合入 `main`；push 冻结。
> 「现在该怎么做」以 [doc/109](../../109-记忆独立产品与模型配置.md)（§9.1、§11、§12.5）与代码为准；本页只提炼这次做了什么、怎么验的。原始施工包冻结在 [build.md](build.md)。

## 问题

第二包跑通了 `tm` 独立服务，但还卡在四处：
1. **载体只支持 PG 单库**：向量臂只有 `PGVectorIndex`，词面臂是写死的 `pg_search` SQL，可见性谓词是 SQL 片段——切不到 Milvus／ES；
2. **组织级两格改了不推给 tm**：真源还嵌在 `tenant_settings.config` 的 JSON 里，保存运行时配置路径没挂推送，改已有组织格等于不生效；
3. **mem0 协议缺三个端点**：`GET /entities`、`DELETE /entities/{type}/{id}`、`POST /generate-instructions` 零实现，控制台也没有实体页；
4. **旧 Milvus SDK v2.4.2 缺 BM25 函数**：必须升级客户端且不得弄坏对话检索的 hybrid 链路。

## 完成线（施工包 §12 五条）→ 结果

| # | 完成线 | 结果 |
|---|---|---|
| 1 | 第二包 mem0 验收在**四种装配**（`pg`／`pg-milvus`／`es-milvus`／`milvus`）下各绿一遍 | ✅ 四装配全绿：`pg` 81/0、`pg-milvus` 81/0、`es-milvus` 85/0、`milvus` 85/0（③④含 M6 写入与 tombstone `as_of`）；向量臂＋换模型补算 ② 25/0 / ③ 26/0 / ④ 26/0；`kill -9` 崩溃恢复 13/0（自然等 2 分钟租约过期接管，`claim_epoch` 1→2） |
| 2 | 换客户端后对话检索 hybrid 活体仍绿 | ✅ 全仓统一迁 `milvus/client/v2 v2.6.5`（旧 SDK 物理移除）；`go test ./internal/dialogue` 绿、`check-package-boundaries.sh` 绿；顺带校准 `dialogue_hybrid_live.sh` 场景 4 断言与 `expected.json` 用例 84 |
| 3 | 三个 mem0 端点与真 mem0 实采逐字一致，控制台实体页可用 | ✅ 真 mem0ai 2.2.1 实采 14 条并入 `expected_mem0.json`（25→39 条）；单测＋T1 四装配全绿；真浏览器走查控制台实体页增删与配置页 `carrier` 显示通过 |
| 4 | 组织两格落表：迁移幂等、读写换表、改一格 → tm 副本立刻变、对账不再解析 JSON | ✅ `org_model_slot_settings` 表＋幂等搬家＋保存后即时推挂点；活体 `tm_pack3_org_slot_live.sh` 23/0（改前→v1→v2→改回 v1→batch/reconcile 不重复→null 软删） |
| 5 | 装配①既有行为零变化 ＋ otel 升级后 APMPlus 真导出 | ✅ M1/M2 对照测试、PG 向量活体 28/0、宿主 `runengine` 全量＋子仓全量、`assert_contract.py` 792/0/2；真 APMPlus（`apmplus-cn-beijing.volces.com:4317`）`otlploggrpc v0.14.0` 与 `otlpmetricgrpc v1.40.0` `ForceFlush` 均 `err=nil` 且 0 错误 |

## 关键取舍与动了什么

- **客户端选型（选项 A）**：宿主 `internal/dialogue`、`cmd/tako-dialogue-eval` 与子仓 `yk-tako-mem` 统一升至 `github.com/milvus-io/milvus/client/v2 v2.6.5`，旧 `milvus-sdk-go/v2` 物理移除；otel 整族对齐（log v0.14.0 / metric v1.40.0）。
- **装配④词面独立共享 collection `memory_lexical`**：避免与 doc/109 §9.3.1「离开 active 物理删向量」及 D6「`as_of` 索引侧过滤需留 tombstone」冲突（全部署共享 1 槽，Zilliz 5 槽预算内语义干净）。
- **子仓 `third_party/yk-tako-mem`**：`memory/{memory_visibility.go,memory_lexical*.go,memory_vector_milvus.go}`、`modelconfig/store.go`（`OrgModelSlotSetting`）、`tm/{config.go,kernel.go,consoleapi.go,mem0_entities.go,openapi.go,server.go,otelx_live_test.go}`、`cmd/tm/main.go`、`console/src/App.vue`（「实体」tab）。
- **宿主 `yk-tako-eino`**：`internal/dialogue/dialogue_milvus.go`、`cmd/tako-dialogue-eval/main.go`、`internal/runengine/org_model_slot.go`（及 `product_api.go`/`modelconfig_host.go`/`memory_vector_host.go`/`tmpush.go`/`pgstore.go`/`durable_store.go`）、验收脚本 `scripts/acceptance/{expected_mem0.json,tm_pack2_live.sh,memory_vector_milvus_live.sh,tm_pack3_org_slot_live.sh,tm_pack3_lexical_crash_live.sh,expected.json,dialogue_hybrid_live.sh}`。

## 活体驱动修复的 4 个真 bug（全部已回补快闸）

1. **共用 PG `tm` schema 时无 `LexicalWriter` 消费者吞掉 `lexical_*` 任务**（T1 `es-milvus` 抓出）：`memory/memory_queue.go` 增加 `claimableJobKindClause()`；快闸 `TestConsumerWithoutLexicalWriterSkipsLexicalJobs`，并立横切契约进 `doc/16 §2c`。
2. **`reembedTargets` 仍写死查 PG `memory_vec_*` 表**（T1 排查抓出）：`memory/memory_vector_jobs.go` 改走 `s.deps.Index.Missing`；快闸 `TestReembedTargetsUsesIndexMissing`。
3. **`tm` 中 `owner`/`admin` 带 `Scope="tenant"` 致跳过向量路与补算**（T2/T4 `pg-milvus` 抓出）：`memory/memory_deps.go` 新增 `callerIDs(ctx)` 保留 `v.UserID`；快闸 `TestOwnerTenantScopeStillRunsVectorAndReembed`。
4. **`consoleStatic` 对 `/assets/*` 返回 404 致控制台白屏**（T5 真浏览器抓出）：`tm/server.go` 放行 `/assets/*` 并用 `path.Clean` 防目录穿越；快闸 `TestConsoleStaticServesAssetsAndBlocksTraversal`。

## 验收与变异验证

- 变异验证 4/4（可见性谓词渲染／缺向量计数／组织格推送挂点／Milvus 空间上限拒绝）均打红且还原后 SHA 一致。
- 全部修复后全量重跑：子仓 `go build`/`go vet`/`go test -count=1 ./...` 全 0；宿主 `go build`/`go vet`/`go test ./internal/dialogue`（24.98s）/`go test ./internal/runengine`（175.61s）全 0；`web`＋`console` typecheck/build 全 0；`assert_contract.py`（hybrid 干净库）**PASS 792 / FAIL 0 / SKIP 2**；`check-master-plan.sh`、`check-expected.sh`、`check-package-boundaries.sh` 全 0。

## 关联真源

[doc/109](../../109-记忆独立产品与模型配置.md)（§9.1、§11、§12.5、§13）、[doc/40 §4.2j](../../40-响应信封统一.md)（无新增业务码）、[doc/16](../../16-能力复刻总规划.md)（6b 行、§2c）、[doc/README.md](../../README.md)、[doc/110 §5](../../110-记忆线施工路线图.md)。
