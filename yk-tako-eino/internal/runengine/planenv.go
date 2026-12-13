package runengine

import "context"

// NewPlanEnv 造创建服务的模型校验闭包（跨包用；域不能写未导出字段 resolveModel）。
func NewPlanEnv(resolve func(ctx context.Context, ref string) error) PlanEnv {
	return PlanEnv{resolveModel: resolve}
}

// ResolveModel 跑模型 ref 校验；nil 闭包 = 跳过。
func (e PlanEnv) ResolveModel(ctx context.Context, ref string) error {
	if e.resolveModel == nil {
		return nil
	}
	return e.resolveModel(ctx, ref)
}
