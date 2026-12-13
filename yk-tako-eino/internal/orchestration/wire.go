// Package orchestration 是编排域（方案 L2）。第 13 步包内接收者已挪到 runengine 的
// Orchestration / OrchStore；26 个生产文件的跨包迁出尚未完成——见 README。
//
// 本文件是包占位：组合根装配在 internal/app/orchestration.go（WireOrchestration），
// 不在这里收 *runengine.Store（域包 go/types 边界扫描禁止该类型出现在签名里）。
// 文件迁出后，路由注册口与消费侧接口实现进本包，Wire 改由本包工厂 + app 适配。
package orchestration

// Domain 是方案 L2 域名（勿与 internal/flow 混淆）。
const Domain = "orchestration"
