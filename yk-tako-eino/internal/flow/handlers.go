package flow

// handlers.go — flow 族的 HTTP 与装配面（拆包第 1 拆）：原 runengine.Server 上的
// 15 个 flow 方法改挂到 Handlers。接收者变量名保持 s，方法体与拆包前逐字相同，
// 只有「调 core Store 方法」的位置改走 s.core。

import (
	"yk-tako-eino/internal/runengine"
)

// Handlers 持 flow HTTP 面与规划装配的依赖：
//   - store：flow 持久化（本包 Store）；
//   - core：core Store（RuntimeConfigRecord/ResolveRunAgent/TeamInstructionsFor 等）；
//   - runtime：Flow v2 调度与进程监督运行时（原 Server.flowRuntime，app 直装）；
//   - models：租户模型口（原 worker.models，AssembleFlowPlanningRun 用）。
type Handlers struct {
	store   *Store
	core    *runengine.Store
	runtime FlowRuntime
	models  *runengine.TenantModels
}

// NewHandlers 组合根装配（cmd/yktako main）：store 来自 NewStore，runtime 来自
// assembleFlowRuntime，models 与 worker 用的是同一个租户模型口。
func NewHandlers(store *Store, core *runengine.Store, runtime FlowRuntime, models *runengine.TenantModels) *Handlers {
	return &Handlers{store: store, core: core, runtime: runtime, models: models}
}
