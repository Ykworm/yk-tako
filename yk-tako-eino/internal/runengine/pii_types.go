// pii_types.go 是 PII 脱敏的类型与常量（实现在 internal/sandbox）。
// dialogue / 契约快闸经本包引用这些名字，类型不能跟着实现搬进域包
// （内核不 import 域；域 → 内核用导出符号）。
package runengine

// PIIKind 是命中项的类别。密钥类整条拒收（不入记忆），证件类打码后可用。
type PIIKind string

const (
	PIIAPIKey PIIKind = "api_key" // 各类 API Key / token
	PIISecret PIIKind = "secret"  // 密码类（赋值形式里带 password/passwd 的）
	PIIIDCard PIIKind = "id_card" // 身份证号
	PIIPhone  PIIKind = "phone"   // 手机号
	PIIEmail  PIIKind = "email"   // 邮箱
	PIICard   PIIKind = "bank_card"
)

// PIIHit 是一处命中：kind + 原文区间 [Start, End)。
type PIIHit struct {
	Kind  PIIKind `json:"kind"`
	Start int     `json:"start"`
	End   int     `json:"end"`
}

// IsSecretKind 报「这类命中整条拒收」（记忆线用）：密钥类不进记忆库，证件类可打码后进。
func (k PIIKind) IsSecretKind() bool {
	return k == PIIAPIKey || k == PIISecret
}
