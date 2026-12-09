# 109 第四包 · LLM 网关（虚拟 key 分发＋代配＋用量对账）（结论页）

> 施工日 2026-12-09；当日验收并提交（分支 `feat/109-tm-pack4`：宿主 `ef7c2b4`/`4dbff8f`/`71ec04e`；**子仓零改动**——tm 透传是设计目标并实证）；push 冻结。
> 「现在该怎么做」以 [doc/112](../../112-LLM网关与虚拟key.md) 与代码为准；本页只提炼这次做了什么、怎么验的。原始施工包冻结在 [build.md](build.md)。

## 问题

组织买了厂商真实 key 要发给成员用：没有网关时，要么真实 key 全组织共用（谁用了多少、哪把超预算没地方看），要么成员各自填 key（组织买的 key 发不下去）。doc/109 §5.11 用户原话：「这个也是因为有类似LLM lite这样的带key 管理功能的LLM网关的作用，这个我们要接入」。网关解决 **key 的分发**：真实 key 只在网关侧一份，成员各发一把虚拟 key（VK），可限额度、可禁用、按 key 记用量。

## 选型（施工包阶段 0，两个硬指标定生死）

**Bifrost v2.9.0 过，不评 Portkey**（顺序是 2026-12-06 用户定的：先 Bifrost 后 Portkey，LiteLLM 不进默认顺序）：

- **VK 能当普通 `Authorization: Bearer`**（`POST /v1/chat/completions` 带 `Bearer sk-bf-…` → 200）——引擎客户端零改动，格子里 apiKey 填 VK 即可；
- **per-VK 用量拉得到**（`/api/logs?virtual_key_id=` 列表行带 token_usage 细分＋cost＋metadata 归因）。

实测形状（探针 P1–P6，留档时随 tmp 清理，结论在 doc/112 §3/§4）：管理头 `X-Bifrost-Setup-Token`；授权三层 deny-by-default（provider/allowed_models/key_ids）；预算 `{max_limit 美元, reset_duration}`（改预算＝换预算行、用量归零重计）；超限 **HTTP 402 `budget_exceeded`**；禁用 403；`reasoning_effort` 经网关透传不吞（bogus 422 网关词表校验）；metadata 传播到每条请求日志。

## 完成线（doc/109 §11 第四包 0–4＋本包第 5 条）→ 结果

| # | 完成线 | 结果 |
|---|---|---|
| 0 | 探针先行，接口形状开工前实测留档 | ✅ P1–P6 实录；两个硬指标绿灯 |
| 1 | 管理员控制台代配三格：成员端什么都不填，run 与记忆抽取走通，用网关地址＋VK | ✅ `gateway_live.sh` 场 1：代配 agent＋memory.extract（档位 low、baseUrl=网关/v1）→ 成员零操作真 run complete → 调用日志 `key_fp=VK 指纹` → tm 副本行 `base_url=…/v1` → 抽取场同链路 |
| 2 | 网关里把 key 额度调低到不够一次：下一次调用被拒，「模型调用」页看得到原因 | ✅ 场 2：改额度 0.000001 → run terminal=error → `model_call_logs.error_code=http_402`（tm 控制台同一链路可见） |
| 3 | 控制台里的花费和网关自己记的对得上 | ✅ 场 3：网关 per-VK（87639 tok/$0.0045/17 调用）vs 本地 per-key_fp（32649 tok/5 调用）并排，差值＝缓存/重试/抽取调用，页面有解释文案 |
| 4 | 开／改／禁 key、超限返回、按 key 拉用量的接口形状实测记录 | ✅ P3/P4/P5 |
| 5 | 零破坏 | ✅ §8 回归全绿；契约用例 122 入库（123 declared_not_asserted）；全量断言器 786/1/7（唯一红 84 是多 hybrid 引擎互抢的既有环境问题，清残骸单跑绿，与上包同型） |

## 关键取舍与动了什么

