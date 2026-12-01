# 2026-11-30 · doc/104 批次 1：Dialogue 迁出

> 性质：留档（施工记录索引）。现行真源：[doc/104](../../104-Go项目结构重构.md)、[doc/53](../../53-模块地图.md)；验收细节：[evidence/验收记录.md](evidence/验收记录.md)；施工包原样：[build.md](build.md)。
> 说明：原始活体日志与基线字节（tmp/104-dialogue/evidence/）已随 tmp 清理未保留；关键数字（退出码、总账、契约 PASS/FAIL、逐字节对质结论）以验收记录为准。

## 问题

`internal/runengine` 单包平铺 299 个 Go 文件，对话检索、记忆、Flow、编排与主循环共享 `Store`/`Server` 两个大类型，未导出函数同包全局可达——改对话检索的人无法只读对话文件就判断影响面。doc/104 批次 1 把**对话检索**迁出为编译器可检查的独立包，并建立后续各批复用的 `app`（组合根）、`httpapi`（信封）、召回组合器与跨域事务端口。

## 完成线（14/14 全勾）

`internal/dialogue` 存在且 runengine 无 `dialogue_*.go`；`httpapi` 只有信封；`app` 注入召回组合器／事务端口／五个路由处理函数；cmd 一组迁移 hooks 四入口共用、缺项在拨号前拒绝；六端点与施工前逐字节一致；`runengine` 生产不 import dialogue；包边界机器检查（go list 允许列表 + go/types 扫生产与测试）；`NewWorker` 清单零 diff；`expected.json`/`19v6-04` 零 diff；测试无新增红；8/8 活体 EXIT=0；证据齐；无 common/双 Store/双路由/build tag。

## 动了什么

- **纯移动**：14 个生产文件 `git mv` 进 `internal/dialogue/`，方法从 `*Store`/`*Server` 挪到 `DialogueStore`/`Handlers`。
- **新包**：`internal/app`（OpenStore 校验+组合、ComposeDialogue、WireDialogueHTTP、MigrationHooks）、`internal/httpapi`（信封写入）。
- **接缝**：runengine 的事务端口接口（未注入报错）、`recall_composer.go` 薄组合器、`recall_scope.go`/`http_dialogue.go` 薄导出、`NewServer` 容忍 nil worker、pgstore 三段迁移 hooks、`WithStartupDDLLock`/`MigrateSchema` 薄包装；cmd 四入口组 hooks。
- **机器检查**：`scripts/check-package-boundaries.sh` + `check-dialogue-boundary-types.go`。
- **验收资产**：`dialogue_hybrid_workspace_lifecycle_live.sh` 入库；验收断言新增「▲ 争议」色（`disputed()`：误报/设计内行为不判红）。
- **有意的行为修正（1 处）**：`indexDialogueBatch` 反查排除已软删会话的 run——级联删除后索引自愈会把已删项目重新索引、抵消 delete outbox 的收敛（既有竞态，lifecycle 两轮实证）；回归测试 `TestDialogueIndexerSkipsDeletedSessionRuns`。
- **测试边界**：dialogue 测试自持 `*gorm.DB`（不持有 `*runengine.Store`）；两个集成测试迁 `app_test` 真实 HTTP 驱动；runengine 测试夹具回归 `_test.go`（生产文件 `store_fixture.go` 删除）。

## 验收

完成线 14/14；8/8 活体 EXIT=0（含新增 lifecycle 的 ES/Milvus delete/move 三侧收敛实证）；契约矩阵 681 过/1 模式互斥失败（用例 86，已实证非回归）；六端点与施工前逐字节一致；`go test ./...` 无新增红（两个既有基线红：记忆域、Flow 域，按非目标未修）；`spotcheck.sh` 37/0；`check-package-boundaries.sh` 与 `check-expected.sh` 绿。用户 2026-11-30 验收。

## 关联真源

[doc/104](../../104-Go项目结构重构.md)（方案与批次 2–4 完成线）、[doc/53](../../53-模块地图.md)（批次 1 后的包地图）、[doc/84](../../84-历史对话混合检索方案.md)（检索机制）、[doc/29](../../29-长期记忆.md)（线二召回）、[doc/101](../../101-对话检索诊断页.md)（诊断契约）。
