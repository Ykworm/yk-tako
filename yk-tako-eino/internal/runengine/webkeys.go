// 本文件：网络工具密钥的解析结果与解析口（密钥真源是 internal/tenant 的 tenant_web_tools 表）。
//
// 这三样留内核：web_search / web_fetch / worker / internal/flow 都按这个形状拿密钥。
// 真正的两层解析（租户配置 > env DEEPSEEK_WEB_API_KEY）在域里，经 ResolveWebToolKeyAt 注入；
// `(*Store).ResolveWebToolKey` 的签名不变，所以 internal/flow 与 worker 零改动。
package runengine

import "context"

// webToolKey 是一次网络工具密钥解析的结果。
//
// Key 非空 = 新两层（租户配置 / DEEPSEEK_WEB_API_KEY）有 key——**厂商不再绑当前 LLM**，
// 直接走 deepseek 搜索/抓取。Key 空 = 新两层都没有，调用方走旧行为层
// （厂商 == deepseek 且进程 DEEPSEEK_API_KEY 非空），行为与今天逐字节一致。
type webToolKey struct {
	Key string
	// BaseURL 是租户配置的自定义地址（只随租户层命中而来）。空 = 用既有 env/默认地址。
	BaseURL string
	// Source 记命中哪一层（观测用）：tenant / env-web / ""。
	Source string
}

// webKeyResolver 是工具侧拿网络工具密钥的口（普通 run 从租户配置解析；
// Flow 出站代理由路由解析后把结果带进来，两边同一条链）。
type webKeyResolver func(ctx context.Context) (webToolKey, error)

// ResolveWebToolKey 按 D3 顺序解析网络工具密钥：租户配置 > env DEEPSEEK_WEB_API_KEY。
// 两层都没有 → Key 空（不是错误——调用方落旧行为层）。
//
// 解析本身在租户域（它读 tenant_web_tools）；没装配域时回空 key——与「两层都没有」同形，
// 调用方落旧行为层。
func (s *Store) ResolveWebToolKey(ctx context.Context, tenantID string) (webToolKey, error) {
	if ResolveWebToolKeyAt == nil {
		return webToolKey{}, nil
	}
	return ResolveWebToolKeyAt(ctx, tenantID)
}

// storeWebKeyResolver 给工具装配用：从 ctx 的 dataScope 取租户，走 D3 解析链。
func storeWebKeyResolver(s *Store) webKeyResolver {
	return func(ctx context.Context) (webToolKey, error) {
		return s.ResolveWebToolKey(ctx, scopeFrom(ctx).TenantID)
	}
}