- **代配格走「ref 目录正典＋自定义 baseUrl」形态**（D4）：复用 doc/111 的写径/推送/级联/档位全链路，不发明「网关厂商」假目录条目。
- **两处实踩的机制修正**（探针/活体推翻机制描述，目标不变）：①代配格 baseUrl 必须指**网关根＋`/v1`**（管理面在根、chat 在 /v1，写根 405）；②**catalogRef**——D4 格子经 `BuildSlotEnv` 走自定义 token（u<hash>）解析拿不到目录条目，`Reasoning` 为 nil、档位经网关丢失（活体场 1 实踩）；修法：`Build`/`GetFor` 加 `catalogRef`（格子的正典 ref），自定义 token 解析且 `Reasoning==nil` 时按它补目录元数据（连带 vision/窗口），直连槽位零影响（`catalog_ref_test.go` 钉线上字节）。
- **VK 不落第二份明文**：`tenant_gateway_keys` 只存 vk_id/keyFP/额度/状态，VK 明文只在创建响应出现一次、直接封进成员格子；ensureGatewayVK 按 name 查重/复用/rotate（并发主键冲突即闸）。
- **真实 key 登记走 Bifrost UI/API**（D1，我们不做 provider 登记页）；**对账展示在宿主设置页**（D2，管理凭证在 tako 侧）；embedding 格可代配、页面明示「换地址＝向量重算」（D3，`SpaceID` 含 baseURL）。
- **R8 补既有缺口**：`deleteMemberModelSlot` 此前不推 tm 软删（代配清空不同步），与 `deleteMyModelSlot` 同一条 `TmPushUserSlotDeleted`，带回归。
- **R10 dev.sh 一键起 Bifrost**（用户拍「加」）：默认起、`TAKO_DEV_BIFROST=0` 关、`BIFROST_PORT` 换端口；token 脚本生成落 `tmp/dev/bifrost-setup-token`（0600，重启不变）；`-app-dir` 仓内隔离不抢用户实例的数据目录；端口被占**复用不杀**、stop 只收自己起的（`bifrost_started` 闸门）；缺 npx 优雅跳过。
- **动的面**：宿主 `internal/runengine/{tenant_gateway{,_api}.go,tenant_gateway_keys{,_api}.go,gateway_client.go}`＋`model_slots_api.go`（R8）＋`auth.go`（121013–121016）＋`server.go` 路由＋迁移登记；`internal/config/{modelregistry.go,resolve.go}`（catalogRef）＋`cmd/yktako/main.go` 适配；前端 `Configure.vue` 网关块＋`ModelSlotDialog.vue` 网关代配模式＋`configureApi.ts`；`scripts/dev.sh`、`scripts/acceptance/{gateway_live.sh,flow_v2_fake_model.py 多 key,expected.json}`；文档 doc/112 新建＋doc/109/16/README/40/19v6-04/根 README/acceptance README 同批。**子仓零改动**（`tm/kernel.go` 对 baseURL/key 原样透传，实证）。

## 验收

- 快闸：宿主 `go test ./internal/runengine`（200s）＋`internal/config` 绿、`tenant_gateway_test.go` 7 测试＋`catalog_ref_test.go`；前端 typecheck/build 绿；四个检查脚本 4/4（主 Agent 全部独立重跑）。
- 活体：`gateway_live.sh` 场 0–3 **25/25**（开发模型与主 Agent 各自独立环境各跑一遍）；dev.sh 复用/自起两循环（主 Agent 实证：复用实例 stop 后 health 仍 200 不误杀；自起 8082 stop 全释放；token 0600）。
- 变异验证 4 处（VK 查重去掉→红、写格不走 /v1→红、对账 join 换键→红、R8 软删去掉→红）全部还原 shasum 一致。

## 未做项

GLM/OpenCode 经网关（无 key）；anthropic 协议经网关 v1 未覆盖（代配只走 openai 兼容入口）；Bifrost Postgres/高可用（运维事，P7 有结论）；对账差值分项归因此后按需；**既存潜在 bug 登记**：durable/SQLite 形态 modelconfig 查询生成 `public.` 前缀（生产 durable 模型格查询同病、无测试覆盖），建议单独立项（doc/112 §8）。

## 关联真源

[doc/112](../../112-LLM网关与虚拟key.md)（方案真源）、[doc/109](../../109-记忆独立产品与模型配置.md) §5.11/§7.6/§11/§14、[doc/111](../../111-模型供应商目录与页面配置.md)（复用的链路）、[doc/40](../../40-响应信封统一.md) §4.2h（业务码）、[19v6-04](../../19-v6/19v6-04-验收-curl.md) 用例 122、`scripts/acceptance/expected.json`。
