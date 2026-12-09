# 模型供应商页 · 目录 v2 ＋ 租户供应商 ＋ 三格级联与档位 ＋ 网络工具解耦（结论页）

> 施工日 2026-12-09；当日验收并提交（分支 `feat/111-provider-page`：子仓 `c76d1fc`，宿主 `3162dc2`/`747405b`/`f3e75ed`）；push 冻结。
> 「现在该怎么做」以 [doc/111](../../111-模型供应商目录与页面配置.md) 与代码为准；本页只提炼这次做了什么、怎么验的。原始施工包冻结在 [build.md](build.md)。

## 问题

切换 LLM 要改 `.env` ＋ 重启引擎，且 `web_search`/`web_fetch` 写死「当前模型厂商必须是 deepseek」——切成 GLM 套餐后搜索退化、抓取报错；验收脚本全仓写死 `DEEPSEEK_API_KEY`，换厂商测试起不来。三格靠手填 ref，没有目录、没有元数据、没有思考档位。

## 完成线（施工包 §12 五条）→ 结果

| # | 完成线 | 结果 |
|---|---|---|
| 1 | 页面可配：供应商页填 key 启用；三格级联保存后生效视图与 tm 副本行一致；网络工具块配 DeepSeek key | ✅ 设置页「模型供应商」目录卡片流＋网络工具块＋级联三下拉；契约 118–121 绿；活体段 1 绿 |
| 2 | 分家实证：LLM 走方舟 Agent Plan（或 MiMo）真 run，同一引擎搜索抓取仍 deepseek | ✅ `provider_page_live.sh`：方舟 19/19、MiMo Token Plan 18/18（主 Agent 各独立复跑一遍同绿）；调用日志 `厂商/ref\|low\|成功`，`web_search`/`web_fetch` 来源均 deepseek |
| 3 | 档位三段一致：目录定义 → 落库/推送 → 请求体 patch（两协议） | ✅ openai `reasoning_effort`（＋ExtraFields）／anthropic `thinking` union；`model_reasoning_test.go` 抓包断言线上字节；方舟真 run 调用日志带 low |
| 4 | 零破坏：回归清单全绿，deepseek 默认档零变化 | ✅ 全量 `assert_contract.py` 三轮（deepseek／方舟／MiMo）均 **775/0/7**（跳过均为模式门）；tm_pack2 81/0、tm_pack3_org_slot 23/0；无租户配置时 web_search 逐字节旧行为有单测钉死 |
| 5 | 底座可切：`TAKO_MODEL` 指任一有 key 厂商自动取对 key | ✅ `key_env_name` 映射 python×2＋bash×7（`mimo*` 前缀含两条目）；三方对账 7 例一致 |

## 关键取舍与动了什么

- **档位 patch 用显式 JSON 不引 CEL**（D1）；P1 探针证明 eino-ext 有正规入口（openai `ChatModelConfig.ReasoningEffort` string 透传、claude `ThinkingConfig` union），施工包 §10 的 extra-body 例外未动用。
- **密钥解析链**：槽位 key > 租户供应商 key（`tenant_providers`，seal2＋keyFP）> 实例 env > `121008`；子仓 `modelconfig` 加 `TenantProviderSource` 端口，Effective 计算时物化，`providerId` 必须等于 ref 厂商前缀（防 org key 被指向别家 baseURL）。
- **网络工具三层**：租户 `tenant_web_tools` > env `DEEPSEEK_WEB_API_KEY` > 旧行为层（厂商闸＋`DEEPSEEK_API_KEY`）——新两层不绑厂商，旧层逐字节保留（§8.1 回归与既有单测钉死；这是施工期登记的两处执行层读法之一，另一处是用例 112 ref 参数化 `{modelRef}`）。
- **D4 兼容**：`ref` 仍是 `厂商/模型` 正典，`providerId`/`reasoningLevel` 为可选键；tm 推送体与副本表加 `reasoning_level`（空串键整个缺席，旧 tm 收到的字节不变）。
- **MiMo Token Plan 转正**：用户的 MiMo key 是 Token Plan 套餐（`tp-` 前缀），标准版端点 401 是**端点走错**不是 key 无效——新增 `mimo-tokenplan` 条目（`token-plan-cn.xiaomimimo.com/v1`，四档 `none/low/medium/high` 端点 400 报错自证词表），实测 `verified:true`；标准版 `mimo` 仍 `verified:false` 待标准 key。`MIMO_API_KEY` 被两条目共享，siblings 防串有专项测试。
- **动的主要面**：宿主 `internal/config/{provider-catalog.json v2,catalog.go,model.go,resolve.go,modelregistry.go}`、`internal/runengine/{tenant_providers{,_api}.go,tenant_webtools{,_api}.go}`＋websearch/webfetch/flow 网络工具链、`model_slots_api.go`/`org_model_slot.go`/`tmpush.go`；子仓 `modelconfig/`、`tm/`、`calllog/`；前端 `providerCatalog.ts`、`ModelSlotCard.vue` 级联、`Configure.vue` 供应商页；验收底座 12 文件＋`provider_page_live.sh`；契约 118–121 新增、111/112/115 扩展；业务码 121010–121012；文档 doc/111 新建＋doc/109/22/57/40/16/README/19v6-04 同批。

## 活体驱动修复的 5 个真 bug（全部回补快闸）

1. GORM 新列 NULL 扫描（改 `not null default ''`）；
2. web-tools 路由漏注册（curl 404 抓出）；
3. tm 推送测试并发到达顺序（按内容归组断言）；
4. `runtimeSlotView` 键序与用户级不一致（重排）；
5. **换供应商撞 121005 误伤**——旧格无自己的 key 时「保留旧密钥」是无的放矢，前端 `buildSlotWrite` 加 `hadKey` 规则（无 key 显式送空串；有 key 保持缺席＝保留），web 测试 24 条绿。

## 验收

- 快闸：宿主 `go test ./internal/runengine`（195s）与子仓 `go test -count=1 ./...`、`go test -count=1 ./internal/config` 全绿；前端 typecheck/build/24 测试绿；check-expected/master-plan/doc-layout/package-boundaries 4/4 绿（主 Agent 全部独立重跑）。
- 活体：`provider_page_live.sh` 方舟 19/19、MiMo 18/18（主 Agent 自建隔离环境各复跑一遍）；全量断言器三轮 775/0/7；变异验证 4 处（档位不进解析／解析顺序调换／抽掉租户供应商层／推送体去档位键）全部打红还原、shasum 一致。
- 探针：P1 档位透传（抓包字节）、P2 密钥名钉点清单、P3 厂商连通（DeepSeek/方舟/MiMo Token Plan 实测，MiMo 标准版 401 实录）、P4 目录消费方——施工期记录随 tmp 清理，结论已进 doc/111 §3 与本页。

## 未做项（补测清单在 doc/111 §11.3）

GLM 官方套餐、OpenCode、标准版 mimo：代码与目录条目就位、`verified:false`，key 到位按清单逐条补测翻绿。第四包 LLM 网关（虚拟 key）另立施工包。

## 关联真源

[doc/111](../../111-模型供应商目录与页面配置.md)（方案真源）、[doc/109](../../109-记忆独立产品与模型配置.md) §5（模型配置）、[doc/40](../../40-响应信封统一.md) §4.2h（业务码）、[19v6-04](../../19-v6/19v6-04-验收-curl.md)（用例 111–121）、`scripts/acceptance/expected.json`（机器真源）。
