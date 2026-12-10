# doc/ 文档索引

> 性质：**索引**，不是方案。本文只回答「这篇文档是什么、能不能照着施工、代码在哪、被谁取代」。
> 此前核对：2026-12-08（**记忆独立产品第三包落地验收并合入 main——其余三种载体装配＋`/entities` 与实体页＋组织两格独立表与即时推送＋全仓统一 `milvus/client/v2 v2.6.5`**：[doc/109](109-记忆独立产品与模型配置.md) §9.1／§11／§12.5，分支 `feat/109-tm-pack3` 合入 `main`，push 冻结；施工留档 `doc/log/2026-12-08-109-第三包/`；与 [doc/16](16-能力复刻总规划.md) 同批更新）：`TM_CARRIER` 四装配切换（`pg`/`pg-milvus`/`es-milvus`/`milvus`，装配④词面独立共享 collection `memory_lexical`）、结构化可见性谓词＋词面接口＋ES/Milvus 词面与 M6 同步、`expected_mem0.json` 25→39 条（含 P5 14 条实体端点）＋控制台实体页（真浏览器走查并修 `consoleStatic` `/assets/*`）、`org_model_slot_settings` 独立表＋保存后即时推、对话检索与子仓统一迁 `milvus/client/v2 v2.6.5`＋otel 对齐后真 APMPlus 导出验证通过；活体 T1–T7 与 `assert_contract.py`（792/0/2）全绿，驱动修复 4 个真 bug 并回补快闸。下行保留 2026-12-08（第二包验收）基线：
> 最后核对：2026-12-09（**109 第四包 LLM 网关已落地并验收提交——Bifrost 选型过＋租户网关连接＋代配开 VK＋用量对账＋拒绝可见性＋R8 缺口补全**：新增 [doc/112](112-LLM网关与虚拟key.md)；分支 `feat/109-tm-pack4`（宿主 `ef7c2b4`/`4dbff8f`/`71ec04e`，子仓零改动，push 冻结）；施工留档在 [doc/log/2026-12-09-109-第四包](log/2026-12-09-109-第四包/README.md)；doc/109 四包全部落地、状态翻 ✅。**与 [doc/16](16-能力复刻总规划.md) 同批更新**：能力表 6b 行翻第四包、§2c 新增「虚拟 key 只在网关侧」。要点：Bifrost v2.9.0 探针两硬指标绿灯（VK 当普通 Bearer、per-VK 用量 `/api/logs?virtual_key_id=` 拉得到，不评 Portkey）；`tenant_gateway`（seal2 管理凭证，PUT 连通校验不过 121014 不落库）＋`tenant_gateway_keys`（VK 明文只进成员格子，不存第二份）；代配＝按 name 查重/复用/rotate＋复用 doc/111 写径（ref 正典＋baseUrl 网关/v1＋apiKey=VK）＋推 tm，成员零操作；对账＝网关 per-VK tokens/cost vs 本地 per-key_fp tokens 并排；预算拒绝 402→`model_call_logs` http_402 错误行（tm「模型调用」页可见）；R8＝代配清空推 tm 软删。业务码 121013–121016（doc/40 §4.2h）；契约用例 122；活体 `gateway_live.sh` 场 0–3 全绿（25/25：代配闭环/预算拒绝/对账）。施工期实踩修正两处机制：代配格 baseUrl 指 /v1、自定义 token 解析按正典 ref 补目录元数据（catalogRef，doc/112 §4.4/§4.5）。下行保留 2026-12-09（模型供应商页验收）基线：
> 此前核对：2026-12-09（**模型供应商页已落地并验收提交——目录 v2 ＋ 租户供应商 ＋ 三格级联与思考档位 ＋ 网络工具与 LLM 厂商解耦 ＋ 验收底座参数化**：新增 [doc/111](111-模型供应商目录与页面配置.md)；分支 `feat/111-provider-page`（子仓 `c76d1fc`、宿主 `3162dc2`/`747405b`/`f3e75ed`，push 冻结）；施工留档在 [doc/log/2026-12-09-模型供应商页](log/2026-12-09-模型供应商页/README.md)。**与 [doc/16](16-能力复刻总规划.md) 同批更新**：能力表 6b 行增补、§2c 横切契约新增「网络工具 key 与 LLM 厂商解耦」。要点：目录 v2 带模型元数据与思考档位（DeepSeek／方舟 Agent Plan／MiMo Token Plan 三条目真 key 实测 `verified:true`——MiMo 系 2026-12-09 二判转正，`tp-` 前缀 Token Plan key 走 `token-plan-cn` 端点；标准版 `mimo` 与 GLM/OpenCode 条目按公开资料 `verified:false` 待 key 补测）；`tenant_providers` 表（seal2）让组织买的 key 成员免重复填，密钥解析链＝槽位 key > 租户供应商 key > 实例 env；三格与组织格带可选 `providerId`/`reasoningLevel`（业务码 121010–121012，doc/40 §4.2h），档位经目录 patch 渲染进请求体（openai `reasoning_effort`／anthropic `thinking`，P1 探针实证两客户端都有正规入口）；`tenant_web_tools` 表把 web_search/web_fetch 的 DeepSeek key 拆出 LLM 厂商——切套餐不再打断搜索抓取；验收底座按 `TAKO_MODEL` 厂商前缀自动取 key 变量。契约用例 111/115 扩展 + 新增 118–121（隔离引擎 curl 实跑全绿）。**已补测**：方舟/MiMo Token Plan 连通与活体 1/2（页面闭环与分家实证 19/19）、双厂商断言器 775/0/7；**仍待 key**：标准版 MiMo、GLM/OpenCode 实测——清单在 doc/111 §11.3。下行保留 2026-12-08（第三包验收）基线：
> 此前核对：2026-12-08（**记忆独立产品第二包落地并验收——tm 独立服务＋/platform 推送＋控制台**：[doc/109](109-记忆独立产品与模型配置.md) §12.4，分支 feat/109-tm-pack2 两仓各 4 commit（六主题）＋ merge `9f04b3f` 进 main，**用户已验收**；doc/109 头注改「第一、二包已落地」，能力表 6b 行翻全 ✅）：tm 侧 = mem0 协议端点（机器真源＝真 mem0ai 2.2.1 实采 25 条 `expected_mem0.json`＋采集器，七处偏差登记）、/platform 推送（1/5/30min 重试＋每小时对账）、表搬 `tm` schema、console 五页、换票端点（15 分钟短期票；契约用例 117；业务码 122001–122009 doc/40 §4.2j）、APMPlus 热换（端到端等真 AppKey）。**验收**：活体五场 68/0（`tm_pack2_live.sh` 入库）、宿主 193.8s、子仓全量、console build、变异 7 次。**当日修复四真产品 bug**（推送日志空主键、mem0 三端响应形状与实采不符、tm 信封键序违反 doc/40、对账快照 orgSlots 清空副本）并立横切契约「对账快照必须完整」（doc/16 §2c）。**同日拍板**：删 TAKO_MEMORY_MODEL、halfvec 维持不开、组织两格落独立表（迁移归第三包）。**push 双远端仍冻结**。下行保留 2026-12-08（向量臂收口）基线：
> 此前核对：2026-12-08（**记忆线第 3 步完成——向量臂四条缺口收口**：[doc/110](110-记忆线施工路线图.md) 第 3 节「第 3 步」——「向量臂收口」施工包已做完代码、机器验收与活体四场，**已 commit 并合回 main（子仓 `5fe2501`、分支 `7117dfa`、merge `9b953f4`；push 待用户）**，改动面为子仓 `third_party/yk-tako-mem/memory/` 向量相关文件加宿主 `internal/app/memory.go` 一处装配点）：**A 任务收口**（embed／reembed 补 `CompleteMemoryJob`，治永不收口烧钱）、**B 召回参数**（`Search` 包事务 + `SET LOCAL hnsw.ef_search=100`/`iterative_scan='strict_order'`，治前 50 只回 40 与 10% 档中位 0）、**C 写入即就绪**（写事务提交后同步批量算一次主人空间向量，失败异步兜底）、**D 缺向量诚实标注**（召回块按 600 rune 预算标注「有 N 条记忆还没算好向量」）。**活体**：题库 `129d1232` ingest 完立刻问**首跑 $5,850（无轮询）**、`memory_jobs` 无长期 running、靶库「前 50」无参数中位 40 → 带参数 50、超预算文案逐字相同、契约断言干净库 **PASS 754 / FAIL 0 / SKIP 5** 与上一轮基线一致。**四条缺口全修掉；能力表未翻**（doc/16 记忆行仍 ✅）。**doc/110 第 4 步合并已执行**（merge `9b953f4`）；**push 双远端待用户**。下行保留 2026-12-08 凌晨（第 2 步第三/四轮）基线：
> 此前核对：2026-12-08 凌晨（**记忆线第 2 步又走两轮**：[doc/110](110-记忆线施工路线图.md) 第 3 节「第 2 步」的「第三轮」「第四轮」——**merge 交回 LLM** 与**指向旧行的判据加固**——已在 `feat/109-tako-mem-pack1` 分支做完代码与机器验收（未 commit、未 push），改动面只有子仓 `third_party/yk-tako-mem/memory/memory_deal.go` 与 `memory_deal_merge_test.go`）：**merge 的一致性判断与合成全部交回模型、程序不再做任何词面校验**（裁决提示词换成「先逐点列出 → 合成一句 → 意思一致就原样照抄其中信息更全的那条」，pg_search tokenizer 那道词集校验整条删除；[doc/65](65-记忆两层方案.md) §4.7、写库准入与 §7.2 同批改写）；**裁决阶段提示词末尾追加「指向旧行的动作只许指向同一条事实的旧说法」四条硬判据 + merge「原样照抄」收紧**（治第三轮活体查出的两次 `replace` 误判——「正在考虑自己筹办一场慈善活动」被瑜伽 600 那条顶掉、「想了解更多可重复使用咖啡杯」被「已决定用 KeepCup／Hydro Flask」顶掉），共享提示词与去重分支一个字不动。**活体四场**：场景 A 达成、场景 B 判据 ①–⑤ 全部达成（19 行全 active、零条被取代、首跑就答 $5,850）**但这一场 15 轮裁决的动作全是 0（上一轮同题库出过 2 个动作），所以「零条被顶掉」不是硬判据挡出来的、硬判据在真实误判场景下的效果本轮无证据；本轮也没有任何场景覆盖「合法的改口 replace」**、场景 C 超预算文案逐字相同、场景 D `assert_contract.py` PASS 754 / FAIL 0 / SKIP 5；**宿主套件 `go test ./internal/runengine` 间歇性红（7 次里 3 次红，失败用例是 `TestFlowAcceptanceSelfProcessWaitsForExactRelease`——起子进程等放行窗口的 Flow v2 验收用例，与记忆无关）需单独立项查**。**能力表未翻**（doc/16 记忆行仍 ✅，两轮都是提示词与校验口径的替换，不是能力增减）。下行保留 2026-12-07（第 2 步：抽取输入分批 + 逐块裁决）基线：
> 此前核对：2026-12-07（**记忆线的第 2 步已施工**：[doc/110](110-记忆线施工路线图.md) 第 3 节「第 2 步」——**抽取输入分批 + 逐块裁决**——已在 `feat/109-tako-mem-pack1` 分支做完代码与机器验收（未 commit、未 push；**活体六项证据全部达成**——证据 1/3/5/6 为 2026-12-07 晚复跑确认，证据 2/4 是抽取输入分批那轮的实测、本轮未复跑；过程与仍待拍的一项见 [doc/110](110-记忆线施工路线图.md) 第 3 节「第 2 步」），内核改动全在子仓 `third_party/yk-tako-mem/memory/`）：旧的抽取三段流（抽 → 筛相关 → 裁决）退役，换成七步（对话按预算切段抽取、zy1 去重、读全量候选、候选切块、zy2 逐块裁决且 item 不消费、收尾补 insert、一个事务写库）；**输入侧不再截断**（每条消息 200 字、整场 8000 字两个闸都删了），预算只有一个数 `limit = 窗 × 占用率`（窗由新旗标 `-memory-window` 声明，默认 0 = 未声明 → 参考窗 65536；占用率 0.5 → 32768 token），太大只**拆**或**明确失败**、截断一律禁止；deal 一个函数两处用（新增动作词 `already_current`，第 5 步不许出 insert）；动作数上限从 20 条改成「item 数 × 块数」。doc/65 §4.7 已改写、§4.8 失败语义表已增删。**能力表未翻**（doc/16 记忆行仍 ✅，本次是机制替换不是能力增减）。下行保留 2026-12-07（证据时间新口径搬进 109 worktree）基线：
> 此前核对：2026-12-07（**记忆线的第 2 步已施工**：[doc/110](110-记忆线施工路线图.md) 第 3 节「第 1 步」的第 2 项——把 main 上做过的三项搬进 109 worktree——**已在 `feat/109-tako-mem-pack1` 分支做完（未 commit、未 push）**：①**证据时间新口径**（`memory_items` 加 `evidence_at` 列，三条写入路径落值，读侧 `fact_at = COALESCE(evidence_at, valid_from, created_at)`，排序键与召回注入块每行前缀同源、日期按 UTC 渲染，`GET /api/memory/items` 回 `evidenceAt`，`observedAt` 改名 `evidenceAt`（旧名回 400 `111002`），契约四处同批登记——19v6-04 与 `expected.json` 的**用例 116**）；②**术语改名**（抽取流程里的「条目」→「抽取结果 item」，提示词字面量与测试数据未动）；③**doc/109 §9.3.1**（记忆动作与向量维护，按第一包现状核对过）。**能力表未翻**（doc/16 记忆行仍 ✅，本次是口径替换不是能力增减）。下行保留 2026-12-06 深夜基线：
> 此前核对：2026-12-06 深夜（**记忆独立产品第一包已落地、待用户验收**：[doc/109](109-记忆独立产品与模型配置.md) 状态由「⬜ 未施工」改为「🔶 部分落地」——第一包（模型配置真源 + 内核抽离 + PG 单库向量 + 模型调用日志）已施工交卷：子仓 `third_party/yk-tako-mem` 三个包（`memory/`／`modelconfig/`／`calllog/`）、宿主 8 个模型配置端点与向量臂与调用日志、前端「我的模型」页与管理员代配、契约用例 111–115、业务码 121001–121009、活体脚本 5 个；**向量臂已活体验证通过**（`memory_vector_live.sh` 28/28 全绿；期间修掉一处隐形缺陷：SELECT 列名与结构体字段的 GORM 列名对不上，那一列被静默丢掉、向量路恒 0 条，已补 5 条回归测试并排查同族 48 处扫描点）；**收尾阶段另查出三条产品级缺口，都未修、等用户拍板**：①**向量任务永不收口**——`embed`／`reembed` 处理完后没有任何一处把 `status` 写 `done`（`CompleteMemoryJob` 生产无调用方），于是租约过期 → 对账器补投 → 重跑 → **反复调 embedding 接口烧钱**（已独立复现：8 条任务全卡 `running`，同一 job 被处理 2 次）；②**「前 50 名」实测只回 40 条**——pgvector 的 `hnsw.ef_search` 默认就是 40，`PGVectorIndex.Search` 没设它 → **走 HNSW 索引扫描时最多回 40 条**（走「可见性优先」的扫描计划仍回满 50）；③**10% 可见档中位命中 0 条**——机制已查清是「规划器选 HNSW 优先 + 过滤在索引扫描之后才应用」（**不是**上一版写的「统计信息陈旧」，两个臂都测了），两个修法（`hnsw.iterative_scan=strict_order` / `hnsw.ef_search=100`）都实测有效、都要用 `SET LOCAL` 放同一事务；另修掉 `memory_vector_bench.sh` 的 `SKIP_LOAD=1` 路径（开头无条件 DROP 表 → 「只测量」反而把数据全清掉）。**第二～四包（tm 独立服务与控制台、其余三种载体、LLM 网关）未施工**。落点逐项见 doc/109 §12.3；完成线逐条核对见 doc/109 §11.1。**子仓尚未提交**（gitlink 仍指骨架 commit `18f006b`），提交前父仓分支不是自包含的。下行保留 2026-12-06 晚基线：）
> 此前核对：2026-12-06 晚（**记忆独立产品第一包已落地、待用户验收**：[doc/109](109-记忆独立产品与模型配置.md) 状态由「⬜ 未施工」改为「🔶 部分落地」——第一包（模型配置真源 + 内核抽离 + PG 单库向量 + 模型调用日志）已施工交卷：子仓 `third_party/yk-tako-mem` 三个包（`memory/`／`modelconfig/`／`calllog/`）、宿主 8 个模型配置端点与向量臂与调用日志、前端「我的模型」页与管理员代配、契约用例 111–115、业务码 121001–121009、活体脚本 5 个；**向量臂已活体验证通过**（`memory_vector_live.sh` 28/28 全绿；期间修掉一处隐形缺陷：SELECT 列名与结构体字段的 GORM 列名对不上，那一列被静默丢掉、向量路恒 0 条，已补 5 条回归测试并排查同族 48 处扫描点）；**第二～四包（tm 独立服务与控制台、其余三种载体、LLM 网关）未施工**。落点逐项见 doc/109 §12.3；完成线逐条核对见 doc/109 §11.1。**子仓尚未提交**（gitlink 仍指骨架 commit `18f006b`），提交前父仓分支不是自包含的。下行保留 2026-12-06 上午基线：）
> 此前核对：2026-12-06（**记忆组件化方案补定三项、未改代码**；[doc/109](109-记忆独立产品与模型配置.md) **已从误清空恢复**、仍待整体点头；网关不锁死 LiteLLM、推荐 Bifrost 见该文第 5.11 节：①向量改成一个索引空间一个存放处，建的时候维度和索引一起定——原「列不写维度、精确检索」被用户在开发库实跑证伪；②接入方不用建库，tm 第一次见到某个 embedding 模型时自动建，控制台只展示，另留空间接口给预先建或查看的接入方；③检索候选取向量与词面两路并集、按名次合并（RRF，用户指出 min-max 归一的硬伤后改定），对 mem0 的有意偏差由五处变六处。仓库改用用户新建的 `Ykworm/yk-tako-mem`（公开，骨架已推）；④库怎么放定案——记忆库只有一份，宿主是 tako 时连同一个 database，tm 的表放 `tm` schema（原「方案没回答」是主 Agent 的疏漏）。第一包施工包已写好（`tmp/109-tako-mem/施工包.md`，不入库）。下行保留 2026-12-05 成文基线：）
> 此前核对：2026-12-05（**记忆组件化方案成文、待点头、未改代码**：新增 [doc/109](109-记忆独立产品与模型配置.md)——独立记忆产品取名 tako-mem（tm，仅 doc/109 内用）：模型配置模块（真源在 agent 平台、tm 持副本）＋记忆内核＋tm（独立进程，不挂在 tako 进程上）；模型配置只在主场填一次、由平台经写入接口推送，C 端与 B 端同一条路；对外说 mem0 自托管 REST 协议；检索带向量、四种载体装配都做；模型接入信息三格 × 三级。设计选择由用户同日逐项拍定（含 mem0 的 `/requests` 先不做），该文第 13 节已无待定项。doc/96 §1「active 正文刻意不进 Milvus」加用户改判注，doc/104 批次 4 加并入注。下行保留同日 web 前端切流基线：）
> 此前核对：2026-12-05（**web 前端切流＋流端点满 W 修复＋三处边界修法已落地、待用户验收**：web 对话页观察「生成中帧」从轮询 `GET /api/runs/{id}/frames` 换成 `GET /api/runs/{id}/stream`（`web/src/{chat,api}.ts`：单标签页只让激活实例挂流，后台实例每 2 秒查会话状态、被切回时从第 1 帧重放；断流标 offline → 立刻查状态 → 3 秒后重新接管；收口仍以拉路 log 对账）；同批修掉流端点「积压超过单批上限 W 时原地重复推同一批帧、到不了 terminal」（`server.go` 把 `from = next` 移到满批判断之前 + 两条 >W 回归单测）；**同日收尾批又修三处边界**（[doc/31](31-sse流式端点.md) §11.3）：侧栏删除竞态（已删会话 id 墓碑）、`-batch-window 0` 空转（流 handler 改判「读满且非空」）、新流半开看门狗（不清场的重放重接管）；`GET /frames` 端点与 `api.ts` 的 `getFrames` 保留，四 API 契约字节零变化；活体入库 `scripts/acceptance/{run_stream_live.sh,run_stream_ui_live.sh,run_stream_ui_check.mjs}`，`durable_chat_live.sh` 首场新增存量流重放对账；细则见 doc/31 §11。**切流批已 commit（538dac2／ffa8df3／eb7fa8c）；收尾批 commit 3972d42**（两批都已并入 main）。下行保留 2026-12-04 基线：）
> 此前核对 2026-12-04（**对话召回改工具已落地、机器验收绿、待用户验收**：线二对话召回从「每轮 run 自动 push 注入 `<dialogue-context>`」改为「模型主动调用的常驻工具 `search_dialogue`」——真 run 实测不相关对话被误注入（两臂无相关度门槛 + 语料小），参考实现（openai-agents-python / kimi-code）均不做每轮自动检索。落点 `internal/runengine/dialoguetool.go`（`DialogueRecallPort` 端口 + 工具）、`internal/app/app.go`（摘 `SetDialogueQuery`、注入 port）、`internal/runengine/{store,worker}.go`（装配门控 RAG=on）、`internal/config/model.go`（系统提示词提醒）；检索链与渲染一字不动。快闸 `TestSearchDialogue*` + `TestContractToolTiering`；契约用例 38 描述与 `declared_not_asserted` 同批；隔离引擎全量契约 755 过（唯一红 `84-dialogue-status#1` 与改前 HEAD 引擎同签名——既有套件时序，单跑 84 绿）；活体脚本 `dialogue_hybrid_realrun_live.sh`/`dialogue_hybrid_live.sh`/`memory_pipeline_live.sh` 随改；细则见 doc/108、doc/29 §6、doc/84 §7/§8.2。**commit 50d0509**。下行保留同日 Cookie 基线：）
> 此前核对 2026-12-03（**身份层 Cookie 会话已落地、机器验收绿、待用户验收**：web 前端登录态改 HttpOnly cookie + PG `web_sessions` 行，前端删除票管理；Bearer + refresh 轮换保留给 curl／原生 App，双轨按是否带 Authorization 头区分；新业务码 111106；refresh 轮换「旧票重现」判罚软化分两态；既有端点响应 JSON 字节零变化。落点 `internal/runengine/{auth,web_session_store,origin,identity_store,server}.go`、`web/src/{auth,mutation,App}`；契约用例 106–109、活体 `auth_cookie_live.sh`；细则见 doc/40 §4.2g、19v6-01 认证前置节与 doc/16 §2c 新行。**未 commit**。下行保留同日基线：）
> 此前核对 2026-12-02（新增 [doc/106](106-三块运行形态.md) **第一包已施工、待验收**：产品按 server／client／durable 三块讨论。server = 现在的 `yktako` + Vue。第一包是 `yktako -durable`（本机 SQLite，不拨号中心 PG／Redis）上的一场聊天，活体脚本在 8971 通过。client、Electron、工具派到桌面、持久 Task 还没有。能力表未翻已落地。同日另有 [doc/105](105-deferred工具名录.md) **方案待点头、未施工**：deferred 工具（现状 = `mcp__` MCP 工具）加只含名字的常驻名录，载具 = `tool_search` 描述（门牌）；先见名、再用现有 `tool_search` 装载；不碰 client mode 终态／`mcp__`=deferred／激活集只活一场 run 三条裁定，四 API 契约字节零变化。未改变任何已落地能力状态。下行保留 2026-11-30 基线：）
> 此前核对 2026-11-30（[doc/104](104-Go项目结构重构.md) **批次 1 · Dialogue 迁出已落地、已验收**：对话检索迁入 `internal/dialogue`，新增组合根 `internal/app` 与信封包 `internal/httpapi`，包边界机器检查入库；批次 2–4（Flow／编排／记忆）未施工。此前 [doc/103](103-项目诊断页.md) **已落地、已验收**：把 doc/101/102 的两个独立诊断直达页收成一页三页签 `/diagnostics?workspaceId=…&tab=dialogue|memory|files`（对话原文／Memory items／记忆文件），恢复可收起项目侧栏、诊断页内右键就地换项目，记忆文件页签接既有 `GET /api/dev/memory-file`；后端零改动，doc/101/102 端点契约仍现行、只页面形态被取代；顺带修收起态展开按钮被主面板盖住的全局布局 bug。此前 [doc/102](102-记忆诊断页.md)、[doc/101](101-对话检索诊断页.md) 已落地；2026-11-28：[doc/100](100-Flow能力场景样例.md) Flow 人手四案；[doc/99](99-记忆能力场景样例.md) 记忆人手五案；[doc/96](96-理想记忆体系.md)／[doc/97](97-记忆能力Eval.md) 仍待点头；doc/95／doc/92／doc/93／doc/89／doc/98 已落地状态不变）。
> 状态口径：✅ 已落地 · 🔶 部分落地／待收口 · ⬜ 未做 · 存档 = 历史材料，不作施工面。
> 代码路径均相对 `yk-tako-eino/`。

## 0. 先读哪篇

**第一次进仓库，按这个顺序：**

1. 根 `README.md`：项目是什么、怎么把引擎和前端跑起来。
2. 系统说明页：[总览](https://tako.docs.yktea.fun/assets/tako-architecture.html) → [单场 run](https://tako.docs.yktea.fun/assets/tako-run-lifecycle.html) → [长任务与编排](https://tako.docs.yktea.fun/assets/tako-orchestration.html) → [数据与存储](https://tako.docs.yktea.fun/assets/tako-data-model.html) → [Flow step 驱动](https://tako.docs.yktea.fun/assets/tako-flow-driver.html)。先建立结构，再读契约。（上面是线上版；离线看就克隆仓库后打开 `doc/assets/` 下的同名 HTML——GitHub 上点 HTML 文件只会显示源码。）
3. 本索引：分清哪些文档能施工、哪些只是历史。
4. [`19-v6/19-运行引擎架构-v6.md`](19-v6/19-运行引擎架构-v6.md)：v6（第六代引擎，非服务版本）文档集总入口。
5. 契约与存储四篇，按这个顺序读：
   - [`19v6-01-契约-四个API.md`](19-v6/19v6-01-契约-四个API.md)：四个端点的请求／响应／错误字节。
   - [`19v6-03-存储形态与生命周期.md`](19-v6/19v6-03-存储形态与生命周期.md)：四表 + 两键（runlive / runepoch）、真源划分、多副本。
   - [`19v6-02-reconcile与双游标.md`](19-v6/19v6-02-reconcile与双游标.md)：客户端轮询与游标。
   - [`19v6-04-验收-curl.md`](19-v6/19v6-04-验收-curl.md)：用例 → curl → 期望字节。

**想在浏览器里读：** 在线 <https://tako.docs.yktea.fun/>；本地 `doc/html/` 下每个 md 都有一页网页版（站点首页 `doc/index.html` · 本索引的网页版 `doc/html/index.html`），由 `scripts/build-doc-html.py` 从 md 自动生成。**内容以 md 为准**——网页版是同批生成的读物，改了 md 要重跑脚本，别直接改 html。

**按任务查：**

- 改运行引擎、API、存储：先读 19-v6 四篇，再查本表第 1 节。
- 加工具、改子代理：`19v6-05`、`19v6-08`、`doc/23`、`doc/25`、`doc/26`、`doc/39`；deferred 工具名录（先见名、再装载）见 `doc/105`（待点头）。
- 改上下文压缩：`19v6-07`、`19v6-09`、`19v6-10`。
- 改登录、租户、会话归属：`doc/28`、`doc/34`、`doc/35`。
- 改响应信封／业务码表：`doc/40`（规则在根 `AGENTS.md`，码表在 doc/40 §4）。
- 改契约字节、要重跑验收：`doc/19-v6/19v6-04`（人读版）、`scripts/acceptance/`（机器真源与断言器）、`yk-tako-eino/internal/runengine/contract_test.go`（快闸）。
- 改 Eval／验收口径：`doc/83-场景化Eval方案`（场景化 Eval 方案，原 doc/45 迁入并重写；README 待重新对齐、未施工）、`doc/56`（公开基准与配对协议，已部分落地）；**记忆能力 Eval** 以 `doc/97` 为准（能力 ID 真源 `doc/96`）；**记忆人手试跑**见 `doc/99`；**Flow 人手试跑**见 `doc/100`；思路参照在 `doc/83-场景化Eval方案/Anthropic思路稿`。
- 改团队前端（切换器／成员管理／邀请落地页）：`doc/36`。
- 改界面可用性（markdown 渲染／会话历史入口／停止按钮／文件可达／破坏性操作与文案／**md 文件按 markdown 渲染显示**，doc/48 §10）：`doc/48`。
- 改侧栏项目树（项目 → 对话二级、10 条上限、展示全部）：`doc/50`。
- 改视觉（配色／字阶／间距／圆角／侧栏三段／手机抽屉／气泡）：`doc/51`。
- 加技能、改技能目录／加载／依赖／管理面：`doc/52`。
- 改删除与档案清理（连带删会话、单场删除、保留窗口）：`doc/37`。
- 改记忆、召回：现行实现 `doc/65`（已落地：`pipeline` = PG 两层 + 抽取代理 + Redpanda；`markdown` = `USER.md` / 项目 `runtime/memory/MEMORY.md` 同步直写）与 `doc/84`（对话原文 ES + Milvus，已落地）；**下一代能力与架构**见 `doc/96`（理想记忆体系，待点头；**2026-12-05**：Personal 切片用户判定完成，下一步定向为 Memory Kernel 组件化——独立产品、协议对齐 mem0，方案见 `doc/109`，**第一、二包已落地并验收（2026-12-08，§12.3/§12.4），第三～四包未施工**），**能力驱动 Eval** 见 `doc/97`（待点头），**人手场景样例**见 `doc/99`（A–E）／`doc/107`（F–K，已试跑）／`doc/108`（L–S 高难，人手完成线 L–P 过、Q／R／S 跳过）；**对话检索诊断页（dev）**见 `doc/101`（端点契约现行）；**项目记忆诊断页（dev）**见 `doc/102`（端点契约现行）；**诊断页页面形态**以 `doc/103` 为准（三页签合一＋可收起侧栏，取代 101/102 的独立直达页形态）。`doc/29` 的线一已被 doc/65 取代，线二 `dialogue_chunks` 仍现行；nanoMuse 借鉴：`doc/62`。
- 改崩溃续跑：`doc/30`。
- 改 Redis 临时键（移除 draft）：`doc/38`。
- 改流式端点：`doc/31`。
- 改媒体／附件：`doc/32`、`doc/35`。
- 接 MCP：`doc/33`。
- 看产品路线与优先级：`doc/16`。
- 不知道某块代码在哪、归哪个模块：`doc/53`（模块地图）。
- 改 Go 包结构、拆 `internal/runengine`：`doc/104`（批次 1 Dialogue 迁出已落地——`internal/{dialogue,app,httpapi}` 已存在；批次 2–4 未施工，主循环留在 `runengine`）。
- 想知道「agent 怎么测、公开基准选哪个、哪些不该跑」：`doc/56`。
- 改网络抓取（`web_fetch`）：`doc/57`。
- 改读文件（`read_file` 怎么分页）或 bash 大输出（留尾／全文落盘）：`doc/58`。
- 改对话页的工具卡（哪些工具进气泡、摘要／失败／截断口径）：`doc/59`。
- 改多会话并发（切走保留／实例上限／空对话项目落点／侧栏运行中）：`doc/60`。
- 改持久 Task／多 Agent 编排：`doc/70`、`doc/72`、`doc/73`；并行任务的工作区隔离、结果交接与发布恢复：`doc/74`（已落地）。
- 改 Dynamic Workflow 或 `/agent`／`/flow` 执行方式：现行方案 [doc/92](92-动态工作流Flow-项目进程与用户触发恢复.md)（✅ 已落地并收口）；人手场景样例 [doc/100](100-Flow能力场景样例.md)；[doc/85](85-动态工作流Flow.md) 只用于 v1 产品入口、代码事实与既有验收状态，doc/90、doc/91 均已取代。
- 改 Flow 通知中心（铃铛／角标／等待与终态通知）：[doc/93](93-Flow通知中心-等待与终态的应用内通知.md)（✅ 已落地，2026-11-27 收口：通知活体 72 条 + 浏览器终审 53 条断言全绿；doc/92 的通知层）。
- 改 Flow 联网 HITL／子代理出站／`outputSchema` 围栏与 `response_format`／等待时「去会话处理」恢复轮：[doc/95](95-Flow联网HITL与输出约束.md)（✅ 已落地：联网 HITL 2026-11-27，活体 PASS=65、契约用例 99；接手拍修订——废「接手处理」代发、改恢复轮——2026-11-28 落地，恢复轮活体 PASS=47／0、浏览器终审 20 断言 0 红）。
- 改 Flow call 收尾超时、结果路径预览、Replay 与业务失败谁盖谁、终稿对质：[doc/98](98-Flow收尾超时与结果可见性.md)（✅ 已落地，2026-11-28）。
- 改 Flow 子代理与 Driver 的数据面／出生装配（黑板、窄凭据、控制通道、Driver 内 call 级模型代理；不做独立 proxy 服务）：并入 [doc/92](92-动态工作流Flow-项目进程与用户触发恢复.md) 第 2 节第 14–19 条与第 3.4／第 5／第 8 节（原 doc/94 已删除）。
- 改 Flow 结果的发布／交付文件引用：`doc/89`（已落地，2026-11-23；建立在 doc/85 v1 已施工的终态契约上）。
- 改桌面客户端（壳／调试面）、SQLite 单机化、桌面检索与记忆、桌面审批与 diff：`doc/87`（交互稿，待点头、未施工）。产品切块（server／client／durable，client 可执行本机工具，durable 不依赖中心库）以 [doc/106](106-三块运行形态.md) 为准（第一包 `yktako -durable` 已施工、待验收）。
- 改后台命令（前台等待窗口／job 输出／停止／失联恢复）、`wait_task` 就地认领与路径账本：`doc/82`（已落地）。
- 改目标可行性判断、继任编排组与 handoff：`doc/75`；改项目内容根、运行资源容器与整容器删除：`doc/76`（两篇 2026-11-13 已落地）。
- 改对话页右侧任务面板（项目 Task 常驻、处理项就地打开）：`doc/77`（已落地）。
- 改对话页右侧工作区（项目目录树、任务、Todo、文件标签与「改动的文件」回执）：`doc/78`（已落地；取代 doc/77 §3「Todo 不进面板」）。
- 改任务列表的会话过滤（任务面板／任务页默认「本会话」、可切「本项目全部」）：`doc/80`（已落地；取代 doc/77 §3「不按会话过滤」与 doc/78 §3 同名条款）。
- 想知道某个设计当时为什么这么裁、代价是什么：`doc/problems/`（问题档案，按模块分组）。

**不要先读：** `doc/archive/`（旧线 01–15、18 与引擎 v3／v4／v5）与 `doc/log/`（历史交接与文章）。这些是历史材料，不是现行施工面。

## 1. 现行真源（施工按这些）

- **16** [能力复刻总规划](16-能力复刻总规划.md) 🔶
  - 落点：全仓；分篇见本表
  - 产品能力总纲。**2026-10-23 已按 doc/35–49 重基线**；技能 doc/52 等已落地。🔶＝总纲仍列 ⬜（IM/cron、场景化 Eval、**理想记忆 doc/96 + 能力 Eval doc/97**；多 Agent 协作已落地）。2026-11-26 同批回填 doc/96／97 指针与欠账

- **17** [后续计划：代码子代理与记忆](17-后续计划-代码子代理与记忆.md) 🔶
  - 落点：`internal/runengine/notes.go`、`bash.go`、`agents/`、`web/`
  - 笔记／执行／停止／搜索／子代理折叠已落地；§5 由 doc/22 取代，§6 由 doc/25 取代

- **19-v6** [运行引擎架构 v6（index）](19-v6/19-运行引擎架构-v6.md) ✅
  - 落点：`cmd/yktako/`、`internal/runengine/`、`web/`
  - v6 文档集总入口；取代 v5

- **19v6-01** [契约：四个 API](19-v6/19v6-01-契约-四个API.md) ✅
  - 落点：`server.go`、`types.go`、`product_api.go`
  - 端点字节真源；含 SSE 端点（doc/31）的翻案标注。2026-10-21 校准：帧 kind 断言改七种（补 `usage` / `resume`）、session 响应补 `lastRunStatus`/`lastRunId`/`workspaceId`。**2026-11-23**：帧 kind 全集改十种（补 `task` / `question` / `reasoning`）——`reasoning` 是模型思考帧，只进 runlive、不落库、不计入帧计数

- **19v6-02** [reconcile 与双游标](19-v6/19v6-02-reconcile与双游标.md) ✅
  - 落点：`server.go`、`redisstore.go`、`store.go`；web 前端 `web/src/{chat,api}.ts`
  - 客户端流程与 `eventOffset` 语义。**2026-12-05**：web 前端这一步的「生成中帧」改走流（doc/31 §11.2），拉路仍是正确性依据与收口对账口径

- **19v6-03** [存储形态与生命周期](19-v6/19v6-03-存储形态与生命周期.md) ✅
  - 落点：`pgstore.go`、`redisstore.go`、`store.go`
  - 四表 + 两键（runlive / runepoch）、真源划分、多副本

- **19v6-04** [验收（curl 手打）](19-v6/19v6-04-验收-curl.md) ✅
  - 落点：—（被测端点见 19v6-01）；机器版在 `scripts/acceptance/`
  - 改契约字节必须同步改本篇并重跑。2026-10-21 校准：session 期望字节追平现行代码，头注附实跑实录。**2026-10-22**：机器可重跑版已入库——机器真源 `scripts/acceptance/expected.json`、断言器 `assert_contract.py`、散文↔清单一致性 `check-expected.sh`；「重跑」从此是一句命令，快闸在 `internal/runengine/contract_test.go`

- **19v6-05** [tool loop（T 系列）](19-v6/19v6-05-tool-loop.md) ✅
  - 落点：`tools.go`、`agents.go`、`agentlog.go`、`midfold.go`、`toolsearch.go`、`profile.go`
  - T1–T3 已落地；T4/T5（分级 + BM25 `tool_search`）2026-10-20 落地（A1 `ad1ab6b`、A2 `a190f4d`；A3 寿命验收、A4 回归收口）

- **19v6-06** [工具分级与 deferred tools](19-v6/19v6-06-deferred-tools与缓存机制.md) ✅
  - 落点：—（纯机制背景篇，无代码落点）
  - 非契约篇；client mode 已是终态底座，hosted mode 2026-10-21 裁定不接；厂商矩阵与链路留作背景

- **19v6-07** [compact（v6 形态）](19-v6/19v6-07-compact.md) ✅
  - 落点：`compact.go`、`compact_test.go`
  - C1–C4 已落地

- **19v6-08** [文件工具族（F 系列）](19-v6/19v6-08-file-tools.md) ✅
  - 落点：`fileops.go`、`filetools.go`、`media.go`
  - 文件工具机制与契约真源

- **19v6-09** [溢出修复层](19-v6/19v6-09-溢出修复层.md) ✅
  - 落点：`overflow.go`、`overflow_test.go`
  - 一期／二期／三期均已落地

- **19v6-10** [mid-run fold](19-v6/19v6-10-mid-run-fold.md) ✅
  - 落点：`midfold.go`、`midfold_test.go`
  - run 中途压缩；A5 已验收

- **19v6-90** [演进记录](19-v6/19v6-90-演进记录.md) ✅
  - 落点：—（修订记录）
  - 只追加不篡改；契约本身看 19v6-01

- **21** [同会话历史查找](21-同会话历史查找.md) ✅
  - 落点：`search.go`、`search_test.go`
  - H1–H5 落地；`search_history` 工具

- **22** [网络搜索](22-网络搜索.md) ✅
  - 落点：`websearch.go`、`websearch_test.go`
  - 已切 DeepSeek `/v1/tools/search`；结果始终落盘再给描述段

- **23** [coder 规格](23-coder规格.md) ✅
  - 落点：`agents/coder.md`、`agents.go`
  - §2 已逐字落盘；`tools:` 白名单挡 `search_history`／`web_search`

- **24** [用量账单、滤思考与折叠触发](24-用量计数.md) ✅
  - 落点：`compact.go`、`agentlog.go`、`worker.go`
  - 计数、滤思考、Usage mid-run 触发

- **25** [子代理进程内折叠](25-子代理折叠.md) ✅
  - 落点：`midfold.go`、`agentfold_test.go`、`agents.go`（壳化装配）
  - 取代 doc/17 §6；A1–A3 已验收；2026-10-23 翻案落地壳化装配（per-delegation 重装的壳化变体：装载输入/观测面 run 级不动，实例每次委派新建，#1177 委派路径消除）

- **26** [researcher 的工具护栏](26-researcher工具护栏.md) ✅
  - 落点：`agents.go`、`agents/researcher.md`、`agents/coder.md`
  - `exclude_tools` 四态；排除清单只剩 `bash`

- **27** [用量可见化](27-用量可见.md) ✅
  - 落点：`product_api.go`、`server.go`、`worker.go`、`web/src/`
  - usage 帧／页面阈值／runlog 历史行

- **28** [多租户运行时](28-多租户.md) ✅
  - 落点：`auth.go`、`identity_store.go`、`members_store.go`、`tenant_api.go`、`scope.go`、`pgstore.go`
  - 2026-10-21 收口。A0–A6 共 30 拍已落地并 curl 验收，随 `9c21b66` 入库。团队前端不在本篇（doc/36 已落地）；A7 那一档里「旧成功体换信封」已由 [doc/40](40-响应信封统一.md) 于 2026-10-22 落地，**计费、API key、SSO、组织共享、审计导出整批已拍不做**（2026-10-22 用户裁，与运行时关系不大的商业化、合规项，§15；2026-10-23 复核维持）

- **29** [长期记忆与对话召回](29-长期记忆.md) ✅（**线一 2026-11-10 起被 [doc/65](65-记忆两层方案.md) 取代；线二 dialogue_chunks 仍现行**；**2026-12-04 召回入口改 `search_dialogue` 工具（doc/108），§6 召回入口与 §7.2④ 预览语义随改**）
  - 落点：线二现行 = `dialogue.go`、`worker.go`；线一旧实现（`recall.go` 的 Go 侧词法召回、PG 轮询抽取循环）已退役
  - A1–B4 全落地；两条加工线共用 runlog。**2026-10-22**：召回块改进「本轮输入」并写回 mh 的 seq=1（runlog 仍纯原话）→ mid-run 折叠不再抹掉它；块带 created time；计入折叠预算。折叠链本身未改

- **30** [崩溃续跑](30-崩溃续跑.md) 🔶
  - 落点：`journal.go`、`worker.go`、`resume_test.go`、`web/src/api.ts`、`web/src/chat.ts`、`web/src/App.vue`
  - A1–A5 已落地；A6 自动巡检 2026-10-21 裁为客户端触发式恢复（server 巡检不做）；**A8 前端 reattach 已落地并验收**（interrupted 琥珀提示 +「继续这一轮」按钮，2026-10-21）；A7 回归收口已跑（`go test -count=1` 25.3s 绿、vet 干净、`19v6-04` 矩阵重放全过）。**2026-10-22**：§10.1/§10.2/§10.4 的期望字节已随 [doc/40](40-响应信封统一.md) 换信封（404 `112002`、409 三态 `112102`/`112103`/`112104`）

- **31** [SSE 流式端点](31-sse流式端点.md) ✅（端点 2026-10-18 落地；**2026-12-05：读满 W 重复推帧已修、web 前端已切流、同日收尾批又修三处边界（侧栏删除竞态／`-batch-window 0` 空转／新流半开看门狗）**）
  - 落点：`server.go`（`from = next` 先于满批判断）、`redisstore.go`、`stream_test.go`（两条 >W 回归）、`web/src/{chat,api}.ts`（观察者与 `openRunStream`）、`scripts/acceptance/{run_stream_live.sh,run_stream_ui_live.sh,run_stream_ui_check.mjs}`、`scripts/acceptance/durable_chat_live.sh`（首场存量流重放对账）
  - 同一帧面的第二种运输方式；拉是正确性、流是优化。server 帧存 Redis，durable 帧存 SQLite，共用 `ReadFrames`；web 对话页自 2026-12-05 起「生成中帧」走流、收口仍按 log 对账，做法／契约／证据见 doc/31 §11

- **32** [media_offload（对话只存 path）](32-media-offload.md) ✅
  - 落点：`media.go`、`media_send.go`、`media_tokens.go`、`filetools.go`、`pdftext.go`、`pdftool.go`、`midfold.go`、`worker.go`、`guard.go`、`profile.go`、`compact.go`、`provider-catalog.json`、`media_test.go`
  - 2026-10-21 收口，两个半边都落地（存储纪律 A1–A2；模型可见 A3 五拍）。A1–A7 已落地（dcf3e6b）；A3-1 至 A3-5 已落地并活体验收（2026-10-20）。A3-5 按 DeepSeek v41 计价：800×800 为 422、100×100 为 184；窗口 940 上 814>752 进入折叠。A8-1 已施工并活体验收（2026-10-20，run `r_01M5CF1DFS9ZAD72GYQ5YXRYH8` complete，assistant 含 banana，user 行仍是占位，该 run 两表零 base64）。A8-2 边界已活体验收（2026-10-20）：第 3 页 run `r_01M5CH3GN1Y9KDKPMJ90R0NPCS` 含 orange；第 99 页 run `r_01M5CH3MM7HTQ2KDXA36YWW35M` 返回 pages=3 与超出范围；扫描件 run `r_01M5CH3RM7JY9GS0CX779Y5S0Y` 写明无文本层；音视频 run `r_01M5CH3WK609YQJBGFVCAQ4BDN` 上 `read_pdf_text` 拒绝非 PDF；`TAKO_MEDIA_SEND=off` 的 run `r_01M5CH5KCY1RQA6T7Z1QY0YW7Y` 仍读到 orange 且无 media send 行。这些 run 的两表零 base64。扫描件 OCR 不做。**2026-10-22**：media 的 404 按 [doc/40](40-响应信封统一.md) 拆成三个码（`114001` 项目看不见／`114101` 文件不存在／`114102` 路径不对），成功体仍是图片字节、不进信封

- **33** [MCP client](33-mcp-client.md) ✅
  - 落点：`mcp.go`、`mcpconf.go`、`mcpconf_test.go`
  - stdio 本地 server；工具直接进池

- **34** [租户运行时装配](34-租户运行时装配.md) ✅
  - 落点：`tenantmodel.go`、`agents.go`、`mcpconf.go`、`tenant_runtime_test.go`、`web/`
  - R1–R5＋U1 已落地并浏览器验收；commit 9c21b66

- **35** [项目目录（workspace）](35-项目目录.md) ✅
  - 落点：`product_store.go`、`session_access.go`、`media.go`、`web/`
  - 2026-10-21 收口。A1–A8c 共 13 拍已落地并 curl 验收，随 e30d1f9 入库；路径方案取代 doc/32 的 `sessions/<sid>/` 版。第 0 节第 3 条「删除只删空项目」已由 doc/37 改写（2026-10-21 已落地）：有会话改为连带软删，`114002` 退役，活 run 用 `114006`，单场删除用 `114007`

- **36** [团队前端（切换器／成员／邀请）](36-团队前端.md) ✅
  - 落点：`web/`（`App.vue`、`MembersView.vue`、`InviteLanding.vue`、`PendingInvites.vue`、`auth.ts`）；G1/G3 小改在 `product_api.go`、`product_store.go`
  - 2026-10-21 已落地，随 `0fd15c5` 入库：切换器／成员页／邀请落地页与待处理邀请；收尾 build/test/vet 全绿

- **37** [删除与档案清理](37-删除与档案清理.md) ✅
  - 落点：`pgstore.go`、`product_api.go`、`session_access.go`、`store.go`、`server.go`、`worker.go`、`archive_sweep.go`、`auth.go`、`cmd/yktako/main.go`
  - 2026-10-21 已落地。D1、D2 随 0fd15c5 入库；D3、D4 在 8905 curl 验收后入库。改写 doc/35「删除只删空项目」；单场删除仅属主；清扫器持 `cleaner_state` 租约，`-archive-ttl` 默认 168h，探针 `POST /api/dev/clean-sweep`。`114002` 退役
  - **D-l 已落地（2026-11-10 随 [doc/65](65-记忆两层方案.md)）**：按 scope 删除——`pipeline` 清该项目两层 `scope='workspace'` 的 `memory_items` 与相关 `memory_jobs`，保留跨项目 `user` 行；`markdown` 的项目 `MEMORY.md` 随目录删除、用户 `USER.md` 不动；两种模式都清 `dialogue_chunks`，租户归档不动记忆行。代码在 `pgstore.go` 删除事务与 `memory_migrate.go`；活体 `scripts/acceptance/memory_project_delete_live.sh`（9/9）

- **38** [删除 tk:draft 键](38-删除draft键.md) ✅
  - 落点：`redisstore.go`、`store.go`、`server.go`、`worker.go`、`store_test.go`
  - 2026-10-20 已落地；定稿正文来自 turn，写口只认 runepoch

- **39** [子代理持久化与 resume](39-子代理持久化与resume.md) ✅
  - 落点：`agents.go`、`subagent_wire.go`、`resume_subagent.go`、`archive_sweep.go`、`worker.go`、`server.go`
  - 2026-10-21 已落地。S1 随 e476749 入库；S2、S3 在 8905 curl 验收后入库。每实例追加式 wire（`.tako/subagents/`，无 PG 表）+ `resume_subagent`（只认完整档案；不做半截重接，对齐 doc/30）。第三类清扫挂在 doc/37 同一轮，只删过窗文件

- **40** [响应信封统一](40-响应信封统一.md) ✅
  - 落点：`auth.go`、`server.go`、`mcp.go`、`product_api.go`、`archive_sweep.go`、`envelope_test.go`、`web/src/api.ts`、`web/src/chat.ts`
  - 2026-10-22 落地，随 `cd85050` 入库。A7-1…A7-8 共 8 拍：后端六拍（curl 逐字节）+ 前端一拍（Playwright 活体）+ 收口一拍。runs／sessions／mcp／media／memory 五组旧接口整包换 `{code,message,data}`；**不动存储、不动帧格式、不动 HTTP 状态码**；media 的二进制成功体与 SSE 帧面不进信封。台账 `tmp/A7-信封迁移/`（不入库）

- **41** [任务看板与人工审批](41-任务看板与人工审批.md) ✅
  - 落点：`pii.go`、`pii_test.go`、`pii_mount_test.go`、`tasktools.go`、`tasktools_test.go`、`tools.go`、`midfold.go`、`memory.go`、`worker.go`、`pgstore.go`、`server.go`、`contract_test.go`、`store_test.go`、`web/src/{api.ts,chat.ts,App.vue}`、`scripts/acceptance/taskboard_crash.sh`
  - 2026-10-23 落地。**B（PII 脱敏）+ C（任务看板）两线全施工**；**Loop A（人审回路）整条不做**（bash 与 MCP 的越界都由沙箱围栏硬挡 → 没有需要挂起问人的场景，§3.1 与 §6 的 A1–A7 留档备查）。PII 三处挂载点：工具统一出口 `wrapToolErrors`（含 MCP）＋ 模型输入唯一转换口 `toSchemaMessages`（覆盖折叠后）＋ 记忆入库前（密钥拒收 / 证件打码）。看板：PG 表 `run_tasks` + 四把工具 + `kind=task` 帧（词表 7→8）+ 前端看板块；**活得过崩溃**（kill -9 → 重启 → resume，崩前建的行一条没丢且续跑里继续更新）。task 帧字节在 doc/19-v6-04「用例 8」登记为暂不断言（模型行为不稳）。对应 doc/16 §5.1 第 1、2 项与 §2 表 #2/#3

- **42** [产品形态收窄与共享项目退役](42-产品形态收窄与共享项目退役.md) ✅
  - 落点：`pgstore.go`、`store.go`、`product_store.go`、`product_api.go`、`server.go`、`auth.go`、`filetools.go`
  - 2026-10-22 落地，随 `44cf7ca` 入库。形态定稿：tako = 多租户的 AI 工作台，**一个员工 = 一个项目**，**项目文件由多 session 共享**，团队共享账号/额度/审计、**不共享文件**（不做协同编辑）。退役两样：跨成员共享项目（可见性判定只剩属主；`PATCH /api/workspaces/:id/visibility` 端点留着路由恒回 404 `114001`；`114004` 退役）、项目闸（`one_live_run_per_workspace` 索引 DROP，同项目并发不再被 409 挡）。另：不再有游离会话——每场 run 自动挂默认项目

- **43** [租户并发闸入 DB](43-租户并发闸入DB.md) ✅
  - 落点：`store.go`、`scope.go`、`server.go`、`product_api.go`、`store_test.go`、`scripts/acceptance/tenant_gate.sh`
  - 2026-10-23 落地。**租户并发上限**（`tenants.max_concurrent_runs`，默认 8）那道闸原来在 API 层「数一遍 → 比上限 → 放行」，数与放行是两次独立的事 → 并发下超发（活体实测：上限 2，并发四打进来 4 场）。**现在数与放行收进同一笔 PG 事务**，中间持一把所有副本共享的顾问锁（`pg_advisory_xact_lock`）→ 并发下不可能超发。**无 DDL、无存量迁移**、计数口径逐字不变（僵尸行不算活，不误拒）、**契约字节不变**（满租户仍回 429 `113001`）。回归网：存储层 `TestTenantGateConcurrent`（摘掉闸即红）+ 活体 `tenant_gate.sh`。对应 doc/16 §2c「闸在数据库」

- **44** [前端三处欠账](44-前端三处欠账.md) ✅
  - 落点：`web/src/{api.ts,chat.ts,App.vue,ProjectsView.vue,ConfirmDialog.vue}`
  - 2026-10-23 落地。三处前端入口：**个人项目页**（列表／新建／改名／删除／项目下会话／开新对话）、**项目与单场会话删除 + 确认弹窗**（服务端 409 文案原样显示）、**当前会话的子代理列表与「继续」**（把带 `sa_id` 的指令追加进输入框，由父 agent 调 `resume_subagent`，不新增 HTTP 端点）。**后端零改动**。当前项目按租户存 `localStorage['tako.workspaceId.<tid>']`，`workspaceId` 只随新会话的 `POST /api/runs` 发送。对应 doc/16 §5.1 第 2 项与 §2 表 #5b/#12/#13

- **46** [变更同步与事件通道](46-变更同步与事件通道.md) ✅
  - 落点：`yk-tako-eino/internal/runengine/{events.go,server.go,auth.go,product_api.go,contract_test.go}`、`web/src/{mutation.ts,api.ts,chat.ts,App.vue,ProjectsView.vue}`、`scripts/acceptance/events_live.sh`
  - 2026-10-23 落地。多 tab 失效通知的根治：**Loop A** BroadcastChannel 同机广播 + 统一失效函数（清落点/重拉列表/会话已删横幅）+ 投递 114001 自愈；**Loop B** 账号级 SSE `GET /api/events`（Redis Stream `tk:events:<tid>` 第三临时键，`XADD` 写口=变更端点横切契约；`Last-Event-ID` 续传、新连接从 `$` 起；`?access_token=` 兜底鉴权）——doc/16 #8b 前置。前端 EventSource 与广播并存、同喂一个 dispatch。活体：B2 七条 + B3 三条全过；用例 9 进 `expected.json` declared_not_asserted（`events_live.sh` 判红）+ `TestContractStreamEventBytes` 快闸。doc/16 §2c 扩两行

- **47** [Plan 审核与追问澄清](47-Plan审核与追问澄清.md) ✅
  - 落点：`runengine/{questions.go,waittools.go,plangate.go,journal.go,worker.go,server.go,store.go,pgstore.go,types.go,store_test.go,contract_test.go}`、`web/src/{chat.ts,App.vue,api.ts}`、`scripts/acceptance/question_crash.sh`
  - 2026-10-23 立项并落地。**Q（ask_user）**：`run_questions` 表 + `kind=question` 帧（词表 8→9）+ 三拍（落行/发帧/轮询）+ CAS 一答终答 + resume 重放第三分支 + options 快捷选项；**P（plan gate，A 形态=kimi 式运行时守卫）**：模型自主调 `enter_plan_mode`，`planGuardHandler` 黑名单硬 deny 写/执行，`submit_plan` 复用等人机器过人审（可编辑方案卡），批准注回并放行。P/Q 共用一张表（kind 列）一种帧一套 resume 分支；新增 `15` 人审与问答段（115002/115101）。`question_crash.sh` 16 条断言验「挂起中 kill -9 → resume → 答 → complete」；`seed-question` 脚手架已转只读 `question-check`。翻 doc/41 §7「不做 Plan 层人审 gate」之案（用户 2026-10-23 拍）
  - **2026-11-03 补记（§5.5）**：一场 run 的正文按等人工具分段——仍是一条 Σ assistant 行，payload 加 `segments:[{end,toolCallId}]`（rune 偏移）；历史/收口/实时同套切法，问题卡挂切点前那段，已答自由文本问题紧跟右对齐答案气泡。`questionView` 补 `toolCallId`，`answer` 对 question/plan/install 全量返回。无提问 run 的 payload 字节不变

- **48** [前端可用性欠账（方案）](48-前端可用性欠账.md) ✅（2026-10-23 全部 17 拍落地；**2026-11-14 补充 §10**：md 文件按 markdown 渲染显示、默认预览态可切「原文」，doc/79）
  - 落点：`yk-tako-eino/web/{playwright.config.ts,e2e/,test/,src/{App.vue,ProjectsView.vue,WorkspaceFileView.vue,Configure.vue,MembersView.vue,api.ts,chat.ts,markdown.ts,markdown.css}}`、`yk-tako-eino/internal/runengine/{product_api.go,server.go,contract_test.go}`、`scripts/acceptance/{expected.json,harness.py,assert_contract.py}`（**新增**：文件清单端点 `GET /api/workspaces/:id/files`、项目对象的 `isDefault` 字段；markdown 渲染走 `marked` + `dompurify`）
  - 2026-10-23 立项。2026-10-23 浏览器走查（四个页面 × 两种视口宽度 + 只读 API 交叉核对）逐条验出 **17 条界面现象（归并为 14 项修复）**：**markdown 渲染是 v6 契约违背**（19v6-03:118 写明「客户端按 markdown 渲染」，代码是纯文本插值）；**后端早有的能力前端没入口**（停止端点 `POST /api/runs/:id/stop` 一次没调 / 跨项目会话列表 `GET /api/sessions` 前端从不裸调 / 文件字节出口 `GET /api/media` 只有图片在用）；**agent 产出的文件用户拿不走**（项目页不列文件、文件片不可点）。分 4 个 loop 17 个 action，**只有 2 条动后端**（B1 新增 `GET /api/workspaces/:id/files`、C1 响应体加 `isDefault` 字段）。台账 `tmp/48-前端可用性欠账/`（不入库）
  - **2026-11-14 补充（doc/79）**：项目里的 `.md` / `.markdown` 在**两个入口**（对话页右侧文件标签、项目页文件列表）按 markdown 渲染显示、**默认预览态**、可切「原文」；排版样式抽成**全局** `.md-body` 三处共用（Vue 的 scoped 样式不跨组件，抄不进第二个组件）；渲染复用 `markdown.ts` 既有管线（marked + DOMPurify），md 用 `breaks: false`、气泡仍 `breaks: true`；**先截断后渲染**、不把 token 拼进 URL。纯前端、**契约字节零变化**；单测 8 条 + playwright 2 条新断言全绿。详见 §10

- **49** [走查缺陷修复](49-走查缺陷修复.md) ✅（已落地，2026-10-23）
  - 落点：`internal/runengine/{agents.go,product_api.go,server.go,accesslog_test.go,agents_test.go}`、`web/src/{chat.ts,App.vue,Configure.vue,ProjectsView.vue,InviteLanding.vue,markdown.ts,auth.ts}`、`web/test/markdown.test.ts`
  - 2026-10-23 立项并于同日落地。doc/48 落地后的**第二次**全站走查：Playwright 逐页点击 + 真停止 + 跨标签页 + 窄屏 + 引擎日志对读，逐条验出 **12 项**。**1 项 P0**：子代理名字含空格/中文 → 厂商 `tools[i].function.name` 400 → **整个租户所有 run 失败**（保存/导入/落盘三个入口都没校验）；**5 项 P1**：停止/失败刷新后整轮消失、等人面板被别端停掉后卡死输入框且等待期间无停止入口、删除会话事件不剪侧栏（死链点进空对话）、新建同名内置助手静默清空说明/规格/工具、导入默认可见性（团队）与手工新建（仅自己）相反；**6 项 P2/P3**：报错带 HTTP 状态码、refresh 失效静默登出、邀请页印错邮箱、复制失败无反馈、密钥空名行谎报成功、灯箱不能关/不放大、名字无长度上限、自动链接吞中文标点、项目页两句话与行为不符、访问日志含完整 `access_token`。四问按推荐值落地（§14），落地与验收记录见 §15。台账 `tmp/49-走查缺陷修复/`（不入库）

- **50** [侧栏项目树（方案）](50-侧栏项目树.md) ✅（A1–A5 已落地 2026-11-15）
  - 落点：`web/src/App.vue`（只此一处）
  - 2026-10-24 立项。侧栏从「最近 10 条扁平会话 + 内部滚动条」改为**全部项目 → 各自对话**的二级树（手风琴、默认全展开、空项目显示「还没有对话」）：整栏合计 10 条、超出点「展示更多」就地 +10、全展开后变「收起」；**每个项目再限 10 条**，项目内超出时该项目下出「展示全部」，点开只放开这一个项目；项目名前是文件夹图标（开口=展开、合口=折叠）。列表内滚动条已删。**后端零改动**（`GET /api/workspaces` + `GET /api/sessions` 现有字段够拼）。A1 数据层／A2 树与空态／A3 展示更多／A4 双层上限与图标均已浏览器验收；**A5（`workspace_renamed`/`workspace_deleted` 事件重载、窄屏、文档回填）已于 2026-11-15 收口**（`App.vue` 的 `onMutation` 对上两类事件即重拉侧栏树，窄屏一项由 doc/51 U6 覆盖；Playwright `web/e2e/sidebar-events.spec.ts`，commit `cba0339`）。台账 `tmp/50-侧栏项目树/`（不入库）

- **51** [UI 视觉重做](51-UI视觉重做.md) ✅（已落地，2026-10-24）
  - 落点：`web/src/base.css` + `web/src/App.vue` + `web/src/{ProjectsView,Configure,MembersView,ConfirmDialog,InviteLanding,PendingInvites,PlanDoc}.vue`（样式段；后端零改动）
  - 2026-10-24 立项并于同日 U1–U7 落地。**token 层先行**（8 个组件 150 处硬编码颜色 → `base.css` 变量），中性现代风（浅灰白 + 单一蓝强调、白卡细边、无暖阴影）；侧栏三段式修掉 900px 高时底栏压住树；三页骨架/弹层统一 860px 列、22px 标题、12px 卡片、28/32 控件；对话列 720px、气泡 ≤86% 且用量/复制移到气泡下方；≤860px 顶栏 52px + 280px 抽屉（遮罩 / `Esc` / 开会话三法关闭，焦点往返、`aria-modal`）；四档 1440/1024/700/390 收口：无横向溢出、正文 16.88:1、次要 4.51:1、控件高 28/32、行高 30/34。**不改后端契约、不改交互流程、不改 doc/50 的树逻辑**。台账 `tmp/51-UI重做/`（不入库）。**2026-11-03 改口径**：对话列去掉 45rem 上限、铺满内容区（左右 1.5rem），助手气泡 100%、用户气泡 78%；手机断点仍是 100% − 1.2rem（doc/47 §5.5）

- **52** [技能（Agent Skills）](52-技能.md) ✅（已落地 2026-10-28；**A1–A4、B1–B8、C1–C5、D1、E1、E2、F1、F2、F3、G1 全部施工并验收，24 拍收口**）
  - 落点：**A1 已落**：`internal/runengine/skills.go`（`skill_rows` / `skill_disables` 两张表 + `GET /api/skills`）、`internal/runengine/pgstore.go`（建表与部分唯一索引 `(tenant_id, name) WHERE valid`）、`internal/runengine/server.go`（路由）；契约字节 `scripts/acceptance/expected.json` 用例 14 + `doc/19-v6/19v6-04-验收-curl.md` 同号散文。
  - **A2 已落**：`internal/runengine/skills_scan.go`（`POST /api/skills/rescan`、frontmatter 解析、扫盘）、`internal/runengine/skills_test.go`（解析与扫盘单测）；库级两级锁（`pg_advisory_lock` 会话级，全局共享 + 租户独占）；`-system-skills-dir` 旗标（`cmd/yktako/main.go`）；契约字节用例 15。
  - **A3 已落**：系统管理员全量重扫（`-bootstrap-admin-email`；全局独占锁；系统根 + 每个租户根；系统行落空串桶）；系统根读失败 → 整次中止不删行、读到 0 条 → 只报数不删行；租户级重扫只涉本租户根与本租户的行；跨桶同名按「先占的生效」显式比；平铺形态也进扫描；契约字节用例 16。
  - **A4 已落**：`GET /api/skills/:name` 详情（租户视界解析、`body` 逐字原文、`missing` 恒空数组）；契约字节用例 17。
  - **B1 已落**：`internal/runengine/skilltools.go`（`<available_skills>` 目录、`read_skill`/`use_skill`/`read_skill_file` 占位、子代理剔除四名）、`profile.go`（目录只拼 manager Instruction）、`agents.go`、`worker.go`、`types.go`（`Frame.toolCallId`）、`store.go`（payload `toolCallId`）、`server.go`（`GET /api/runs/:id/skills` 空实现）；契约字节用例 18 + 用例 1 末步。
  - **B2 已落**：`read_skill` 真身（租户视界查行 → 禁用闸 `116107` → 读盘剥 frontmatter → `&`/`<` 转义成 `<skill name source bytes>正文</skill>`，不带 `path`；超 16,384 token／64KB 回 `116116` 不截断；计数器由工具自己懒构造，`-compact-window=0` 照判）、目录转义补齐、`auth.go`（`116107`／`116116`）、`skilltools_test.go`（切分/转义往返/两条上限/信封逐字）；契约进 `declared_not_asserted` 用例 19 + 同号散文。
  - **B3 已落**：`use_skill` 真身（与 `read_skill` 同一条读路、成功回执逐字相同；成功时把 `{name, root}` 记进 run 内技能盒子 `skillbox.go`）、`sandboxProfile(root, extraReadRoots)`（盒子里每个技能根只加只读 `file-read*`；`sandboxWrap` 传 `nil`；子代理在 `runSubagentGuarded` 换空盒）、`(allow network-outbound)` + `/private/etc/ssl` 实测补丁（D37；入站不开）、`commandInsideRoot`／`sandboxRealPath` 两侧 `Abs()`（修 `-workspace` 传相对路径时租户 MCP 全被判围栏外）、`skillbox_test.go`／`skillfence_test.go`／`mcpfence_test.go`（相对根）、验收夹具 `scripts/acceptance/mcp_fetch_server.py`；契约进 `declared_not_asserted` 用例 20 + 同号散文。
    未施工：拟落 `skills_install.go`、`skillops.go`、`tools.go`、`web/src/SkillsView.vue`、`web/src/ToolsView.vue`；另涉 `internal/runengine/{compact.go,fileops.go,sandbox.go,bash.go,agents.go,tasktools.go}`
  - 2026-10-27 立项。本地 Markdown 技能包：安装时校验 `name`/`description`（≤1024 字符），run 装配时读 `skill_rows`（PG）生成 `<available_skills>` 目录（派生视图，同一场 run 只算一次，装配不扫盘）；盘上的偏离靠写入口与 `rescan` 收；**目录不截断**，成本靠作用域／禁用两把闸控（**不做技能搜索**——目录体积是已知天花板）；**2026-10-28 执行模型翻案**：取消内置 `skill agent`，**manager（根助手／主代理）自己 `read_skill`／`use_skill` 读正文、自己执行**，正文里的步骤展开成**看板任务**（`run_tasks` 加 `skill_name` 列）——正文是说明书、任务是替身，压缩时正文可折、任务不折；普通子代理仍技能盲（池里无技能工具、bash 看不到技能根）；正文以 `<skill name=…>` 包裹进上下文（trim 整块替换不夹切），折叠时程序侧钉「技能记录块」进摘要末尾；不做技能市场，但**认来源串与 `npx skills add …` 命令串**（严格解析、原生抓取、不执行 npx），对话里也能装（`skill_install`，只建不覆盖），删除只有管理面；系统技能与团队技能都在共享 PVC 上（系统技能部署时从仓库同步、应用只读）、项目删除不伤真身；staging→rename 原子更新；`requires` 安装时 `LookPath` 检查；**2026-10-28 第十四轮**：新增工具上传写面（`GET`／`POST`／`DELETE /api/tools`，单文件、文件级校验、不执行不探测），工具根 `<tenant>/tools` 按租户常开（所有角色含普通子代理可用、`bin` 前置进 `PATH`），技能根仍证据收窄——缺 `ffmpeg` 团队自己补，不必等运维；**2026-10-28 第十五轮**：bash 围栏放开出站网络（D37，租户 MCP 一并生效），`use_skill` 返回时按 `requires` 现查并在 `<skill>` 标签给 `missing`（D38，不阻断、只提示上传）；子进程 `PATH` 只留围栏读得到的目录，围栏外解释器报 `command not found` 而不是 EPERM（D39）；帧与 runlog 补 `toolCallId`。Linux 沙箱单独 loop。待拍项见该篇 §9。
  - **B4 已落**：`read_skill_file` 换真身——资源根内解析 `path`（拒绝对路径与任何一段 `..`，`EvalSymlinks` 后判包含，软链越界同 `116114`），入口 `SKILL.md` 用 `os.SameFile` 认出并指向 `read_skill`，目录回不递归条目列表，文件与正文同一条上限（超 64KB／16,384 token 报 `116115`、不带部分内容）；`GET /api/runs/:id/skills` 改从 runlog 真派生（`toolCallId` 配对、`seq` 排序、`path` 只在 `read_skill_file` 行）；落点 `skilltools.go`、`skills.go`、`server.go`、`auth.go`、`skillresource_test.go` 
  - **B5 已落**：`run_tasks` 加 `skill_name`（`TaskCreate` 按本 run 最近一次 `use_skill` 盖戳；`read_skill` 不盖）；`taskBoardView` 每行带「（技能：名字）」（`TaskList`/写回执/`kind=task` 帧同源）；task 帧加顶层 `skillName`；落点 `tasktools.go`、`skillbox.go`、`types.go`；契约字节用例 22。
  - **B6 已落**：`TaskList` 读侧拼「上一场」（未完成行 + 说明；全完成一行提示），写回执与 task 帧不带；run 装配按看板 `skill_name` 把技能根补回 bash 盒子（续跑查本 run、新 run 查上一场，逐项重判）；落点 `tasktools.go`、`skillrestore.go`、`worker.go`；契约字节用例 23。
  - **B7 已落**：正文用完让位（D33）——`skillslim.go` 从行序算「更晚的地方建过 `TaskCreate`」的 `read_skill`/`use_skill` 结果，`slimSkillBlocks` 每枪在 `BeforeModelRewriteState` 最上面把正文换成 `<skill name="…" folded="true" reload="read_skill" tasks="见看板"/>`（state 与 base 一起改，`-compact-window=0` 也执行）；fold 转录写 marker、trim 不进预算与还原队列；runlog 仍是全文。
  - **B8 已落**：`skillops.go` 技能记录块（`<!-- tako:skill-ops v1 -->`，用过/看过两组，旧摘要继承 ∪ 本次提取，与 file-ops 块并排钉摘要末尾、同一套三档收口）；trim 对 `<skill>` 块整块替换；摘要里不写正文、不写看板任务号。契约字节用例 24。
  - **C1 已落**：`skillinstall.go` 安装/更新/删除——multipart zip/tar.gz（按魔数判格式），staging 内解包校验（zip slip/软链/层级/文件数/总字节/正文上限），锁内只搬目录与写行（旧目录进 `.trash/<name>-<ts>`）；同名冲突 install 用 `skillNameTaken`（同桶也算）、update 用 `nameTakenInView`；`DELETE` 同事务删 `skill_rows` 与 `skill_disables`；`POST /api/skills/install`（201）、`POST /api/skills/:name/update`（200）、`DELETE /api/skills/:name`（`{"status":"deleted"}`），写面只给 owner/admin。契约字节用例 25。
  - **C2 已落**：`skillsource.go`（来源串／`npx skills add` 命令串的严格解析：只认 `owner/repo`、`@ref`／`#ref`、`tree/<ref>/<subpath>`、GitHub/GitLab/归档直链；命令用自写分词器，不执行 npx，拒绝 `;\|<>`$()` 与换行）＋ `skillfetch.go`（原生抓取：拨号前解析并校验 IP、直接拨已验证 IP、禁代理、重定向 ≤5 跳每跳重验、拒回环/私网/`100.64.0.0/10`/元数据地址；GitHub 走 `codeload.github.com/<o>/<r>/tar.gz/<ref\|HEAD>`，GitLab 先查 `default_branch`）＋ `skillresolve.go`（`POST /api/skills/preview`、来源安装 `POST /api/skills/install` 的 `{source}`／`{command}` 分支；歧义 116108 带 `data.skills`）；仓库归档容忍 PAX 头与非普通文件（上传仍拒）、frontmatter 名优先于目录名（只警告）、多行／折叠式 frontmatter 与 `requires:` 块序列；契约字节用例 26。
  - **C3 已落**：对话内安装 HITL（D20/D24）——`skillask.go` 新建，`skill_install` 只提议（解析 → `.staging` → `run_questions(kind=install)` 行 → `kind=question` 帧 → 挂起），approve 由答案端点 CAS 赢下后由程序装盘（重新校验 staging 路径、重扫候选、同一把锁、删 staging、发 `skills_changed`），cancel/过期/未知三种收尾文本；角色闸在 `answerQuestion` 里按「可读 run + `roleRank>=admin`」判（viewer 403 `111203`，不走只放 owner 的 `denyRunWrite`）；续跑不重装；`Store.PublishEvent` + 事件词表新增 `skills_changed`（doc/46 §7.6）；契约字节用例 27（`declared_not_asserted`，活体字节在 19v6-04 用例 27）。
  - **C4 已落**：`web/src/SkillsView.vue`（列表／描述折叠／详情抽屉／上传／删除确认／invalid 区／重扫；按 doc/51 浅色皮肤）；导航新增「技能」（`Page` + `App.vue` 模板分支）；`api.ts` 技能类型与调用、`mutation.ts` 事件类型加 `skills_changed`、列表收到事件自动重拉。同拍补 `PATCH /api/skills/:name` 的服务端半（`SetSkillDisabled` 幂等写/删 `skill_disables`、回 `data.skill`、发事件、admin 闸），E2 收剩余口径与契约用例。`npm run typecheck`／`build` 绿，活体浏览器验收（列/详情/开关/上传/删除/重扫）。
  - **C5 已落**：`web/src/SkillsView.vue` 安装入口收成一个输入框＋「预览」（来源串／整条 `npx skills add …`／本地包 multipart），预览卡列全部候选（名字、描述、`字节 · 文件数`、依赖、已选✓／未选○）与 warnings；`web/src/SkillInstallCard.vue` 新建，只按 `kind=install` 的 `args` 渲染来源/ref/候选全表/选中集/「本会话未出现」提示，`owner`/`admin` 才出「安装」「取消」，其他角色只看到「已提交，等管理员确认」；`web/src/App.vue` 输入区与历史区共用这张卡（历史区无按钮），对话页工具卡 `use_skill`/`read_skill`/`read_skill_file`（按 `toolCallId` 配对、失败显示结构化 message）；`web/src/chat.ts` 的 install 行带 `answer` 复述；服务端 preview 补 `selected`（与执行同一套默认）与候选 `files`，`questions` 列表只对 install 行回 `answer`。
  - **D1 已落**：`requires` 从「存着」变成「三处同源地用」——`use_skill` 成功标签多两个属性 `requires="…" missing="…"`（`read_skill` 逐字节不带；`missing` 调用那一刻现查、不阻断），列表/详情的 `missing[]` 同源现算，新端点 `GET /api/skills/:name/check` 回 `{dependencies:[{name,found,path?}],checkedOn:"host"}`（安装/更新响应用同一形状）；子进程 `PATH` 与沙箱 profile 共用 `sandboxReadRoots`（`subprocesspath.go` 逐段 `EvalSymlinks`＋保序去重），围栏外解释器报 `command not found` 而不是 `Operation not permitted`，检查说找到的路径与 bash 解析到的是同一个；落点 `sandbox.go`、`subprocesspath.go`、`skilldeps.go`、`bash.go`、`skilltools.go`、`skills.go`、`skillinstall.go`、`server.go`、`web/src/{api.ts,SkillsView.vue}`；契约字节用例 28（+ 用例 25 形状改动），单测 `subprocesspath_test.go`／`skilldeps_test.go`。
  - **E1 已落**：manager 规格的 `skills:`／`exclude_skills:`（parse 层同写拒载；`skills: []` 靠指针非 nil = 一个都不要）落成 `tenant_agents`／`agent_defaults` 的 `skill_policy` 列，JSON 面 `{"mode":"allow\|exclude\|inherit","names":[…]}`（agent 读写与导入认 `skillPolicy`）；作用域在四处解析时点生效——装配期目录过滤、`read_skill`／`use_skill` 共用的 `loadByName`、`read_skill_file`、D35 看板恢复；范围外名字与「表里没有」同回 `116001` 同字节；普通子代理写 allow／exclude 在入口 400 `111002`（JSON 与 md 导入同判），出厂规格 seed 时日志拒载，显式 `inherit` 放行；落点 `agents.go`、`product_store.go`、`product_api.go`、`skills.go`、`profile.go`、`worker.go`、`skilltools.go`、`skillrestore.go`、新文件 `skillscope.go`，测试 `skillscope_test.go`／`agents_test.go`；活体抓到 `UpdateAgent` 漏写 `skill_policy` 并补列＋回归测试；契约字节用例 29。
  - **E2 已落**：禁用收口成可撤销、按租户、不被吞的开关——`PATCH /api/skills/:name` 只写 `skill_disables`（false = FirstOrCreate、true = Delete，两方向幂等），不碰 `skill_rows`、不碰盘；目录装配与 `read_skill`／`use_skill`／`read_skill_file` 读同一张禁用表（禁用后目录无它、调用回 `116107`），正在跑的 run 盒子不回缩；写面 `owner`／`admin`（viewer 403 `111203`、未登录 401 `111102`）；禁用/恢复各发一条 `skills_changed`，字节按 doc/46 §7.6 `{seq,type,id,at}`（**台账原写的 `{action,name}` 作废**——action 是状态，事件带状态会诱导客户端就地改副本而不重拉）；`DELETE` 同事务清禁用行（重装同名回 `enabled:true`，行为可证）；落点 `skills.go`、`events.go`、`skilltools.go`、`web/src/SkillsView.vue`；验收原语新增 `invite_viewer` 与 `tokenVar`（「有身份但角色不够」不能用 401 代替）；契约字节用例 30（15 步）与 `19v6-04` 同号散文，core 活体 93/93。
  - **F1 已落**：工具上传写面 `GET`／`POST`／`DELETE /api/tools`——工具根 `<tenant>/tools/<name>/bin/<name>` 不进表（列表即扫盘，跳过 `.` 开头）；128MB 上限 413 `116118`、名字白名单＋预留名＋空文件 400 `116117`、`ReserveStorage` 额度 429 `113001`、staging→`.trash`→rename 与 C1 同一把锁；写入只给 owner/admin、列表全员可读；删除先过白名单（`..` 拼成租户根）、不存在 404 `116119`；成功发 `tools_changed`；落点 `toolroots.go`；契约字节用例 31（19 步），core 活体 138/138
  - **F2 已落**：工具根对所有角色常开（含普通子代理）——`<tenant>/tools` 整棵进 profile 只读白名单（写仍只在项目根）、每个 `<name>/bin` 前置进子进程 `PATH`（跳过 `.` 开头、与宿主 `PATH` 同一套 `sandboxReadRoots` 过滤），依赖检查同走这条；`which hello` → 工具根、`which python3` → 宿主；子代理跑 `hello` 成功而 `cat <技能根>/SKILL.md` 被拒；run 中覆盖后下一枪即新版、`DELETE` 后 `command not found` 而 run 仍 complete；落点 `sandbox.go`、`subprocesspath.go`、`bash.go`、`skilldeps.go`
  - **F3 已落**：工具区前端 `web/src/ToolsView.vue`（列表带「被技能引用」、上传、同名覆盖确认、删除确认、无检测按钮），导航与路由接进 `App.vue`；技能详情每个缺失依赖旁「上传 <名字>」跳到工具区预填；`api.ts` 加三个端点封装，`mutation.ts` 补 `tools_changed` 事件类型，`ConfirmDialog` 加 `tone`／`busyText`；浏览器全流程验收 + `npm run typecheck`／`build` 绿
  - **G1 已落**：`.staging`／`.trash` 的 24h 清扫（`internal/runengine/tempsweep.go`，`tempDirTTL` + `sweepTempDirs(root, now)`）只在已有的锁内跑——技能安装／删除／租户重扫／全量重扫（每个根各清一次）、工具上传／删除；技能根与工具根同一规则，启动时不扫盘、失败只记日志（`TestSweepTempDirsByMtime`／`NoDirs`）。活体：两个根各造 25 小时前与刚建的条目 → 一次 `rescan`（技能根）与一次工具删除（工具根）之后旧条目消失、新条目留下；`rescan` 对账：造目录 → `added` 有它、删目录 → `removed` 一次、再扫 `removed:[]`、表里无重复行；并发装+扫三轮技能都不丢

- **54** [运行级 OTel 追踪](54-运行级OTel追踪.md) ✅（已落地，2026-10-31；**2026-12-03 唯一出口火山云 APMPlus**）
  - 落点：`yk-tako-eino/internal/observability/`（装配／内容序列化／开关）、`internal/runengine/{trace.go,trace_run.go,worker.go,journal.go,recall_composer.go,compact.go,server.go}`、`cmd/yktako/main.go`、`.env`（`TAKO_APMPLUS_*` + 内容开关）
  - 按 **OTel GenAI 语义**写 span，走 **OTLP/gRPC** 上报 **火山云 APMPlus**（`TAKO_APMPLUS_APP_KEY` 装进 `X-ByteAPM-AppKey` 头；`TAKO_APMPLUS_ENDPOINT` 默认 `apmplus-cn-beijing.volces.com:4317` 明文；APP_KEY 缺 = noop；APMPlus 无脚本读回 API，逐 span 落库靠 trace-check 探针 + 控制台人工抽验）。run 根 `invoke_agent yktako`、HTTP 入口、`chat`／`execute_tool`、以及 `tako.step.{quota,workspace,history,recall,compact,finalize}`；步骤摘要另写 `tako.observation.input/output`（原名 `langfuse.observation.*`，2026-12-03 改名；召回步骤 output 默认带注入块真产物、内容开关可关，其余步骤纯摘要）。内容开关 `OTEL_INSTRUMENTATION_GENAI_CAPTURE_CONTENT`（默认 `SPAN_ONLY`）。**2026-12-02**：退役 CozeLoop 出口与 `cozeloop.span_type`（该后端已不可用）。**2026-12-03**：退役 Langfuse 出口（凭据读取、exporter、Basic 头均删除）。同日补 **APMPlus AI 视图伴生键**（照官方 `eino-ext/callbacks/apmplus` 约定：resource `apmplus.business_type`、`gen_ai.span.kind`、`gen_ai.response.model`、旧名 tokens、`gen_ai.session.id`、入口旧版 http 键；`execute_tool` 改 CLIENT）——详见 doc/54 §2.7。

- **56** [Agent 测试与基准选型（方案·部分落地）](56-Agent测试与基准选型.md) 🔶（G1 已跑完出数，两臂配对 11-01，k=5 基线 11-02）
  - 落点：`scripts/bench/`（`row.schema.json` / `arms/tako.py` / `arms/dsh.py` / `judge.py` / `cases/gaia_l1_25.json` / `slice.py` / `run_bench.py` / `pricing.json` / `check-schema.sh`）；回填 `scripts/eval/`（doc/83-场景化Eval方案）仍未施工；不改 `internal/runengine/`
  - 2026-10-31 立项。11-01 第一批落地：把「测谁」钉死（**公开基准测的是模型 + 它自带的 harness，不是 tako**），并落纸**可比性协议**（doc/56 §4.7：受试者=runtime、钉死的变量、答案抽取规则、官方 scorer 三支、报告必带口径字段、三条禁语）。GAIA 验证集 L1 的 25 题纯文本切片是**唯一现在能直接跑 tako** 的公开基准——切片**只入配方 + `slice_hash`**（题面/答案/task_id 不入库，依据 GAIA 条款），判定器内置官方 scorer 三支并有 `--selftest` 对照官方源码；**GAIA 25 题已实跑两轮单臂并出报告**（题面本身 2/25；题面 + 尾句 21/25——差的全在「答案长什么样」，口径钉死见 doc/56 §4.8）；**同日装上 dsh 臂并跑出两臂配对**（tako 22/25 vs dsh 20/25，都过 18、只有 tako 过 4、只有 dsh 过 2——但同臂隔一小时重跑的逐题分歧率 28% 比两臂之间的 24% 还大，即换 harness 的影响不如重跑一次，**所以这轮不给两臂排名**，见 doc/56 §4.9）；pi 臂未装；**11-02 凌晨 k=5 首轮基线跑完**（tako Pass@5 24/25 · pass^5 20/25，dsh 23/25 · 14/25，配对 pass^5 为 都过 13 / 只 tako 7 / 只 dsh 1 / 都没过 4；基线落 `scripts/bench/baselines/gaia.json`，只存 task_id 短哈希，见 doc/56 §4.10），三臂并排留到下一轮；SWE-bench 先在 Linux 服务器用 mini-swe-agent 跑 25 题作**模型基线**（C2，明确不叫 tako 分数），tako 级要补引擎镜像与 bash 容器后端（G4，容器当围栏，见 §5.5）；HumanEval/MBPP/LiveCodeBench/AgentBench 不作 tako 测试；τ-bench/Claw-Eval 不移植环境，只借 pass^k、终态断言、安全一票否决回填 doc/83-场景化Eval方案；另借 pi `packages/evals` 的 A/B 对照协议（case × 两臂 × 重复 → 配对 lift，只借协议不移植 vitest 栈，§6.5/G5），Eino 开源仓无 eval 包可接。**CI 门禁仍只认确定性断言**（L0 快闸 / L1 契约 / L2 doc/83-场景化Eval方案 K/S 组）

- **57** [网络抓取（`web_fetch`）](57-网络抓取.md) ✅（2026-11-01，A1–A3）
  - 落点：`internal/runengine/{webfetch.go,webfetch_test.go,worker.go,fileops.go,search.go}`、`agents/researcher.md`
  - 父池加 `web_fetch`：按调用方厂商选择器走 DeepSeek `/v1/tools/fetch`（只用 `deepseek` 一行，其他厂商直接报错）；整页 Markdown 落盘 `.tako/fetch/`，工具只回描述段；researcher 走继承自动拿到，coder 白名单不动

- **58** [读分页与输出留存](58-读分页与输出留存.md) ✅（2026-11-01，A0–A8）
  - 落点：`internal/runengine/{readwindow.go,filetools.go,bash.go,bashspill.go,notes.go,product_api.go}`、`internal/runengine/{filetools_test.go,bashspill_test.go}`
  - 两处「拿不到就永远拿不到」的收口：`read_file` 改**分页读**（入参 `path`/`offset`/`limit`，`head`/`tail` 删掉；每页 2000 行 / 50KB / 单行 2000 字符；页脚恒带总行数与下一个 `offset`；「超 200KB 直接报错」撤掉，长文件读得到中间）；`bash` 改**留尾 + 全文落盘 + 回路径**（每流 64,000 字节尾窗；全文落 `.tako/bash/<runId>/<seq>.out`，64MB/流，**装不下全文就删文件、不报路径**；回执行给路径；30 天清扫，每次 bash 调用前触发）。四个 API 的请求／响应字节不动；`POST /api/dev/workspace/read`（A0）让 read 的模型侧字节可 curl 逐字断言

- **59** [工具调用可见性](59-工具调用可见性.md) ✅（2026-11-01，A1–A2）
  - 落点：`web/src/{chat.ts,App.vue,api.ts}`（前端零后端改动）；2026-11-03 分段补记同批动 `internal/runengine/{store.go,pgstore.go,types.go,waittools.go,questions.go}` 与契约测试
  - 对话页把**每一次**工具调用画成工具卡（帧与 runlog 两条路径、按 `toolCallId` 配对）：删掉「只认技能三件」的白名单；摘要行 + 展开看参数／回执原文，失败按「错误：」前缀标「失败」，参数 2,000 / 回执 8,000 字符截断；初始窗口与翻页加了「回执找不到同批调用行就往前扩一页」的取数规则。翻掉 doc/52 C5 的窄口（卡片机制保留、筛选去掉），子代理行带 `agent` 前缀。**2026-11-03**：等人工具边界开始把正文切段（runlog assistant 行 payload `segments`），问题卡与答案气泡可按真实先后排开；普通工具调用仍只分「卡片在上/在下」两块

- **60** [前端多会话并发](60-多会话并发.md) ✅（2026-11-01，A1–A6；2026-12-05 后台实例的跟法变了）
  - 落点：`web/src/{App.vue,chat.ts,chatpool.ts}`、`web/test/chatpool.test.ts`、`web/e2e/{multisession,run-stream}.spec.ts`（后端零改动、契约字节零变化）
  - 前端从「全局一个 `useChat()`」改成「每个打开过的会话一个实例」：切走不打断轮询，草稿／排队消息／游标随会话保留；空对话在输入区可选项目落点、侧栏项目行「＋」可直接开新对话；删除／换租户／上限 8（只淘汰已持久化、不在跑、没草稿的实例）收口；侧栏「运行中」先用本 tab 的 `busy` 本地信号，刷新/跨端的运行状态留 P1（列表接口加 `liveRunId`）。**2026-12-05 起后台实例不再跟帧**（doc/31 §11.2）：只让激活实例挂流，后台实例每 2 秒查一次会话状态、被切回时从第 1 帧重放

- **61** [并发控制设计](61-并发控制设计.md) ✅（2026-11-03，设计说明，无新增代码）
  - 落点：`internal/runengine/{pgstore.go,store.go,redisstore.go,filefp.go,filetools.go}`
  - 解释「为什么不需要分布式锁」：互斥下沉到存储层原语（唯一索引 + 租约 + 行锁 + flock），核心路径无共享可变状态；含与应用层分布式锁的对比及适用边界。文件写入的读者完整性、多副本与长任务隔离后续方案见 `doc/71`，不把待点头方案当现状

- **65** [记忆双模式（`pipeline` = PG 两层 + 统一抽取代理 + Redpanda；`markdown` = `USER.md` / `MEMORY.md` 同步直写）](65-记忆两层方案.md) ✅（**2026-11-10 落地**；**2026-12-07 §4.7 改写**：抽取代理从三段流「抽 → 筛相关 → 裁决」换成七步「按预算切段抽取 → 去重 → 读全量候选 → 切块 → 逐块裁决（item 不消费、已变更行进下一轮）→ 收尾补 insert → 一个事务写库」；输入侧不再截断，预算 = `-memory-window` 声明的窗 × 占用率 0.5（未声明按参考窗 65536），太大只拆或明确失败）
  - 落点：`internal/runengine/{memory.go,memory_pipeline.go,memory_queue.go,memory_search.go,memory_store.go,memory_types.go,memory_mode.go,memory_dispatch.go,memory_markdown.go,memory_migrate.go,memory_write.go,memory_text_guard.go,atomicfile.go,notes.go}`、`cmd/yktako/main.go`（`TAKO_MEMORY_MODE`）；`scripts/acceptance/memory_*.sh` 六件活体；演进记录见 `doc/log/2026-11-09-记忆两层方案演进.md`（非方案）
  - 两种模式是独立运行形态，不是同一管线的两个存储后端。`pipeline`：`memory_items` 两层（resident/recall）+ Redpanda 按会话分区派工 + 消费者三段流抽取（抽条目 → 全量筛候选 → 终局动作）+ 每回合 BM25 召回 + `search_memory` 现实时点回放与历史链；`markdown`：master 用 add/replace/remove/batch 同步维护两份文件，不启动抽取/MQ/BM25
  - 同批统一：取消记忆管理面与管理 API；inrun 由 master 登记 `targetLayer`，postrun 永不写常驻；证据时间取 `source_run_id + source_seq → runlog_entries.created_at`；项目删除按 `scope='workspace'` 清记忆、保留 `user` 行（[doc/37](37-删除与档案清理.md) D-l 同批落地）
  - 可靠性与并发：Redpanda 按 session 分区 + consumer group，PG `memory_jobs` 仍是状态真源，DB 前置条件保证 postrun 不越过未完成 inrun，对账器兜住漏投与崩溃；写事务用 workspace advisory lock；候选全量扫描但按 token 分批，不设 150 行上限；写幂等用持久化 job/批次身份，不用正文去重
  - Markdown 写入只给 master，锁内重读 + 操作式修改 + 同目录临时文件原子 rename（`atomicfile.go`）；多副本用 PG advisory lock 协调。Rakazo 的真实内置存储已核为 PG document + revision，Hermes 才是纯文件参照
  - 验收：观测口与守卫字节在 `expected.json` 用例 35–38 + 快闸 `TestContractMemoryObserveBytes`；活体六件——pipeline_live 20/20、markdown_live 26/26、migrate_live 42/42、file_race 11/11、project_delete 9/9、redpanda_crash（真 broker kill -9 补投与 A→B→A 不被吞）；[doc/29](29-长期记忆.md) 线一被本篇取代、线二仍现行

- **70** [多 Agent 编排与持久 Task：第一版方案](70-多Agent编排与Task/03-第一版方案.md) ✅（**2026-11-10 施工+活体验收，commit `9b31baa`**）
  - 落点：`internal/runengine/agent_task_{api,delivery,graph,runner,scheduler,store,tools,types}.go` + `auth.go`（117xxx 码，[doc/40](40-响应信封统一.md) §4.2c）+ `events.go`（`agent_tasks_changed`／`agent_orchestrations_changed`，[doc/46](46-变更同步与事件通道.md) §7.7）+ `cmd/yktako/main.go`（`-task-interval`）；`web/src/TasksView.vue`（任务页）；活体 `scripts/acceptance/agent_task_{single,busy,dag,crash,two_replicas}_live.sh` + `agent_task_live_lib.sh`；方案集与调研入口见 [doc/70 README](70-多Agent编排与Task/README.md)
  - 2026-11-09 立项收束 V1，2026-11-10 一次施工完成：一件可持久、执行、通知、停止与显式恢复的 Task（独立执行 session，恢复复用 doc/30 的同 run epoch+1 接管），加「初始 DAG 整组原子创建 → 并行推进 → 依赖满足后 C 汇总 → 失败阻断传播 → 整组单次交付」。四张表（`agent_orchestrations`/`agent_tasks`/`agent_task_links`/`agent_notifications`）+ 模型工具 `delegate_task`/`create_orchestration`/`submit_task_result` + 八端点；V1 固定节点内容、执行者与依赖边，Goal 驱动的动态改图留作下一版
  - 验收：单测全绿（图校验/事件/产出归一/依赖失败传播钉子）；活体五场 single 24/24、busy 14/14、dag 22/22、crash 20/20、two_replicas 13/13；浏览器走查停止链与恢复链、交付一次审计（来源会话 17 组各恰一条 `orchestration_finished`）；施工期契约缺口修复已回填 doc/40 §4.2c 与 doc/46 §7.7
  - 与现行文档的边界：doc/25、doc/39 的同步子代理与 wire 档案不因此改变；doc/41 的 `run_tasks` 仍是一场 run 内的看板，与本 Task 不能混名；doc/71 长任务 worktree 是独立方案，V1 不做并行仓库合并

- **71** [文件写入竞争：短写入互斥、版本校验、原子替换与长任务隔离](71-文件写入竞争.md) 🔶（**短写入三件套 2026-11-10 落地；长任务 worktree 归 doc/70 未开工**）
  - 落点：`internal/runengine/{filefp.go,filelock.go,atomicfile.go,filetools.go}`；长任务编排便签归 `doc/70`
  - 2026-11-09 立项。把锁、版本校验与原子 rename 分到三类故障：写者同时写、依据旧版覆盖、读者看到半截；整文件 `write_file` 保留 run/agent 级读取基准，局部 `edit_file` 与条目 Memory 在锁内按内容操作，不额外背整文件 map
  - **已落地（2026-11-10）**：目标短写入链 = 锁内校验/操作（PG advisory lock，`filelock.go`）→ 同目录临时文件 → 原子 rename（`atomicfile.go`）→ 刷新基准；读者不排队，写者仍排队。`write_file`／`edit_file` 与 Markdown 记忆文件共用一条写盘路。活体 `memory_file_race.sh`（两台隔离引擎：串行、版本拒绝、原子读、kill -9 释放，11/11）
  - 参考核查：Kimi 的 ToolAccesses 调度器只覆盖当前工具批次，Tower 用 worktree；Hermes 普通文件确有跨 subagent 的读取版本与同路径锁，但主要是进程内；Rakazo 的 expectedRevision + Serializable 只直接适用于 PG 文档。doc/61 仍是当前机制说明，doc/65 链接本篇消费文件写入原则

- **72** [多 Agent 编排下一阶段：有界修订、Task HITL 与事件驱动](72-多Agent编排下一阶段.md) ✅（**2026-11-11 施工+活体验收，commit `a5a9a5e`**）
  - 落点：`internal/runengine/agent_task_{revision,revision_api,attention,scheduler,delivery}.go` + `questions.go`（`expires_at`／115102）+ `events.go`（`tk:agent-task-wake`）+ `cmd/yktako/main.go`（`-task-input-timeout`）+ `web/src/{App.vue,TasksView.vue,api.ts}`；活体 `scripts/acceptance/agent_task_{revision,hitl,attention,wakeup}_live.sh` + `expected.json` 用例 51–54（人读版 [19v6-04](19-v6/19v6-04-验收-curl.md)）
  - 2026-11-11 成文并补可靠性边界。四条范围：有界计划修订（追加／替代未来工作、图版本防过期、累计 32 节点／32 次修订、版本时间线）、Task 内 `ask_user`（每 Task 自己的 PG 问题队列、question ID 回答与同 run 续接、可配置截止时间 + `input_timeout`）、左侧任务展开与“需要我处理”（待答／计划决策／中断／交付失败，复用账号级 SSE，不建未读表）、Task 调度事件唤醒 + 默认 30 秒 PG 对账。doc/70 V1 仍是固定 DAG 真源
  - 验收：契约 51–54 逐字节；活体 revision 68/68、hitl 48/48、attention 39/39、wakeup 14/14；V1 五场回归 single 24/24、busy 14/14、dag 22/22、crash 20/20、two_replicas 13/13；浏览器走查左侧四类处理项、点入抽屉、答后/继续后消失、刷新重建与修订时间线（doc/72 §11.6）。施工期发现并修掉 V1 交付通知消费的两处真实缺陷（忙通知恒占队首、已终止通知永留 pending），回填 doc/72 §8.2 与新增两条单测

- **73** [协调通知与交付恢复](73-协调通知与交付恢复.md) ✅（**2026-11-11 施工+活体验收**）
  - 落点：`internal/runengine/agent_task_{delivery,recovery,scheduler,store,runner,types,api}.go` + `agent_task_attention.go`、`auth.go`（117003/117109/117110）、`pgstore.go` 与 `store.go`（`expireDeadSessionRunsTx`）、`worker.go`/`agent_task_scheduler.go`（RunEnd 与调度对账）+ `web/src/{App.vue,TasksView.vue,NotificationRecovery.vue,api.ts}`；活体 `scripts/acceptance/agent_task_delivery_recovery_live.sh` + `expected.json` 用例 55–56（人读版 [19v6-04](19-v6/19v6-04-验收-curl.md)）
  - 2026-11-11 成文并同日落地。区分 DAG 执行失败与来源 session 交付失败：down／interrupted 走原 run、epoch+1 显式续跑；error／stopped 保留历史并由人工创建同一通知的新处理 run；`resultRevision` 管结果版本、`lease_epoch` 管执行权、当前 claim run 管通知收尾。补通知 failed 状态、每次处理 attempt 审计、RunEnd 与慢速对账同一收尾、结果摘要与文件路径定位、交付只读工具面及双副本防重
  - 验收：契约 55–56 逐字节（`assert_contract.py` 344 条）；活体十场 109/109，doc/72 的 attention/revision/hitl/wakeup（39/68/48/14）与 V1 五场回归（single 24、busy 14、dag 22、crash 20、two_replicas 13）全绿；`spotcheck.sh` 37/37。施工期修掉「崩溃留下的中断 run 卡死后续认领」的收敛缺陷（认领／重试先跑与 `AcquireRun` 同一条过期行扫尾）

- **74** [并行任务工作区隔离](74-并行任务工作区隔离.md) ✅（已落地 2026-11-12）
  - 落点：`internal/runengine/workspace_{provider,engine,git,directory,result,publish,verify,view}.go` + `agent_task_artifact.go`（artifact / retry-publication）+ `agent_task_{graph,api,tools,scheduler,runner,store,types,attention}.go`、`worker.go`、`sandbox.go`/`bash.go`/`bashspill.go`、`store.go`/`pgstore.go`、`auth.go`（117111–117113）、`server.go`；前端 `web/src/{TasksView.vue,App.vue,api.ts}`；活体 `scripts/acceptance/workspace_{git,directory,publication,crash}_live.sh`
  - 2026-11-11 按责任边界重写。Task／DAG 永远通用；**LLM 决定节点、依赖与隔离需求，WorkspaceProvider 按真实项目选择 Git 或非 Git 目录实现，引擎调用 Provider 创建现场并协调执行与发布，system prompt 只指导模型配合**。默认 shared 不变
  - Git 只在已有仓库、需要持久修改并合回项目时启用；非 Git 由 DirectoryProvider 完成目录副本、文件变更清单、冲突与发布恢复。PG 不保存 branch／commit／repo path／worktree path／文件哈希；Provider 状态与不可变结果在共享持久卷
  - 验收：活体四场 git 51／directory 42／publication 34／crash 57 全绿；契约用例 57–59 逐字节、用例 60 登记 declared_not_asserted（模型与真实现场场景由活体判红）；既有 70–73 回归（single 24、busy 14、dag 22、crash 20、two_replicas 13、revision 68、attention 39、hitl 48、wakeup 14、delivery_recovery 109）与 `spotcheck.sh` 37/37 全绿；浏览器走查隔离标识／发布面板／验证失败／受阻后重新发布闭环

- **75** [目标重规划与继任编排组](75-目标重规划与继任编排组.md) ✅（**2026-11-12 立项／施工，2026-11-13 活体验收与文档收口**）
  - 落点：`internal/runengine/agent_task_{successor,handoff,tools,api,store,scheduler,types,delivery,runner}.go` + `project_layout.go`（继任组目录）+ `auth.go`（117004／117114／117115／117116）+ `server.go`（`POST /api/orchestrations/:id/successors`、`GET /api/orchestrations/:id/handoff`）；前端 `web/src/{TasksView.vue,api.ts}`；活体 `scripts/acceptance/goal_replan_live.sh`（124 条）、`goal_replan_crash_live.sh`（46 条）+ `expected.json` 用例 61–63（人读版 [19v6-04](19-v6/19v6-04-验收-curl.md)）
  - 2026-11-12 立项、2026-11-13 与 doc/76 合并一个施工包落地。先判断目标可行性（`goalAssessment.outcome == feasible` 才建组），再决定 doc/72 同组修订或创建继任编排组；不可行／不确定时告知或问用户，不盲目新建。继任组写 `successor.json` + `handoff.md`（frontmatter 机器读、正文给人读，记 replanOf／原因／复用引用／深度），按 `(taskId,resultRevision)` 复用旧组不可变结果；深度上限 8、原组先收口、预算不重置、外部副作用不自动重放
  - 明确不做跨组调度依赖边、无限重规划、多继任组竞争与 Git 字段入 PG；验收含同组修订、继任复用、不可行、不确定、并发（两副本一条继任行，202／409 117114）、预算、副作用与 `kill -9` 崩溃（`preparing` 不调度、重启后继续）

- **76** [项目内容目录与运行资源容器](76-项目内容目录与运行资源容器.md) ✅（**2026-11-12 立项／施工，2026-11-13 活体验收与文档收口**）
  - 落点：`internal/runengine/project_layout.go`（容器路径与 `layout.json`）+ `scope.go`／`worker.go`（工作现场落 runtime）+ `media*.go`／`bashspill.go`／`webfetch.go`／`websearch.go`（运行资源根）+ `memory_markdown.go`／`memory_migrate.go`（项目记忆在 `runtime/memory/`）+ `workspace_{provider,engine,git,directory,result,publish,view}.go`（最终结果发布进 `content/`）+ `filetools.go`／`product_api.go`（删除回 `cleanup=done|pending`）+ `pgstore.go`／`store.go`（`project_cleanups`）+ `archive_sweep.go`／`tempsweep.go` + `cmd/yktako/main.go`（`-migrate-project-layout`）；前端 `web/src/{ProjectsView.vue,api.ts}`；活体 `scripts/acceptance/project_layout_live.sh`（36 条）、`project_layout_migration_live.sh`（51 条）、`memory_project_delete_live.sh`（10 条）+ `expected.json` 用例 58／60
  - 2026-11-12 立项、2026-11-13 与 doc/75 合并一个施工包落地。`workspaces/<wid>` 成为项目资源容器：用户只看 `content/`，异步工作区、不可变结果、临时文件、媒体与项目记忆归 `runtime/{orchestrations,tmp,media,memory}`；shared 是同组共享工作现场，isolated 是每 Task 独立现场，两者中间结果都不直接写 content，最终才发布（共享组同样发布，doc/76 §10.5）
  - 存量迁移走离线命令的复制 → 校验 → 原子切换，旧布局项目在 HTTP 层直接 409 `117116`；删除清整个项目容器但不误删租户技能／工具、系统技能与用户记忆，容器删除失败回 `cleanup=pending` 由 `project_cleanups` 补偿；没有临时实现或过渡开关。用户级 skill／plugin 本期不做

- **77** [对话页右侧任务面板](77-对话页任务面板.md) ✅（**2026-11-13 落地**：`web/src/App.vue`、`web/src/TasksView.vue`，无后端改动）
  - 落点：`web/src/App.vue`（对话页布局与面板壳）、`web/src/TasksView.vue`（`embedded` 嵌入模式）；无后端改动、无契约字节变化
  - 病灶：Task 在后台异步执行，而可观察面只在「任务」页；用户看状态、答 Task 提问、做计划决策都要离开对话再回来。面板把当前项目的 Task 列表与「需要我处理」放到对话页右侧，点行复用任务页同一个详情抽屉；范围是**当前项目**而非当前会话
  - 不改 Task 的存储、状态机、调度与 API；移动端（≤860px）不出现面板，仍走左侧「任务」入口。**§3 第 4 条（Todo 不进面板）已被 [doc/78](78-对话页右侧工作区与改动文件.md) 取代**；**§3 第 1 条（不按会话过滤）与 §4.2 已被 [doc/80](80-任务列表按会话过滤.md) 取代**

- **78** [对话页右侧工作区与改动文件](78-对话页右侧工作区与改动文件.md) ✅（**2026-11-13 落地**：`internal/runengine/runviews.go`、`web/src/ChatDock.vue` 等，契约用例 65）
  - 落点：`internal/runengine/{runviews.go,runviews_test.go,server.go,contract_test.go}`、`web/src/{App.vue,api.ts,ChatDock.vue,WorkspaceTree.vue,WorkspaceFileView.vue,RunTodoPanel.vue,RunChangedFiles.vue}`、`scripts/acceptance/expected.json`（用例 65）、`doc/19-v6/19v6-04`、`doc/40`（端点表）
  - 把 doc/77 的单面板扩成多标签工作区（项目目录 / 任务 / Todo / 文件），并新增两个只读端点：`GET /api/runs/:id/changed-files`（从 runlog 工具调用行派生本轮写入/编辑过的文件）与 `GET /api/runs/:id/tasks`（`run_tasks` 的第一个 HTTP 读口）；助手回复结尾列出改动文件，点开在右侧打开文件标签
  - 不改 run 执行、Task 状态机、文件工具行为与帧格式；不做右侧编辑、不做 diff、不做拖拽调宽；≤860px 工作区不渲染，Todo 留在输入框上方
  - **2026-11-14 补充（doc/79）**：文件标签里的 `.md` / `.markdown` **按 markdown 渲染显示，默认预览态、可切「原文」**（§2 第 6 条已改口径；样式与判定见 [doc/48](48-前端可用性欠账.md) §10）。取字节的路径、端点与响应字节**一个字没变**

- **80** [任务列表按会话过滤](80-任务列表按会话过滤.md) ✅（**2026-11-14 落地**：`internal/runengine/{agent_task_store.go,agent_task_api.go}`、`web/src/{api.ts,TasksView.vue,ChatDock.vue,App.vue}`，契约用例 80）
  - 落点：`internal/runengine/{agent_task_store.go,agent_task_api.go}`（`ListWorkspaceTasks` 加 `sessionID` 参数 + 子查询）、`web/src/{api.ts,TasksView.vue,ChatDock.vue,App.vue}`、`scripts/acceptance/expected.json`（用例 80）、`doc/19-v6/19v6-04`
  - 病灶：Task 由对话派发、结果回到对话，但任务面板与任务页只按**项目**列出，同一项目里多个会话派发的任务混在一起。`GET /api/workspaces/:id/tasks` 新增可选参数 `sessionId`（不传=全部、非空=按来源会话过滤、未知会话=200 空列表）；面板／任务页默认「本会话」、可一键切「本项目全部」；处理条仍项目级聚合
  - 纯过滤，不校验会话存在性；`sessionId=` 空串等于不传；不动 Task 的存储、状态机、调度与其它 API 字节。**取代 [doc/77](77-对话页任务面板.md) §3「不按会话过滤」与 [doc/78](78-对话页右侧工作区与改动文件.md) §3 同名条款**

- **81** [刷新失败不误判登出](81-刷新失败不误判登出.md) ✅（**2026-11-14 落地**：`web/src/auth.ts`、`web/test/authrefresh.test.ts`，无后端改动）
  - 落点：`web/src/auth.ts`（`RefreshOutcome` / `readRefreshOutcome` / `isEnvelope` 三态判定，`doRefresh` 按三态分支）、`web/test/authrefresh.test.ts`（新增回归网 8 条）；纯前端、契约字节零变化
  - 病灶：`doRefresh` 把「`/api/auth/refresh` 拿到任何非 2xx」都当登录失效并 `clearAuth('expired')`；dev 重启引擎时 Vite 代理回 500（`text/plain`），开着的标签页被无端登出。改为只有「HTTP 401 且响应是引擎信封且 `code≠0`」才登出，5xx／代理 500／非信封 401 都是暂时性故障、静默保留 token 等下一拍

- **82** [可组合执行原语与后台任务](82-可组合执行原语与后台任务.md) ✅（**2026-11-15 落地**：`internal/runengine/{bash_job,bash_job_sweeper,bashspill,agent_task_*}.go` 等 + `scripts/acceptance/` 用例 82–83，活体四脚本全绿）
  - 落点：`internal/runengine/{bash_job.go,bash_job_sweeper.go,bashspill.go,agent_task_tools.go,agent_task_delivery.go,agent_task_scheduler.go,agent_task_store.go,agent_task_runner.go,agent_task_recovery.go,agent_task_attention.go,agent_task_api.go,orchestration_journey.go,sandbox.go}`、`internal/config/model.go`、`cmd/yktako/main.go`（5 旗标）、`agents/{coder,researcher}.md`、`web/src/{api.ts,TasksView.vue,NotificationRecovery.vue}`、`scripts/acceptance/`（expected.json 用例 82–83 + bash_job_live.sh 等）、[19v6-04](19-v6/19v6-04-验收-curl.md)、[doc/40](40-响应信封统一.md) §4.2e（117117/117118/117119）
  - 2026-11-15 立项并落地。bash 的 30 秒改为前台等待窗口（默认 8s，超时保留进程并返回 `bj_…`），补输出读取／有限等待／停止（SIGKILL 整进程组）／持久通知与失联处理（owner watcher 续租写终态、sweeper 对账 interrupted）；`wait_task` 让当前 run 已读结果时就地认领通知（`claimed_in_place=true`，不建 run、不写 attempt 行），避免重复交付；编排组内并发按 `workspace_mode` 取值（shared=1、isolated=2）；创建编排补 `finalTaskId`；新增路径账本 `GET /api/orchestrations/:id/journey`（只读投影，从计划修订、Task 终态、结果复用、通知尝试与继任 handoff 派生，刷新与换副本一致）
  - 不增加用户可见 DAG 模式或 JS 引擎：同步子代理、持久 Task、等待和依赖保持可组合；新工作继续走 doc/72 同组修订，已交付后走 doc/75 继任组；shared 组改为串行，需并行修改时使用 doc/74 isolated 现场。验收：单测/契约 506/0、活体四脚本（bash job 62/0、编排 49/49、journey 22/0、orchestration 回归）+ `spotcheck.sh` 37/0 + 浏览器走查（桌面/移动端 390 断言）；doc/58 的 bash 落盘落点与清扫触发点被本篇改定

- **83** [场景化 Eval 方案](83-场景化Eval方案/README.md) ⬜（方案待点头，2026-11-17 立项）
  - 落点：—（未施工。第一版建 `scripts/eval/`：`run_eval.py` + `casefile.py` + `target.py` + `prepare.py` + `act.py` + `grader.py` + `report.py` + `cases/*.json` + `baselines/` + `up.sh`／`reset.sh`；复用 `scripts/acceptance/harness.py` 的 HTTP／psql／取密钥底座，不另起一套；不改 `internal/runengine/` 生产代码——Eval 站在引擎外面看它）
  - 2026-10-23 立项（原 doc/45；2026-11-17 用户裁定迁入 83 章并重写为施工方案）。给「**活有没有干完**」建一层可机器重跑的回归——前两层（快闸 `contract_test.go` + 契约 `scripts/acceptance/`）只断"接口有没有按约定回"，断不了"活干完了没有"（2026-10-23 PII 挂载点选错时两层全绿）。判定仍分 **K 系统字节 / S 引擎裁决 / B 模型行为 / C 只登记** 四组、判定 = **M=M**（跑 5 次全过才算过），归因／退出码／安全一票否决三层分开；**第一版完成线 = 阶段一·最小骨架**：先做 B 组两条（`b-pii-fold`、`b-file-write`），JSON 案例、隔离单位 = case × trial、证据落 `tmp/eval/<ts>/`。K/S 组与其余语料是方案内阶段二，启动条件写在 §8，不推给「下一版」。对应 doc/16 §2b 第 6 行与 §2c「验收可机器重跑」第三层
  - 验收：无（未施工）。开工前按仓库流程出 `tmp/83-场景化Eval/施工包.md` 交审；完成线见正文 §3.2
  - 讨论记录：[讨论.md](83-场景化Eval方案/讨论.md)：为什么旧 `doc/45` 回归框架稿不能直接当方案（语料过期、完成线不足、缺 case×trial 隔离、YAML 依赖本机没有）、Anthropic 思路稿缺 tako 契约、三处拍板（参考 Anthropic 稿／第一版取阶段一／两个文件都放 83 章）
  - 素材：[回归框架稿](83-场景化Eval方案/回归框架稿.md)：旧 doc/45 正文，保留 K/S/B/C 分组、17 条语料、outcome 与归因口径；**不作施工真源**，案例形状（YAML）与步骤（E0–E6）已被 README 取代
  - 思路参照：[Anthropic 思路稿](83-场景化Eval方案/Anthropic思路稿.md)（2026-11-16 从仓库根 `eval/README.md` 迁入）：把评测定成「给真实任务、重复跑多次、查任务结束后的真实世界状态、留完整轨迹」，与 Anthropic 的 Agent Eval 工程实践同调；**2026-11-17 起降为配套思路稿**，其中安全一票否决、能力集与正反例、裁判金样、A/B 配对等增量待并入正文
  - 配套分析：[企业级 Agent 课程对 Tako 的借鉴分析](83-场景化Eval方案/DataAgent课程借鉴与Tako落地分析.md)（待点头、未施工）：按完整十篇课程逐篇逐课对账六大架构域，覆盖 EvalOps、Runtime／Context／Memory、Tool／Skill、Verifier 与 Grader 分工、Replay／Ablation、DataAgent 专属内容与 3D／多模态迁移边界
  - 增量清单：[课程增量落点清单](83-场景化Eval方案/课程增量落点清单.md)（2026-11-17 全量扫描，素材）：把配套分析里与 tako 契合的 Eval 知识点逐条抽出编号（83 条），每条给落点（阶段一 38／后续 32／已有 4／不搬 7／待裁 1／Runtime 线 1）；写讨论与方案时按「课程清单 #N」引用
  - 案例规格：[旧方案还能重新排期吗？](83-场景化Eval方案/案例-01-文档查证.md)（待点头、未施工）：同一个 session 三轮区分现行决定、压测事实和失效计划，按输入、步骤、证据和判定表达式定义评测；决策模型采用 `decision-model-preview` 的 `systemone` 接口、Q1–Q3 使用 `noul`，另由 LLM 评价回答。2026-11-18 补齐无依据推断的 D 硬性准则、输入文件终态路径与 SHA-256 检查 B2、出处路径与小节解析、单次裁判异常使相关检查无效、有效 MCP 配置为空及反例自测。独立运行 5 次，A/B 暂不跑；决策模型响应契约与裁判校准尚待实测
  - 学习清单：[Tako Agent 全课程学习知识点表](83-场景化Eval方案/Tako-EvalOps学习知识点表.md)：覆盖模型、Runtime、Context、Tool／Skill、Memory 与 EvalOps，含概念解释、5 分制价值、当前功能状态；User 自评列留空

- **84** [历史对话混合检索方案](84-历史对话混合检索方案.md) ✅（**2026-11-20 落地**：`internal/runengine/dialogue_*.go`、`cmd/tako-dialogue-eval`、`scripts/acceptance/dialogue_hybrid_*.sh`；四组活体全绿——基本 75／崩溃 27／双副本 34／重建 28，红 0）
  - **2026-12-04（doc/108）**：查询链调用方从每轮 Composer 注入改为 `search_dialogue` 工具（链路/权限/RRF/fail-closed/渲染不动）；预览端点 `dialogueHits` 恒 0；「被召回命中」的非模型断言面 = dev 诊断端点同款查询（realrun 脚本 R1d 随改）
  - 落点：`internal/runengine/dialogue_{retrieval,retrieval_api,es,milvus,embedding,rrf,index_jobs,outbox_relay,es_consumer,milvus_consumer,rebuild,reconcile,recall_hybrid}.go`（父 `dialogue.go` 索引循环扩 outbox 登记）、`cmd/tako-dialogue-eval/main.go`、`scripts/acceptance/dialogue_hybrid_{up,live_lib,live,crash_live,two_replicas_live,rebuild_live,realrun_live}.sh` 与 `dialogue_hybrid_chaos_proxy.py`；契约快闸在 `internal/runengine/dialogue_*_test.go` 与 `contract_test.go`
  - 只处理 `dialogue_chunks` 历史对话原文：`pg_search` 与 ES 是词法臂二选一，pgvector 与 Milvus 是向量臂二选一。PG 对话块与 outbox 两类目标任务同事务提交，Redpanda 按 run_id 分区，ES/Milvus 独立消费者组幂等写入；两路 Top-10 经 RRF 合并并按 tenant/user/workspace 过滤，前 3 段带来源会话、run、日期和原文片段注入。active 代码逻辑不改；Milvus 零命中时即使 ES 有候选也不注入，命中必须标“仅供参考”
  - 完成线：真实 embedding 与 ES/Milvus 跑通语义增益、项目内跨 session、消息重复/乱序、更新/删除、双副本、`kill -9` 补建和版本化重建；新增 PG `dialogue_index_jobs`（outbox）、Redpanda topic、活跃指针表、dev `query/status` 与 119xxx 错误码。无真实 embedding 或任一组活体未过，不得宣布完成。初始化只清对话数据（含 `memory_items`），账号、项目与硬指令配置保留；active 代码逻辑不变并重新起链，递增 `index_version` 忽略旧消息，不做旧对话 backfill

- **85** [Dynamic Workflow（Flow）](85-动态工作流Flow.md) ⬜（v1 代码已施工 2026-11-23；验收未收口，保持 ⬜：浏览器手工验收 M1–M13 结论未回填、Linux 资源保护未在真机验证。现行执行与恢复方案已由 [doc/92](92-动态工作流Flow-项目进程与用户触发恢复.md) 取代并落地；本文只留 v1 产品入口、代码事实与历史诊断，不再作为施工真源）
  - 落点：`internal/runengine/flow_{types,store,service,steps,api,tools,incident,box,schema}.go`、`internal/flowsup/supervisor.go`（监督进程）、`yk-tako-eino/flow-runner/`（Node 通信 runner + QuickJS-WASM）、`cmd/yktako/main.go`（隐藏模式与 `-flow-*` 旗标）、`web/src/{FlowView,FlowDock}.vue` 与 `flowApi.ts`、`scripts/acceptance/flow_*_live.sh`（commit `8994272`，修补 `2937bcf`、`9e7164d`；施工包尚未留档到 `doc/log/`，`tmp/85-动态工作流/` 待验收后按规矩搬迁）
  - 新增 `/agent`／`/flow` 两个显式入口（2026-11-22 删去 `/dag`），第一版只有临时 `/flow` 能创建 Flow。Flow 不是动态计划或多 Agent 的从无到有：现有 ReAct + Todo + 持久 Task + 可修订 DAG 已能完成同类目标；增量是把稳定、重复、大规模的协调交给程序，让中间结果留在脚本与执行记录中，并按求值 step 重放核对。一次 Flow 一份不可变 JavaScript，用循环、分支、await 和动态扇出决定下一步；JS 在 QuickJS-WASM 中执行，Node 只负责宿主通信与进程边界；Go 通过 stdio NDJSON 提供普通 subagent 宿主调用，PG 保存不可变脚本、求值 step（stepSeq + agent_output + 整批 agent_input）、调用结果和 append-only 执行历史。历史 prompt 不改，常规重规划在同一 Flow 内追加未来工作；不支持命名 Flow Agent、主 Agent 同步委派 Flow、任意 Node 模块、直接文件/shell/网络、Flow 嵌套、在线脚本编辑、inputHash 或 revision 复用。跨任务编排复用（命名 Workflow／命令、不同 args 多次实例化、共享／插件分发）第一版不做，下一期按真实需求另立方案
  - 完成线：同一不可变脚本按求值 step 重放并逐批比较、成功子代理零重跑、子代理持久执行、严格结果与未知副作用处理、双副本与旧代防写、暂停/停止/恢复、持久执行历史、心跳与用户停止、通知交付、真实页面、安全拒绝及全窗口 `kill -9` 验收。不按 JS 时间/步数自动判死，但进程资源、Agent 数和费用必须有界；Node/QuickJS-WASM 能启动、只有内存 AgentTool 或只有调用流水页面都不算完成；开工前须交施工包
  - 复审边界：`/agent` 保留单件 Task/等待与已有组操作，内部计划复核/交付按职责装配；公共 flow_agent run 恢复入口拒绝直调；expired running 原 run 接管，error 在证据接受并显式继续后建同 call/session 的续接 run，旧终态不改。未知工具逐项登记，全部处理后 paused，stopped 补证据不复活；Flow 子命令不向内部 session 发模型通知。桌面右侧与手机全屏 Dialog 共用 FlowView；Linux cgroup 硬资源限制、macOS 占空比与 RSS 采样保护明确区别。QuickJS 验证留在获批后的实施阶段，以上均未实跑
  - 恢复条款补齐：规划 run 在 Flow 创建已提交但 start_flow 回执丢失时，journal 重放前按原 toolCallId 查回 Flow 并持久补写创建回执，不等待后台完成、不自动再建；施工包 §5.2a 与用例 96/规划 run 崩溃窗口同批补充。仅补齐既定创建防重契约（写下这条时 Flow 仍待审、未施工）
  - 文档复核补齐：accepted 重放只比较并确认，不重复落库，保留原 evaluating 尾行重求；规划 Instruction 替换工作正文，首次/恢复一致；options_json 保存 label 等字段，空 key 不撞唯一索引；删除缓存展示残留，补齐 incident 活体脚本。保留不同 toolCallId 可创建不同 Flow 的既定语义，新业务码施工后只在 doc/40 登记，不改变能力状态
  - 最终综合：base=85；从 86-GPT 移植 QuickJS-WASM 执行、求值轮次、未知副作用恢复前处理、严格 outputSchema/成功失败结果与 unjoined_calls，从 86-ds 吸收固定运行时前置能力验证。后续讨论已删去命名 Flow Agent 与同步子执行容量预留，同日拍定 QuickJS-WASM 纳入本期。两份 86 均已标记为候选记录、不作施工真源；纯 Go 内嵌 JS、revision 复用和 Flow 专属文件发布替换未进入最终稿。评分、取舍与验证见 `doc/log/2026-11-20-Flow-Arena最终综合.md`

- **106** [三块运行形态：server、client、durable](106-三块运行形态.md) ⬜（2026-12-02 立项；第一包已施工、待验收，整条能力未标已落地）
  - 落点：第一包 `yktako -durable`（`cmd/yktako/main.go`、`internal/runengine/durable_store.go`、`durable_live.go`）。现有 server 仍是 `NewServer`、`server.go`、`web/src/App.vue`。client 未施工
  - 产品只按三块讨论：server 是已经存在的 Web Chat SaaS；client 是连接后端的桌面，可执行后端派来的本机工具，不自存 Agent／Task／run；durable 是可单独跑在任意服务器上的轻量运行时，用本机 SQLite／文件留下 Agent／Task／run，不经过中心 PG／Redis。这条线新增 durable，以及 client 能连上它。不另做 SaaS、不另做 Cloud Agent、不把现有 server 拆开、不把同一场 run 在两个后端之间搬运。doc/87 的壳与审批稿仍有效，其「客户端不执行工具」「桌面 = 整台引擎换 SQLite」不再作为产品定义。第一包 `tmp/106-durable最小一场/施工包.md` 已施工、待验收：durable 上一场聊天，页面用 `TAKO_ENGINE` 指过去。工具派到桌面与 Electron 不在这一包。**2026-12-05**：该篇 §2 的 server 链路行改为「页面经 stream 看生成中帧、经 log 收口」（桌面链路行不动，桌面端不在该批）；durable 的流路由 `durable_chat_live.sh` 首场存量重放与 `TestDurableRunStreamBacklogBeyondBatch` 覆盖（doc/31 §11.1）

- **87** [桌面客户端方案](87-桌面客户端方案.md) ⬜（方案待点头，2026-11-21 立项；施工在独立分支、排服务端待做项之后。**2026-12-02：产品切块改由 [doc/106](106-三块运行形态.md) 说明**）
  - 落点：—（未施工。预计 `yk-tako-eino/desktop/`（Electron main/preload/打包，新目录）、`yk-tako-eino/web/`（`debug.html` 多页入口 + `src/debug/` + `contract.ts`；现有文件除 `vite.config.ts`/`package.json` 最小改动外不动）、`internal/runengine/`（SQLite 后端、检索 sqlite 模式两臂、审批 kind、diff 捕获）、`scripts/acceptance/`（新契约用例）；`AGENTS.md` 三处过期表述随落地修正）
  - 交互稿仍写：Electron 薄壳复用 `web/`、调试入口、检索 sqlite 模式、记忆 markdown 档、桌面审批与 diff。七项用户拍板见该篇第 2 节。产品切块（client 可执行本机工具、durable 不是整台引擎换 SQLite）以 doc/106 为准，本篇「客户端不执行工具」不再作为现行定义

- **89** [Flow 结果发布](89-Flow结果发布.md) ✅（2026-11-23 落地；Flow succeeded 后引擎把 final_result 发布成项目 content/ 下的 .md，交付 reply 带 file_ref 日志行可点开预览，blocked 可显式重发；来源 = doc/85 v1 手工验收 M7 的两个实测发现）
  - 落点：`internal/runengine/flow_publish.go`（发布与 CAS 状态机）、`flow_store.go`（`ReconcilePendingResultPublish`、`RepublishFlow`）、`flow_steps.go`（成功时同事务登记 pending）、`flow_api.go`（republish 端点）、`agent_task_delivery.go`（通知文案 + `file_ref` 程序帧）、`web/src/FlowView.vue` 与对话页（帧渲染、预览跳转、重试按钮）、`scripts/acceptance/flow_publish_live.sh`
  - Flow succeeded 后**引擎程序**把 `final_result` 发布成 `content/<YYYY-MM-DD>-<目标短标题>.md`：flowId 只进文件头元信息（路径里没有 ID）、同日同名加 `-2` 永不覆盖、正文优先取终值顶层 `report_md` 字段（脚本作者显式给人话报告的口子）否则 pretty JSON 兜底。交付 reply 由创建交付 run 时预置的 `file_ref` 帧保证可点（点开复用 doc/48 §10 md 预览，顶部可复制路径——首个「reply 里可点开的文件引用」，Task 产物／bash 输出后续复用同帧）；通知 2000 字节选保留，追加文件路径与「以文件为准」声明。`result_publish_status` 状态机 pending→publishing→published/blocked：CAS 抢占防双副本双写、crash 后 reconcile 幂等补发布、blocked 不自动重放只手动 republish。非目标：不改 256KiB 契约与 JS 只读模型，不做在线编辑／多文件导出／自选目录／存量补发
  - 完成线：活体四场（正常发布／kill -9 补发布／同名冲突 `-2`／blocked 重试）全绿 + 手工验收 M13（reply 点文件、预览渲染、顶部路径复制、详情页重试按钮、移动端 Dialog）+ 快闸（帧词表 +19v6-01 §2、flows API 新字段、republish 错误体）红 0；用户四点诉求（入口／md 存文件／迁移项目文件夹／点开+可复制路径）缺一即返工

- **90** [Dynamic Workflow（Flow）：Starlark、Redpanda 调度、脚本多版本与 Flow 会话](90-动态工作流Flow-执行引擎与脚本版本.md) **已被 [doc/92](92-动态工作流Flow-项目进程与用户触发恢复.md) 整篇取代**（2026-11-25；从未施工。包括 §3 Starlark 与 §4.1 行协议在内的施工设计均不再现行；§3.5／§3.6 只留历史实验记录。以下各行是原方案要点，不作施工依据）
  - 落点：—（未施工。分两个施工包。施工包一换执行引擎与调度：`internal/runengine/flow_{service,store,types,tools,api}.go`、`worker.go`、`store.go`、`pgstore.go`（旧 Flow 迁移），新增 `flow_exec.go`（脚本宿主与开跑前检查）、`flow_mq.go`（Redpanda 生产消费）、`flow_outbox.go`（登记、立即投递与 relay）、`internal/flowsup/`、`cmd/yktako/main.go`、`web/src/{FlowView,FlowDock}.vue`、`flowApi.ts`、`scripts/acceptance/flow_*_live.sh`；施工包二做脚本多版本与 Flow 会话：新增 `flow_revision.go`、`flow_recovery.go`、`flow_control.go`，改 `flow_{api,store}.go`、`questions.go`、`session_access.go`、`pgstore.go`（`parent_session_id` 与 `repairing` 删除保护）、`agent_task_delivery.go` 与前端。详见该篇 §12）
  - 在 doc/85 v1 之上改四件事：① 脚本由 JavaScript + QuickJS-WASM 换成 Starlark，引擎自己的二进制起子进程执行，退役 Node、C 补丁与 emscripten 构建链；`start_flow` 做不执行代码的开跑前检查，拼错的脚本在创建 Flow 之前被拦住。② Flow 内部调度改用 PG outbox + Redpanda `tako.flow.work`，不用 Redis 作为 MQ：业务与 outbox 同事务，立即投递 + 5 秒 relay 补投，每副本独立消费组接收同一提示，PG 租约和代次裁决执行权，30 秒 PG 对账兜住消息丢失、MQ 宕机与保留期。③ 脚本改成只增不改的多版本：运行期出错把错误交给模型出新版，新版复用上一版的成功结果（普通调用认同序号，扇出组内按提示词逐项认）；用户可在 Flow 会话里说一句话改方向——模型先用 `ask_user` 对齐意图、再 `flow_wait_revision_window` 等当前版在途调用落定，最后才生成新脚本并由 `flow_submit_revision` 直接插入并应用。④ 每个 Flow 有自己的可对话会话（`sessions.kind = flow`、`parent_session_id`），不进侧栏；模型把用户的话翻译成 Flow 的现有操作，停止等不可逆操作仍由人确认。v1 的子代理执行、通知交付、结果发布的业务语义不动，未知副作用处理改为重跑（见 11-25 修订）；`map_agent` 逐项结果带调用身份，默认逐项容错，`strict=True` 时任一失败进入自动恢复；schema 失败不自动重试，恢复 run 在父会话由主 ReAct 选择修复路径，新建 Flow 继承已用预算与恢复次数
  - 11-24 核验：该篇 §9 的 v1 符号表逐个对过代码；改正初稿六处（`key` 全 Flow 唯一与示例矛盾、复用规则与例子矛盾、改方向在确认前就改了状态、暂停语义写错、预算归属写错、「唯一索引」表述不准）；记下 v1 的四处缺口随施工包一关掉（引擎不查调用预算与单条结果上限、行协议默认编码可把 256 KiB 结果放大到 1.5 MiB、`key` 强制全 Flow 唯一、`cancelled` 调用行没有回到排队的路径——其中两处是按代码推演、未实跑）；补一次 Starlark 实测（方言配置、静态检查原型、运行期错误原文、数值类型、行协议膨胀、胶水逻辑开销）；另补四项：终态通知的去重键要带版本号（v1 的键按 Flow 算，第二条会被静默丢弃）、引擎崩溃后中断的 Flow 进「待处理」聚合（v1 没有任何提醒；列为待确认的默认选择）、脚本宿主的内存上限／CPU 速率／每副本并发宿主数做成旗标并在 Linux 上核对容器内存（v1 写死或只按租户限，pod 不够大时会拖垮整个引擎进程；同为待确认的默认选择）、引擎与脚本宿主之间用 stdio 的依据与进程交互全图（§3.2；同为待确认的默认选择）
  - 11-24 MQ 修订：新增 `flow_outbox_events`，消息只带身份；消费先持久化再提交 offset，跨副本结算后由持有 driver 的实例经本进程 channel 唤醒 driver，不再每 300–500ms 轮询。点击继续只写 `queued + resumed + outbox dispatch`；另一实例领取时才 `driver_lease_epoch+1`、写新租约与 `driver_owner=instanceID` 并清旧心跳；子 run 的 `runs.lease_epoch` 独立恢复。验收覆盖真实 Redpanda 正常路径、消息重复／乱序、broker kill、outbox 发布与消费各崩溃窗口、全副本停止恢复和跨实例继续
  - 11-25 拍板（该篇 §2.4 第 28–31 条）：调用身份只有一个——`callId/originCallId` 一律是 `flow_agent_calls.id`（`fc_` 前缀 ULID），不引入复合坐标；Starlark 通过率实验必做但不作施工包一前置；没收到终态结果的调用允许显式继续时重跑，v1 的处理项、处理卡、`needs_review`、resolve 端点与 error 续接机器退役，崩溃窗口改为 `outcome_unknown + interrupted + 待处理`；`outcome_abandoned` 不再产生，仅在回放表防御性保留该分支
  - 11-25 复审修订（第 32–38 条）：失败是否能重跑以 `result_delivered_at` 为界——已交付失败原样回放，未交付失败才清当前结果；新 driver 与对账不得在宿主核对前启动 `queued`。重跑在原 execution session 创建全新 run，不复制 journal、不走 `RunResume`，旧 attempt 与后台命令不丢归属；逻辑调用行最多 64、每行最多 8 场真实 run，`result_revision` 单调递增。新增 `flowFinishAllowed` 覆盖所有 attempt 的后台命令；旧 v1 Flow 升级时直接清理，不保留、不维护，调度排除 rev 0，`repairing` 纳入删除保护；`originCallId` 永远指最初真实执行行；补齐 MQ 与 outbox 清扫口径。审查收口再补：包一一次建齐全部 `flow_*` 结构并给出可执行 DDL；新增 `flow_call_attempts` 审计每场执行；确认卡钉死 `kind=flow_confirm` 与两种 Args；恢复新建 Flow 按“旧基数 + 旧 Flow 真实执行行数”继承预算；待应用版本遇 `outcome_unknown` 先恢复当前版；中断 Flow 的待处理条目带 `flowId` 与 `flow_interrupted`；清理后 rev0 详情 404。第二轮复审再补：确认动作在答案端点同一事务执行并持久完整脚本；待应用版本遇 `outcome_unknown` 用 `pause_after_replay/pauseBoundary` 自动到达 paused；`repairing` 且恢复 run 未创建时 `flow_stop` 为取消自动恢复；包二补会话/确认动作 DDL，包一补旧 Flow 清理 SQL、API 键序/cause 类型和前端待处理施工面。第三轮口径修订：自动恢复五条路径免确认，由恢复模型在改脚本/普通模式/新建 Flow/问用户/放弃中自行选择；用户主动改方向的对齐用普通 `ask_user` 完成（此前写的“确认卡用于对齐意图”随之作废）；旧 v1 Flow 不再只读保留，升级时清理。第四轮用户顺序修订（该篇 §2.4 第 41 条）：用户主动改方向改为「先 `ask_user` 对齐意图（不写脚本、不改 Flow）→ `flow_wait_revision_window` 等当前版无 `running/outcome_unknown` → 再生成脚本并由 `flow_submit_revision` 直接插入并应用」；据此删除待应用版本、改方向确认卡与 `pause_after_replay/pauseBoundary` 机制，`flow_confirm` 只保留停止确认，`flow_confirm_actions` 只存停止动作，API 不再出现 `pendingRevision`
  - 完成线：施工包一——确定性测试（开跑前检查表驱动、宿主函数、数值转换、整组受理与预算边界、行协议往返、事件幂等、outbox 原子性、MQ 消费与跨实例字段、回放准入与结果交付边界、多 attempt 与后台命令、存量迁移）+ 活体（`map_agent` 动态脚本、`kill -9` 零重跑、双副本、无 Node 机器、真实 Redpanda 快速路径与故障降级）+ 四条对抗用例；施工包二——自动恢复五路径免确认、用户主动改方向「先 `ask_user` 对齐、`flow_wait_revision_window` 等安静、再生成脚本直接应用」、扇出组逐项复用、版本切换崩溃窗口、Flow 会话、终态通知与 MQ 回归。真实模型写 Starlark 的通过率实验必做，但**不作施工包一前置或第一道门槛**。v1 的浏览器手工验收不再追加投入，M1、M2、M4–M10、M13 并入施工包一的走查清单

- **91** [Dynamic Workflow（Flow）：独立引擎、子代理进程与失败处理组件](91-动态工作流Flow-独立引擎与失败处理.md) **已被 [doc/92](92-动态工作流Flow-项目进程与用户触发恢复.md) 整篇取代**（2026-11-25；从未施工。独立失败处理组件、自动回放、`past()` 与相关表设计全部退出施工面；以下三行只保留原方案历史）
  - 落点：—（未施工。分两个施工包。施工包一：新增 Flow 引擎包（暂定 `internal/flowengine/`）、`yktako` 子代理启动模式、`internal/flowsup/` 小改、四张表与旧 v1 Flow 清理，会话引擎里删除 Flow 的执行分支；施工包二：失败处理组件、修复 Agent 规格、`flow_resubmit` 与父会话只读工具。预计落点见该篇 §12）
  - Flow 由独立引擎执行，每个子代理各起一个进程（Eino Agent），不再借会话引擎的 run／session；Flow 引擎只维护 `flow_runs`、`flow_executions`、`flow_agent_calls`、`flow_failures` 四张表，再跑一遍是新的「一次执行」，脚本没变时按位置自动回放，脚本变了由新脚本用 `past()` 显式取旧结果，不再有同版原地回放、脚本版本、attempt 与「已交付」分界；失败处理抽成独立组件——引擎交 `Failure`，组件回 `Rerun / Resubmit / Hold / GiveUp` 四种命令之一，策略表驱动，脚本出错交给修复 Agent；子代理的 bash 只前台运行（不登记后台任务），取代停靠与唤醒；结果由子代理进程写进调用行，driver 读行，不用 Redpanda MQ；独立 Flow 会话与暂停本期不做，改方向在父会话调 `flow_resubmit`
  - 完成线：施工包一——含 `map_agent` 的脚本从创建跑到交付、`kill -9` 引擎后点继续成功调用零重跑、发版让位自动重跑、B 起长构建时 C 等待、停止后不复活、两副本只有一个 driver、无 Node 机器可用，确定性测试含进程契约（SIGTERM 后 10 秒内退出、重复落账写不进去、不产生后台任务行）；施工包二——策略表每行一条确定性测试、第 14 行越界自动修复且前 5 个调用零重跑、换第 3 个主题只有第 3 项和汇总真跑、`Hold` 后进「待处理」并在继续后恢复。开工前须交施工包

- **92** [Dynamic Workflow（Flow）：项目进程、PG 面板与用户触发恢复](92-动态工作流Flow-项目进程与用户触发恢复.md) ✅（**2026-11-27 已落地并收口**；整篇取代 doc/91 与 doc/90 的施工设计。supervisor 单写清扫态、两级进程组、停止/放弃、发版有界排空、数据面黑板、Driver 内 call 级代理、调度循环 Claim、资源保护与观测均已实现；失败后交回父会话主 Agent——看板 Task 或 `recoveryOf` 新 Flow，取消引擎内 continue／恢复规划／Todo Driver。macOS 全量契约与活体通过；Linux 仅完成引擎与测试二进制的交叉编译，专用单测未在 Linux 执行，真机 cgroup 活体也未跑。**2026-11-28**：第 8 节 `map_agent` 返回带 `callId`／`callSeq`／`value` 的结果对象；组内序号校验改为 `frame.seq+i`，修复先 agent 再 map_agent 误杀。同日 §6.2 工具挂载修订：本会话有任意未删 Flow 即挂 `read_flow`＋最多 8 条短目录与成功态指引（成功态追问可读现场），`start_flow` 仍仅 `waiting_user`；通知「查看 Flow」先切来源会话再钉详情、FlowDock 返回补卡；机器断言 `scripts/acceptance/flow_parent_visibility_live.sh`）
  - 落点：`internal/flow/flow_v2_*.go`、`internal/flowhost/`、`cmd/yktako/{main,flow_runtime}.go`、`internal/flow/flow_{api,tools,store,types}.go`、`internal/runengine/{tasktools,workspace_publish}.go`、`web/src/{FlowView,FlowDock,FlowNotifications}.vue`、`flowApi.ts`、`mutation.ts`、`scripts/acceptance/flow_*_live.sh`／`flow_v2_*`
  - 核心：Starlark 同步脚本；开跑经 PG Claim（不用 MQ）；子代理独立进程连 PG 自写进度／业务终态／token 用量；Driver↔宿主保留控制通道；租户模型／MCP 密钥只在 Driver 侧解封，经 **Driver 内** call 级本机代理贴钥转发（不进子代理 env／黑板；不做独立 proxy 服务、不代聊）；整棵进程树在项目容器，Linux 两级 cgroup v2（调用／宿主／执行根各有 memory／pids／cpu 上限），macOS 进程组＋Driver RSS 软限；Driver 秒级读组写资源快照供面板；Flow bash 只前台。PG 管面板与状态，大结果落文件；`wait()`／进程组清空才完成或中断；`map_agent` 按输入顺序返回带调用身份的结果对象（正文在 `value`）
  - 恢复：A/B 失败先收尾，后续零调用，`waiting_user`；**人回父会话**后主 Agent 决定看板 Task 或 `start_flow(recoveryOf)`（旧 Flow → `handed_off`）；无引擎内 continue／恢复规划／Todo Driver。停止清扫后可回会话，放弃终态；发版有界排空（停 Claim）；意外 Driver down 只补账等人。doc/93 后端销账已对齐（接手／abandon）
  - 完成线：同篇第 10 节——含 Claim 互斥／满额留队／排空停领、黑板条件更新、窄凭据越权、禁读 secrets、environ 无租户 key、文件先于行、额度拒跑、cgroup 上限与资源快照、控制通道与 ABC／kill／排空／停止放弃／双副本活体；2026-11-27 全量验收通过，Linux 真机 cgroup 活体未跑

- **93** [Flow 通知中心：等待与终态的应用内通知](93-Flow通知中心-等待与终态的应用内通知.md) ✅（**已落地**，2026-11-27 收口。只挂 `waiting_user`／`succeeded`；销账 = Task／`recoveryOf`／abandon；去会话不销；无 continue／`flow_failed`。验收：`flow_notifications_live.sh` 72 条 + 浏览器终审 `flow_notification_ui_live.sh` 53 条断言全绿——实时角标、重开补拉、账号／租户切换、223 条跨页游标、移动端 390px、viewer 无 dismiss 且 API 403；终审修复长列表面板底部不可达，改为面板压视口内、列表内部滚动）
  - 落点：`internal/flow/flow_v2_store.go`（通知存储与同事务挂钩）、`internal/flow/flow_api.go`（通知端点）、`internal/flow/flow_v2_runtime.go`（接手与放弃销账）、`web/src/FlowNotifications.vue`、`web/src/App.vue`、`web/src/flowApi.ts`、`web/src/mutation.ts`、`scripts/acceptance/flow_notifications_live.sh`、`scripts/acceptance/flow_notification_ui_live.sh`
  - 核心：Flow 进入 `waiting_user`／`succeeded` 时，写状态的同一笔事务落一条用户可见通知（新表 `flow_notifications`，不复用内部投递队列 `agent_notifications`）；导航铃铛角标 + 通知列表 + SSE 实时亮，点击直达 Flow 面板；接手／abandon 受理事务机械销账。同一 Flow 反复失败只更新同一条等待通知（部分唯一索引防重）。只管 Flow，TaskAttention 五类照旧、两入口并存；只做应用内，不做浏览器推送／邮件；`stopped/handed_off` 不发通知
  - 完成线：通知与状态同事务（中途失败两者都不出现）、反复失败不叠加、接手／abandon 销账、succeeded 通知与 chat 交付并存、dismiss 幂等与跨用户 404、启动对账同样落通知、浏览器角标实时与重开补上；2026-11-27 已跑 72 条断言通过，前端最终收口由另一 chat 确认

- **95** [Flow 联网 HITL 与输出约束](95-Flow联网HITL与输出约束.md) ✅（**已落地**。composer 三档 `networkMode`；call 级出站审批；autonomous session 记忆落 `flow_net_approvals` 已决定行（PG，24h）；`outputSchema` 走 `response_format`＋围栏剥离——2026-11-27 落地，验收 `flow_net_hitl_live.sh` PASS=65、契约用例 99、快闸业务码 `111006`／`120301`–`120303`。等待时「去会话处理」触发主 Agent 恢复轮（§8）：废「接手处理」前端代发，种子只带指针不带方向——2026-11-28 落地，`flow_takeover_recovery_live.sh` PASS=47／0（终审独立重跑同数）、浏览器终审 20 断言 0 红。审批等待改「一个提示一直等」（§9）：删 120s 超时删行（autonomous／ask_each 同改），挂起无上限；run 收场（succeeded/stopped/handed_off）或 run 行缺失由引擎旁路收口器条件删行并发 `resolved(flow_ended)`（decision 新取值，`timeout` 退役，doc/46 §7.8）；前端 404 `120301`/409 `120303` 掉卡 + 窗口聚焦 GET 刷新——2026-12-01 落地，活体 `flow_net_wait_live.sh` 三场景（长挂 >190s 不被掐断／终态收口 SSE 帧原文／迟到点击 404）全绿）
  - 落点：`internal/flow/flow_net_{gate,api,outbound}.go`、`internal/flow/{flow_v2_proxy,flow_v2_agent,flow_v2_schema,flow_tools}.go`、`internal/runengine/server.go`、`cmd/yktako/main.go`、`web/src/{chat,api,mutation,flowApi}.ts`、`App.vue`、`FlowView.vue`、`FlowNotifications.vue`、`scripts/acceptance/{flow_net_hitl_live,flow_net_wait_live}.sh`、`flow_v2_fake_model.py`
  - 核心：`full` 直接放行；`autonomous` 查同 session 24h 已决定行，无则挂起；`ask_each` 每 call 首出网单独审；引擎旁路轮询 pending → Redis SSE；上游拒 `response_format` 时降档；校验前 `stripJSONFence`；接手复用 `recoveryOf`／abandon，不新开 REST
  - 完成线：三档策略活体、session 记忆不重复弹卡、围栏 JSON call succeeded、response_format 真接口结论登记、接手／放弃 API、信封四码进 expected／contract_test；2026-11-27 隔离 8943 活体全绿。2026-12-01 补：无上限等待＋终态收口器单测（`flow_net_gate_test.go`）与三场景活体全绿，REST 字节零变化

- **96** [理想记忆体系（能力优先 · 多载体 · 可独立）](96-理想记忆体系.md) ⬜（**方案待点头、未施工**，2026-11-26 立项；**2026-11-28 钉推进优先级：Personal 切片优先**；**2026-12-02 记忆类型术语换业界通用词**：语义／情景／过程记忆，能力 ID 不变；**2026-12-05 对齐 main 现状**：C4 病灶改为「证据新旧守卫已有、漏在 postrun 任务无证据定位」（两个设计点待拍），理想读路径拆两条（情景检索 12-04 起为模型主动调工具），「BM25 语义召回」回到词面表述，补名词定义与出处；**2026-12-05 用户判定与定向**：Personal 切片完成（人手 E／F／G／H 过），第 1、2 轨第一批施工包跳过不开工，下一步做 Memory Kernel 组件化——独立产品、协议对齐 mem0，方案待成文；编号不复用已删除的旧 doc/94 Flow 数据面稿。**2026-12-05（续）**：组件化方案已成文 → [doc/109](109-记忆独立产品与模型配置.md)（待点头）；本文「active 正文刻意不进 Milvus」一行已加用户改判注，能力 ID 与能力要求不变）
  - 落点：—（未施工。目标态 `memorykernel/` + 宿主适配；现行实现仍见 doc/65、doc/84）
  - 核心：能力表 C/E/H/G/M/S；Memory Kernel 长期形状；**M4 默认不变**，Personal 是记忆层切片；第 7.1 节临时不确定项（多模态、情景记忆可纯 Milvus）未拍默认
  - 完成线：点头后另开施工包——P0 → doc/97 金样 → Personal → Kernel → 其后（2026-12-05：Personal 判定完成、P0 第一批跳过，下一步＝Memory Kernel 组件化：独立产品、协议对齐 mem0）；AML Coding 不作闸；本文不授权改代码

- **97** [记忆能力 Eval（能力契约驱动）](97-记忆能力Eval.md) ⬜（**方案待点头、未施工**，2026-11-26 立项；能力 ID 真源 doc/96；2026-11-28：第一批后下一波 = Personal；AML Coding 不作闸；2026-12-05：能力现状列按 main 对齐，E 层在工具边界上判；同日用户判定 Personal 切片完成、第一批施工包跳过不开工）
  - 落点：—（未施工。预期 `scripts/eval/cases/memory-*` + 复用活体夹具）
  - 核心：L0–L3；第一批 E1–E4 + 记忆链 + C4/C5；Personal 四案已登记仍 ⬜；**第 4.4 节能力↔可测 case 缺口表**
  - 完成线：第一批机器可重跑判红；不阻塞在 doc/83 README

- **98** [Flow 收尾超时与结果可见性](98-Flow收尾超时与结果可见性.md) ✅（**已落地**，2026-11-28：cleanupCtx 在 Wait 之后再开、getMedia 可读 `runtime/`、按 call Replay 且勿盖业务失败、非法 JSON → `result_not_json` + `final.raw.txt`、spill→CallRoot、文件工具根→content；同日 §4 续：spill 失败回执改诚实文案——不再写「仅本次可见」，回执声明本次无正文）
  - 落点：`flow_v2_driver.go`／`flow_v2_receipt.go`／`flow_v2_agent.go`／`server.go` `getMedia`／`project_layout.go` `runtimeOutputDir`／`scope.go` `CallSpillRoot`；回执文案 `websearch.go`／`webfetch.go`
  - 核心：收尾时钟不吃 `Wait`；结果路径可预览；Replay 失败不盖 `agent_failed`；终稿非法 JSON 可对质；Flow 沙箱内 search/fetch 能落盘、`.` 可列 content；落盘失败时回执如实声明不含标题／链接／正文
  - 完成线：`go test ./internal/flowhost ./internal/runengine` + vet + build 全绿；单测覆盖各节（含失败回执新文案金样）

- **99** [记忆能力场景样例（人手试跑剧本）](99-记忆能力场景样例.md) 🔶（**样例**；2026-12-03：**人手 A–E 已试跑完成**；机器 case 未建；不是施工包、不是机器 Eval 真源）
  - 落点：—（不改代码；将来机器 case 从本文抄可观测结果）
  - 核心：五案 A–E → doc/97 的 `c-revise-chain`／`c-forget-suppress`／`c-stale-job-lose`／`e-paraphrase-weekend`／`p-pref-resident-apply`；完成标记见正文第 0 节；第二批见 [doc/107](107-记忆能力场景样例-第二批.md)
- **107** [记忆能力场景样例 · 第二批（人手试跑剧本）](107-记忆能力场景样例-第二批.md) 🔶（**样例**；2026-12-04：**人手 F–K 已试跑通过**；机器 case 未建；不是施工包、不是机器 Eval 真源）
  - 落点：—（不改代码；将来机器 case 从本文抄可观测结果）
  - 核心：六案 F–K → Personal 改口／忘掉／不靠情景 + E2 零命中 + C5／C1 近义与闲聊 + C6 冲突可见；更高难见 [doc/108](108-记忆能力场景样例-高难批.md)
- **108** [记忆能力场景样例 · 高难批（人手试跑剧本）](108-记忆能力场景样例-高难批.md) 🔶（**样例**，2026-12-04：人手完成线 L–P 过；Q／R／S 跳过）
  - 落点：—（不改代码；部分案要隔离实例或第二账号）
  - 核心：八案 L–S → 补 doc/97 更刁、但仍可人手裁定的边界
  - 完成线：人手可按种子→动作→过线走完；机器化仍归 doc/97

- **100** [Flow 能力场景样例（人手试跑剧本）](100-Flow能力场景样例.md) ⬜（**样例**，2026-11-28：给人跟着测；不是施工包、不是机器 Eval 真源）
  - 落点：—（不改代码；机制仍以 `scripts/acceptance/flow_*` 为准）
  - 核心：四案 A–D → 成功发布＋父会话追问／停止后恢复轮／`ask_each` 联网／放弃终态
  - 完成线：人手可按种子→动作→过线走完；假模型活体绿不替代本篇

- **101** [对话检索诊断页（dev · 按项目）](101-对话检索诊断页.md) ✅（**已落地、已验收；页面形态被 doc/103 取代，端点契约与诊断内容仍现行**，2026-11-30；**空查询三路浏览 2026-12-03 落地**：query 空 = `queryMode:"browse"`，ES/Milvus 两臂按完成时间倒序回最近入库（score=0、merged 空、不分页），契约见 doc/84 §8.3，用例 85 同批翻转）
  - 落点：`internal/runengine/{dialogue_retrieval_api.go,dialogue.go,dialogue_es.go,dialogue_milvus.go,dialogue_recall_hybrid.go,session_access.go,server.go}` + `web/src/{DialogueRetrievalView.vue,TreeContextMenu.vue,App.vue,api.ts}`
  - 核心：`-dev` 项目右键新标签页入口；整宽路径（容器／content／runtime）可复制；status 默认收起、异常红色；ES／Milvus／PG 整宽标签页；workspace 锁死；可选 session＋查询；查询串留空按完成时间倒序分页浏览 PG；不混 `memory_items`。**页面形态**（独立直达页、无侧栏）已被 doc/103 合一页「对话原文」页签取代
  - 验收：契约用例 85（12/12）与 103–104、相关 Go 单测／vet、前端 typecheck／build 已通过；真实“周末”语义查询命中“周六凌晨”，浏览器走查路径、折叠、标签、PG 倒序两页分页通过，诊断页 Playwright 2/2 通过。全量测试有一项既有 `TestUpgradePathOnRealLegacySchema` 失败

- **102** [项目记忆诊断页（dev · 只读＋批量删除）](102-记忆诊断页.md) ✅（**已落地、已验收；页面形态被 doc/103 取代，端点契约与诊断内容仍现行**，2026-11-30；**2026-12-03 增补多选删除 `POST /api/dev/memory/items/delete`（§4.1，物理删行、全状态可删，用例 110），已施工待用户验收**）
  - 落点：`internal/runengine/{memory_diagnostics_api.go,memory_store.go,server.go,memory_diagnostics_test.go,contract_test.go}` + `web/src/{MemoryDiagnosticsView.vue,TreeContextMenu.vue,App.vue,api.ts}` + `web/e2e/memory-diagnostics.spec.ts`
  - 核心：`-dev` 项目右键同源新标签页，保留 opener 继承登录态；固定项目、主体只读；当前用户跨项目 user＋当前项目 workspace 记忆；层／归属／状态筛选、默认 active 未过期、倒序分页与完整来源／生命周期详情；markdown 返回 118001 不伪装空列表；旧观测接口不变。**页面形态**（独立直达页、无侧栏）已被 doc/103 合一页「Memory items」页签取代。**多选删除（2026-12-03）**：所有状态行都有勾选框、全选＝当前页、ConfirmDialog 确认后**物理删行**（用户两次拍定：「做真的 remove」＋「所有状态的都可以删除」；可见即删，重复删除回 not_found，doc/65 §4.3 不变量 2 已加注记）
  - 验收：后端真实 PG 测试、契约用例 105（25/25）、成功／空页／空证据字段／错误快闸与前端 Playwright 5/5 已通过；真实浏览器新标签页入口、登录态继承、原页状态保持、独立页无侧栏／导航／聊天操作与窄屏走查通过；对话检索状态失败不影响记忆菜单。核心全量契约 686 通过、2 个 ES 外部依赖不可用导致的失败、2 跳过；全量 Go 测试仍有一项既有迁移用例失败。**删除增量**：快闸 `TestDevMemoryItemsDelete*` 六个＋契约用例 110（全状态可删）

- **103** [项目诊断页（dev · 三页签合一）](103-项目诊断页.md) ✅（**已落地、已验收**，2026-11-30；**2026-12-03 增补页签栏常驻项目名＋侧栏项目行点击就地切换＋高亮（§2.4），已施工待用户验收**）
  - 落点：`web/src/{ProjectDiagnosticsView.vue,MemoryFilesView.vue,DialogueRetrievalView.vue,MemoryDiagnosticsView.vue,App.vue,TreeContextMenu.vue,api.ts}` + `web/e2e/project-diagnostics.spec.ts`；**后端零改动**（2026-12-03 的软删端点归 doc/102 §4.1）
  - 核心：取代 doc/101/102 的页面形态——项目右键「项目诊断」同源新标签页开 `/diagnostics?workspaceId=…&tab=dialogue|memory|files`，一页三页签（对话原文／Memory items／记忆文件）；恢复可收起项目侧栏（复用 `railOpen`，订阅 mutations＋SSE、跳过聊天机械）；`KeepAlive` 切页签保状态；诊断页内右键就地换项目；记忆文件页签接既有 `GET /api/dev/memory-file`（USER.md／项目 MEMORY.md 原文＋用量，parseError 用量未知）；顺带修收起态品牌行溢出 rail 致展开按钮被主面板盖住的全局布局 bug。**看准在诊断谁（2026-12-03）**：页签栏最左常驻「项目诊断 · <项目名>」＋workspaceId（三页签共用，此前只有 Memory items 页头写名）；诊断页侧栏项目行点击＝就地切换＋高亮（`data-testid=tree-project-diagnosing`），重复点当前行保持展开/收起，聊天页行为不变
  - 验收：前端 typecheck／build 绿；Playwright `project-diagnostics.spec.ts` 10/10；隔离引擎 8943＋Vite 5174 真实后端浏览器走查金色路径（截图 `tmp/103-项目诊断页/evidence/`）。既有无关失败 3 项（files／md-preview，ChatDock committed 代码＋真实数据 flaky，本任务 diff 不触及）

- **104** [Go 项目结构重构：主循环留在一包，旁边四套系统拆出去](104-Go项目结构重构.md) 🔶（**批次 1 · Dialogue 迁出已落地、已验收**（2026-11-30）；批次 2–4（Flow／编排／记忆）未施工；**2026-12-05**：[doc/109](109-记忆独立产品与模型配置.md) 提案把批次 4 并进它的第一包、提到批次 2、3 前面，待点头）
  - 落点（批次 1）：`internal/dialogue/`（14 个生产文件 + 13 个测试文件自 runengine 迁出）、`internal/app/`（组合根：迁移 hooks、召回组合器、对话事务端口、对话路由注入）、`internal/httpapi/`（信封写入）、`scripts/check-package-boundaries.sh` + `check-dialogue-boundary-types.go`（包边界机器检查）、`scripts/acceptance/dialogue_hybrid_workspace_lifecycle_live.sh`（入库）；`runengine` 无 `dialogue_*.go`、生产代码不 import dialogue。施工与验收记录：[doc/log/2026-11-30-104-dialogue](log/2026-11-30-104-dialogue/README.md)
  - 核心：`NewWorker` 的工具清单和 handler 链保持各一个函数；对话检索、记忆、Flow、编排各自成包，工具清单只替换原位置，召回组合与跨域事务由 `app` 注入。Flow 整体一包，Task／workspace／后台 job 同归 orchestration。不建 `agent`、`tooling`、`skills`、`persistence`、`eventing`
  - 完成线：不改 HTTP／SSE／帧／业务码／SQL／表结构、工具顺序与恢复行为；包依赖机器检查、全量 Go 测试／vet／build、四套系统的活体和契约矩阵通过；本文不授权改代码
  - 批次 1 验收：完成线 14/14；8/8 活体 EXIT=0（含新增 lifecycle 的 ES/Milvus delete/move 实证）；契约矩阵 681 过/1 模式互斥失败（用例 86，非回归）；六端点与施工前逐字节一致；`go test ./...` 无新增红。附带修正：索引自愈排除已软删会话的 run（doc/84 §6.3 删除持久性，回归测试钉住）；验收断言新增「▲ 争议」色（误报不判红）

- **105** [deferred 工具名录（先见名、再装载）](105-deferred工具名录.md) ⬜（方案待点头，2026-12-02 立项，未施工）
  - 落点（预计）：`internal/runengine/toolsearch.go`（名录渲染进 `tool_search` 描述；未施工，点头后出施工包）
  - 核心：deferred 目录（现状 ≡ `mcp__` MCP 工具）加一份**只含名字**的常驻名录，载具 = `tool_search` 描述（「门牌」）——装配点现成、可见性随门（没挂 `tool_search` 的子代理不见名录）、零新增注入通道；上限 200 条 + 溢出提示行；deferred=0 时描述逐字节同现状。装载语义不变：见名 ≠ 可用，点名 `tool_search` 后同 run 下一次调用即声明
  - 不动：client mode 终态底座（19v6-06 §6）、`mcp__`=deferred 机械规则、激活集只活一场 run（19v6-05 §5）——三条裁定一字不改；不做名+描述摘要层、不做点名装载新工具、不做跨 run 持久化。四 API 契约字节零变化、`expected.json` 不动
  - 推导：失败面从「不知道存在」收成「知道名但没装载／没搜中」（§3）；名录恒定前缀、缓存中性，14 条约 200 token、100 条约 1.2k token（§3.2 量级估算）；与复刻目标（摘要层先见名，19v6-06 §4.3）对齐；技能目录先例（doc/52 D28）同族对照

- **108** [对话召回改工具](108-对话召回改工具.md) ✅（**已落地、机器验收绿、待用户验收**，2026-12-04）
  - 落点：`internal/runengine/dialoguetool.go`（`DialogueRecallPort` + `search_dialogue`）、`internal/app/app.go`（摘 `SetDialogueQuery` push 块、注 port）、`internal/runengine/{store,worker}.go`、`internal/config/model.go`（提示词提醒）
  - 线二每轮 push 注入退役：`RecallComposer` 不再挂 dialogue 半边，每轮 run 起跑不发 ES/Milvus 查询；同一条检索链（`RecallDialogue`）改由模型主动调用的 `search_dialogue` 工具触发（direct 档、RAG=on 且 port 注入才注册；命中返回渲染块原样、零命中「没有检索到相关历史对话。」、错误「错误：…」回注）
  - 不变：`<dialogue-context>` 渲染字节、可见性口径、hybrid 索引栈、诊断端点与诊断页、线一 memory 注入、SSE 帧契约；变的值语义：`GET /api/memory/recall` 预览 `dialogueHits` 恒 0（用例 38 同批）；模型是否主动调工具登记在 `declared_not_asserted`，非模型兜底 = 注册门控单测 + 工具面分档快闸
- **109** [tako-mem：记忆独立产品（对齐 mem0 协议）与模型配置模块](109-记忆独立产品与模型配置.md) ✅（**方案已点头；第一、二、三、四包全部落地验收并合入 `main`**；`tako-mem`／简称 tm 只在 doc/109 内使用，mem0 指别人家的产品）
  - 落点（第一～三包，逐项见 doc/109 §12.3–§12.5）：子仓 `yk-tako-eino/third_party/yk-tako-mem`——`memory/`（内核＋结构化可见性 `memory_visibility.go`＋词面接口／ES／Milvus 稀疏 `memory_lexical*.go`＋PG／Milvus 向量 `memory_vector*.go`）、`modelconfig/`（用户表＋组织表 `org_model_slot_settings`）、`calllog/`、`tm/`（mem0 协议含 `/entities` 与 `/generate-instructions`、`/platform` 推送、`TM_CARRIER` 四装配、console API、APMPlus 热换）＋`cmd/tm/`＋`console/`（六页含「实体」tab）；宿主 `internal/runengine/{model_slots_api.go,modelconfig_host.go,org_model_slot.go,memory_vector_host.go,modelcall.go,trace.go,tenantmodel.go,tmpush.go}`、`internal/dialogue/dialogue_milvus.go`（全仓统一 `milvus/client/v2 v2.6.5`）、`internal/app/{memory.go,modelconfig.go,calllog.go}`；验收 `scripts/acceptance/{expected_mem0.json(39条),tm_pack2_live.sh(参数化TM_CARRIER),memory_vector_live.sh,memory_vector_milvus_live.sh,tm_pack3_org_slot_live.sh,tm_pack3_lexical_crash_live.sh}`
  - 四个部分：**模型配置模块·真源侧**（在 agent 平台：三格 agent／记忆抽取／embedding × 三级 用户→组织→实例，配置记录按用户存；记忆抽取没配落到 agent；子代理可自带模型、不加约束；缓存走本地缓存＋变更广播）、**模型配置模块·副本侧**（在 tm，收平台推送）、**记忆内核**（同一个 Go 包：tako 进程内直接链——postrun 登记与 run 定稿同一事务；tm 在请求内同步抽取）、**tm**（独立进程、带 Vue 控制台）
  - **模型配置只在主场填一次**：主场是 agent 平台；平台通过 tm 的写入接口把组织、用户、三格推进来（含批量导入）。C 端和 B 端是同一条路，C 端的组织是自动建的一人组织。tm 不连宿主的库、不用配置中心、不做 HTTP SDK；接入方不用建库——只推配置和对话（把自己的会话对象转成 `POST /memories` 的输入），索引空间在 tm 第一次见到某个 embedding 模型时自动建，控制台「配置」页只展示，另留空间接口（建、查、列、重建、删）给预先建或查看的接入方
  - tm 不发 API key，调用方带平台签发的 token；**不挂在 tako 进程上**（「挂端点」提案已作废）
  - 对外协议 = mem0 自托管 REST（路由／请求体／返回体以 mem0 源码为准），有意偏差六处：不提供 `/auth/*`／「admin」指本组织主人／`/configure` 不收密钥／没配 embedding 时 `search` 退回只做词面检索／多一个写入接口／检索候选取向量与词面两路并集、按名次合并（RRF）
  - 检索带向量，四种载体装配都做（①pg_search＋pgvector ②pg_search＋Milvus ③ES＋Milvus ④纯 Milvus 稀疏＋稠密）；`memory_items` 永远是真源；换 embedding 模型 = 后台按原文重算、建新索引空间再切换、可回滚；向量一个索引空间一个存放处（PG 一张表、Milvus 一个 collection），建的时候维度和索引一起定——原「列不写维度、精确检索」2026-12-06 被用户在开发库实跑证伪（不带维度的列建不了 HNSW／IVFFlat）
  - 改掉的旧边界：doc/96 §1「active 正文刻意不进 Milvus」只表示成文时的现状；doc/104 批次 4 提案并入第一包
  - 核过的前提：Milvus 服务端「Compatible with Milvus 3.0」（只读探针）；仓库 Go SDK `milvus-sdk-go/v2 v2.4.2` 没有 BM25 函数的客户端支持（第三包定升 SDK 还是走 REST）；mem0 core 的 `search` 本身是向量＋词面的混合打分
  - 三格都严格按用户（embedding 也是）：索引空间按 embedding 模型划分，换模型「谁换谁补」，Milvus 一个模型一个 collection、第一次见到自动建；**LLM 网关要接入、产品不锁死 LiteLLM**（用户 2026-12-06：「未必用Litellm」；doc/109 第 5.11 节）：第一包保证兼容（每格可填 OpenAI 兼容地址加一把钥匙，用会校验钥匙的假模型验；不起真代理），第四包开工第一步用选定实现打通真代理，再做代配与用量对账；本机无 docker 约束下默认推荐 Bifrost（`npx`／二进制，虚拟 key + 预算），LiteLLM 本机 pip 路线已实测起不来；日志按六个环节留痕（doc/109 第 7.6 节），出口两路：库表给控制台、APMPlus 给运维，APMPlus 的端点与 AppKey 可在控制台「部署设置」页改；代码放**一个**仓库 `Ykworm/yk-tako-mem`（2026-12-06 用户建，公开；骨架已推），tako 以 git 子仓库引入到 `yk-tako-eino/third_party/yk-tako-mem`，宿主写 require 加 replace、不用 go.work
  - 分四包（模型配置真源＋内核抽离＋PG 单库向量 → tm 独立服务＋推送＋控制台 → 其余载体 → LLM 网关落地）；mem0 的 `/requests` 先不做（用户：「那就先不留」）；HTTP 不做 SDK（用户 2026-12-05 定）；该文第 13 节已无待定项，设计选择全部拍定（网关具体实现第四包前再拍），等整体点头与第一包施工包；**库怎么放**（2026-12-06 用户定）：记忆库只有一份——宿主是 tako 时 tm 和 tako 连同一个 PG database（实跑：PG 跨 database 不能同事务），两个系统的表用 schema 完全分开（tm 的表在 `tm`、tako 的在 `public`），tm 接别的宿主时才用自己的 database（doc/109 第 9.5 节）；第一包不搬表，第二包 tm 接进来时一次性搬；**doc/109 已于 2026-12-06 从快照恢复**（此前被脚本误清空，见 `doc/log/2026-12-06-tako-mem方案交接与doc109清空-handoff.md`）

- **111** [模型供应商目录与页面配置](111-模型供应商目录与页面配置.md) ✅（**已落地，2026-12-09 待用户验收**；分支 `feat/111-provider-page`，push 冻结）
  - 一句话：内置供应商目录升级出模型元数据与思考档位，管理员在「模型供应商」页按模板填 key 启用（seal2 落 PG），三格从手填 ref 变成「供应商 → 模型 → 档位」级联；`web_search`/`web_fetch` 的 DeepSeek key 拆成租户级「网络工具」配置——LLM 随便切套餐，搜索抓取照常走 DeepSeek
  - 落点：目录 `internal/config/provider-catalog.json` v2＋加载器校验（`catalog.go`、`catalog_v2_test.go`）；宿主 `internal/runengine/{tenant_providers.go,tenant_providers_api.go,tenant_webtools.go,tenant_webtools_api.go}`＋`model_slots_api.go`/`org_model_slot.go`/`product_api.go`/`product_store.go`/`tmpush.go`/`websearch.go`/`webfetch.go`/`flow_v2_assembly.go`/`flow_v2_proxy.go` 扩展；子仓 `modelconfig/`（Slot 加 ProviderID/ReasoningLevel、`TenantProviderSource` 与 `ModelReasoning` 端口、Effective 物化链）＋`tm/`（副本两表加 `reasoning_level`、`buildChatModel` 收档位）＋`calllog/`（`reasoning_level` 列）；引擎渲染 `internal/config/{resolve.go,model.go,modelregistry.go}`（`model_reasoning_test.go` 两协议线上字节快闸）；前端 `web/src/{Configure.vue,ModelSlotCard.vue,ModelSlotDialog.vue,MembersView.vue,modelSlot.ts,configureApi.ts,providerCatalog.ts}`；验收底座 `scripts/acceptance/`（`{keyEnv}` 占位 + 厂商前缀映射）
  - 契约：用例 111/115 级联扩展 + 新增 118（目录端点）/119（租户供应商）/120（网络工具）/121（级联与档位）；业务码 121010–121012（doc/40 §4.2h）；tm 推送体加可选 `reasoningLevel`（空值键缺席，旧 tm 字节不变）
  - 实测与边界：DeepSeek／方舟 Agent Plan／MiMo Token Plan（`mimo-tokenplan`，2026-12-09 二判转正：key 是 `tp-` 前缀 Token Plan 套餐，走 `token-plan-cn` 端点，词表 none/low/medium/high）三条目真 key 实测 `verified:true`；标准版 `mimo` 与 GLM/OpenCode 只写代码与条目、标未实测；**档位 v1 只覆盖 openai 协议模型**（anthropic 协议模型无档位 values，tm 不发明 `budget_tokens`）；**Flow 链路不渲染档位**（代理透传请求体不 rewrite）
  - 关联：[doc/109](109-记忆独立产品与模型配置.md) §5.12（三级解析补租户供应商层与档位）、[doc/22](22-网络搜索.md)／[doc/57](57-网络抓取.md)（key 来源解耦）、[doc/40](40-响应信封统一.md) §4.2h、[doc/19-v6/19v6-04-验收-curl.md](19-v6/19v6-04-验收-curl.md) 用例 118–121

- **112** [LLM 网关与虚拟 key（109 第四包）](112-LLM网关与虚拟key.md) ✅（**已落地并验收 2026-12-09**：`ef7c2b4`/`4dbff8f`/`71ec04e`，子仓零改动，push 冻结；留档 [doc/log/2026-12-09-109-第四包](log/2026-12-09-109-第四包/README.md)）
  - 一句话：接入 Bifrost——组织把真实 key 放进网关，控制台给成员代配三格时后端调网关开虚拟 key（可限额度、按 key 看用量）写进成员三格并推 tm，成员什么都不用填；超额被拒原因可见；网关用量与本地 token 对账
  - 落点：宿主 `internal/runengine/{gateway_client.go,tenant_gateway.go,tenant_gateway_api.go,tenant_gateway_keys.go,tenant_gateway_keys_api.go}`＋`model_slots_api.go`（R8 软删推送）＋`internal/config/{modelregistry.go,resolve.go}` 与 `tenantmodel.go`/`memory_host.go`/`cmd/yktako/main.go`（catalogRef 链路）＋`internal/app/calllog.go`（对账右表）；前端 `Configure.vue`「LLM 网关」块＋`ModelSlotDialog.vue`「经网关代配」模式＋`MembersView.vue`；验收 `scripts/acceptance/{gateway_live.sh,flow_v2_fake_model.py 多 key,expected.json 用例 122}`；快闸 `tenant_gateway_test.go`/`catalog_ref_test.go`
  - 契约：`GET/PUT /api/tenants/:id/gateway`、`POST …/members/:user_id/gateway-slot`、`GET …/gateway/keys`、`PUT …/gateway/keys/:userId`、`GET …/gateway/usage`（均 admin）；业务码 121013–121016（doc/40 §4.2h）；存储 `tenant_gateway`/`tenant_gateway_keys`（seal2；VK 明文只进成员格子）
  - 探针与选型：Bifrost v2.9.0 真机（`tmp/109-tm4网关/阶段0-P1~P6`）——VK 当普通 Bearer（绿灯）、per-VK 用量拉得到（绿灯）、超限 402 `budget_exceeded`、禁用 403、档位透传正常；不评 Portkey
  - 关联：[doc/109](109-记忆独立产品与模型配置.md) §5.11/§11/§12.6、[doc/111](111-模型供应商目录与页面配置.md)（写径/级联/档位复用）、[doc/40](40-响应信封统一.md) §4.2h、[doc/19-v6/19v6-04-验收-curl.md](19-v6/19v6-04-验收-curl.md) 用例 122

- **110** [记忆线施工路线图](110-记忆线施工路线图.md) ✅（**执行顺序真源，2026-12-07 成文；第 0–4 步＋第 5 步第一～四包均已验收并合入 `main`**）。回答「现在该做哪一份方案的哪一个施工包、在哪个分支做、做完怎么合回来」；能力「做到哪了」仍看 doc/16。
  - 顺序与进度（2026-12-07）：①main 退回记忆线（已做）→ ②把 main 做过的三项搬到 109 worktree（**已施工完，未 commit／未 push**；契约四处登记为**用例 116**——109 的 111–115 已被模型配置占用）→ ③在 109 做第二批（`tmp/抽取输入分批/施工包.md`，§12 原 4 项待拍已全部收口：参考窗 64k 是用户定的，占用率 0.5／块内预筛不加／inrun 看全量按 doc/65 §4.7 与用户口径推出）→ ④修第一包登记的三条产品级缺口（**用户 2026-12-07 决定推后，等所有施工包做完再处理**）→ ⑤109 合并回 main → ⑥109 第二／三／四包（都还没有施工包）
  - 关键事实：109 worktree 在 `/Users/yuweikang/dev/ykcode/learn/yk-tako-109`（分支 `feat/109-tako-mem-pack1`，含 `origin/main` 全部历史 ＋ 3 个提交；**当前有未提交改动**——第 ② 步父仓 17 改 + 2 新、子仓 13 改 + 1 新）；记忆内核在 `yk-tako-eino/third_party/yk-tako-mem/memory/`；向量臂是正式实现（`memory_vector.go`／`memory_vector_search.go`／`embedding.go`）；子仓 gitlink 指 `e641530`、已推远端，分支自包含
  - 第 ① 条缺口的准确口径（2026-12-07 逐行核过）：向量任务处理完后没人标 `done` → 租约（2 分钟）过期 → 对账器补投 → 重跑。**真调 embedding 要「记忆还在 ＋ 还是 active ＋ 用户配了 embedding ＋ 空间对得上」四条都满足**，任何一条不满足时每圈只是空转查库。修法是消费者成功分支补一句 `CompleteMemoryJob`（已写进 doc/110 第 3 步，待施工）
  - 合并路径：分叉点 `c761070`；记忆线 25 个文件因第 ① 步已退回而不再冲突，剩 `doc/log/README.md` 一行索引可能撞，手工解

## 2. 历史存档（`doc/archive/`，不作施工面）

归档按两代分组，逐篇清单见 [doc/archive/README.md](archive/README.md)。

> 正文里出现 `doc/01`–`doc/15`、`doc/18`、`doc/19-v3/v4/v5`、`docs/superpowers/` 这类旧路径，都是当时的位置；按文件名到对应分组里找。

| 分组 | 内容 | 入口 |
|---|---|---|
| old-line | v6 之前的旧线方案与交接（01–15、18、XX、handoff-doc24），以及旧线 Web UI / MAF 的计划与设计（`plans/`、`specs/`） | [archive/old-line/](archive/README.md) |
| engine | 运行引擎 v3／v4／v5 | [archive/engine/](archive/README.md) |

## 3. 非方案内容

| 位置 | 文档 | 状态 | 说明 |
|---|---|---|---|
| `doc/blog/` | [叶子才是根：被 Eino 中断契约坑掉的一天](blog/被Eino坑的一天.md) | 非方案 | 工程故事；不作施工面 |
| `doc/` | [53-模块地图](53-模块地图.md) | 非方案 | 代码结构索引：顶层模块与小模块 → 落点文件与职责；讲「代码在哪一块」，不讲「该怎么施工」 |
| `doc/` | [55-Go 少见玩法辑录](55-Go-少见玩法辑录.md) | 非方案 | 代码阅读笔记：flock / SSE / Lua CAS / seatbelt 等 20 处不常见写法的落点、动机与代价；不作施工面 |
| `doc/` | [62-nanoMuse 记忆设计调研](62-nanoMuse记忆设计调研.md) | 非方案，调研记录 | 2026-11-04 读浙大开源个人 agent nanoMuse（Meta Muse 的开源平替，本地 clone 于 `ref-agent/nanoMuse/`）的记忆模块源码：写时防重／读时检索／闲时整理／全程留账四条机制与对 tako 记忆（doc/29）的借鉴清单；借鉴条目落地须另立方案篇；不作施工面 |
| `doc/` | [63-参照实现对照：子代理与折叠回查](63-参照实现对照-子代理与折叠回查.md) | 非方案，对照记录 | 2026-11-05 把根 README 里的对照表搬来正文：子代理（规格／回传／续跑／工具权限／嵌套／模型／运行形态）与折叠回查两张表，kimi 侧带代码指针、tako 侧带落点；只作对照阅读，不作施工真源 |
| `doc/` | [66-诉求对照：场景应用与生产就绪](66-诉求对照-场景应用与生产就绪.md) | 非方案，对照记录 | 2026-11-07 把两组外部诉求（应用侧：Trace／Replay／灰度／成本、高敏决策与人工审核、证据链、任务编排；平台侧：Compose／模型网关／基础设施／Metrics／版本管理／Feature Flag／灰度回滚／成本／Runbook）合到一篇逐条对现状：有 3、半有 3、无 4，并给依赖顺序；原 doc/66 与 doc/67 同日合并于此，不作施工真源 |
| `doc/` | [68-记忆检索的故事演示](68-记忆检索的故事演示.md) | 非方案，演示读物 | 2026-11-08：doc/65 §4.4 `search_memory` 语义的故事版演示——一场搬家 + 六个问题，覆盖 as_of 现实回放、include_history 改口链、removed 删除边界、过期退场；认知回放只作对比说明，现行工具不开放；参考脉络 Zep/Graphiti（借查询语义、不抄图谱存储）；不作施工真源 |
| `doc/` | [69-参照实现对照：rakazo 与 octop](69-参照实现对照-rakazo与octop.md) | 非方案，对照记录 | 2026-11-08：读 rakazo（`ref-agent/rakazo/`）与 Octop（`ref-agent/Octop/`）源码的对照——agent 管理（rakazo 的 Bot+Subagent 双形态、octop 的 Expert→Agent→Team 三层）、plugin（rakazo「静态声明不执行代码」vs octop「plugin.yaml+main.py 可执行包」）、skill（三家同构的 SKILL.md）；结论：rakazo 无 expert、octop 有、tako 无 plugin/expert/协作；只作对照阅读，不作施工真源 |
| `doc/` | [88-待决策-落地项目](88-待决策-落地项目.md) | 非方案，机会记录 | 2026-11-23：外部委托机会（TikTok 女装 AI 素材流水线）的需求原文、三块拆解、待问清单与量级判断；待决策，未接触对方；不作施工真源 |
| `doc/problems/` | [问题与方案库](problems/README.md)（43 条） | 非方案 | 决策档案：每条一个设计选择题——当时遇到什么、桌上有哪些候选、为什么这么裁、代价是什么、今天还成不成立；按模块分组，并在 `doc/53` 各小模块后反链 |
| `doc/assets/` | [系统架构总览](https://tako.docs.yktea.fun/assets/tako-architecture.html) | 非方案，交互图 | 2026-11-16 重基线：约 20 个责任节点讲清前端、接入、run worker、长任务、结果发布、模型、扩展与存储；点节点/连线看输入输出、代码与真源。静态版 `tako-architecture.png`（3840×2822）由 `scripts/export-architecture-poster.sh` 派生。五页共享 `tako-architecture.css/js`，`scripts/check-architecture-pages.mjs` 检查数据与链接 |
| `doc/assets/` | [单场 run 生命周期](https://tako.docs.yktea.fun/assets/tako-run-lifecycle.html) | 非方案，交互图 | 从 POST /api/runs 到定稿、记忆与显式续跑；含十种帧、runlog/模型输入/journal 分工、问答与 compact |
| `doc/assets/` | [长任务与多 Agent 编排](https://tako.docs.yktea.fun/assets/tako-orchestration.html) | 非方案，交互图 | 持久 Task、依赖调度、wait_task、shared/isolated、结果发布、后台 bash、通知恢复、同组修订与继任组 |
| `doc/assets/` | [数据、状态与存储](https://tako.docs.yktea.fun/assets/tako-data-model.html) | 非方案，交互图 | PostgreSQL 当前模型、四类 Redis 临时状态、项目 content/runtime、会话 wire、记忆双模式与多副本共享卷边界 |
| `doc/assets/` | [Flow 求值 step 驱动](https://tako.docs.yktea.fun/assets/tako-flow-driver.html) | 非方案，交互图 | 以真实跑通的 fl_01M83…2GMB 为例：driver 与 QuickJS runner 的五拍循环（选输入 → evaluating → 整批 accepted → 领工 → committed）、flow 四表、14 步全量回放与恢复重放；数据抄自开发库实查 |
| `doc/html/` | [在线站点](https://tako.docs.yktea.fun/) · 本地入口 `doc/index.html`、`doc/html/index.html` | 非方案，网页版 | 2026-11-16：每个已入库 md 对应一页网页版，由 `scripts/build-doc-html.py`（pandoc gfm→html5）生成并重写链接——doc 之间的链接转成 html、代码与脚本链接转成 GitHub blob、仓库里没有的（tmp/ 施工包、ref-agent 参考实现）去掉链接保留文字。**只转已被 git 跟踪的 md**（`doc/interview/` 等被 .gitignore 挡住的私有材料不入站）；内容以 md 为准，改了 md 要重跑脚本。`--check` 只比对不写盘、`--audit-only` 只查断链，都可进机器验收；`.github/workflows/pages.yml` 负责发布 |

## 4. `doc/log/` 记录

`doc/log/` 只放**某一时刻的交接、执行台账与文章**，按日期命名，不作为施工真源；需要了解「当时为什么这么做」时再读。清单与说明见 [log/README.md](log/README.md)。

| 日期 | 文档 | 类型 | 说明 |
|---|---|---|---|
| 2026-09-30 | [未提交改动审查交接](log/2026-09-30-uncommitted-review-handoff.md) | 交接 | 旧线未提交改动审查 |
| 2026-10-07 | [v6 现状与能力差距](log/2026-10-07-v6-gap-handoff.md) | 交接 | v6 现状快照与 pi／WeKnora 差距 |
| 2026-10-08 | [pre-T3 落地](log/2026-10-08-pre-t3-handoff.md) | 执行交接 | T3 之前的 lease／T1／T2 |
| 2026-10-08 | [子代理设计素材](log/2026-10-08-subagent-design-handoff.md) | 素材盘点 | 子代理设计的已核实素材 |
| 2026-10-09 | [Deferred loading：把工具 schema 移出前缀](log/2026-10-09-deferred-loading.md) | 文章 | 前缀缓存与工具 schema |
| 2026-10-12 | [溢出修复层一期落地](log/2026-10-12-overflow-handoff.md) | 执行交接 | 检出／救援链／截断检出 |
| 2026-10-16 | [溢出修复层二期 B2/B3](log/2026-10-16-overflow-b2b3-handoff.md) | 执行交接 | guard 救援链＋槽位落库 |
| 2026-10-19 | [多租户运行时现状交接](log/2026-10-19-多租户-handoff.md) | 现状交接 | 多租户全改后代码停在哪 |
| 2026-11-02 | [GAIA k=5：一个模型，两个 harness](log/2026-11-02-gaia-k5-两臂可靠性对照.md) | 文章 | tako／dsh 两臂 k=5 可靠性对照 |
| 2026-11-03 | [文档归属重构](log/2026-11-03-文档归属重构/README.md) | 变更记录 | `docs/` 并入 `doc/`、旧线归档、机器闸落地；执行流水见同目录 `tasks.md` |
| 2026-11-09 | [记忆两层方案演进](log/2026-11-09-记忆两层方案演进.md) | 演进记录 | 2026-11-07～08 的改稿过程；现行双模式方案以 doc/65 为准，本文不作施工真源 |

## 5. 新增／修改文档的规则

1. **编号与位置**
   - 主系列：`doc/NN-短标题.md`，编号递增，不复用已删编号。
   - v6 子系列：`doc/19-v6/19v6-NN-短标题.md`；index 与演进记录分别是 `19-运行引擎架构-v6.md`、`19v6-90-演进记录.md`。
   - 交接／文章：`doc/log/YYYY-MM-DD-短标题.md`；变更记录：`doc/log/<YYYY-MM-DD>-<方案名>/`。
   - 执行期台账：`tmp/<方案名>/`（本地，不入库），验收后按第 8 条留档。
2. **头注必须写四件事**：性质（方案／实现真源／讨论稿／存档）、状态（✅／🔶／⬜）、日期、代码落点。写了“未定案”的文档不能被当成施工真源引用。
3. **替代关系写在头注**：新文档取代旧文档时，旧文档头注加“已被 X 取代”，新文档写“取代 Y”；不删除旧文。
4. **同一机制只留一份真源**：其他文档只写指针，不复制条款；发现两处冲突，先改真源，再改指针。
5. **代码落点必须是真实路径**：没有代码就写 `—（文档／验收／记录）`，不要写已删除的包。
6. **新增或改状态时同步本索引**：同一提交里更新对应行；纯错别字修正除外。
   **动了产品能力的增减或状态翻转，同批还要更新 [doc/16](16-能力复刻总规划.md)**（§2 能力表 + §2c 横切契约 + 头注基线日期）——本索引是目录页，doc/16 是结论页，两个都得更，只更一边总纲的「现状」就是假的。收尾跑 `scripts/check-master-plan.sh`（比对本表 §1 的现行真源编号与 doc/16 的引用，漏引即失败）。
7. **四类归属**：现行真源（`doc/` 顶层编号文档）、决策档案（`doc/problems/`）、记录（`doc/log/`）、归档（`doc/archive/`）。四者不互相冒充。
   **时效变化不搬家，只改状态**：一篇方案过时了就在头注改状态或标「已取代」；只有被整代取代（旧线、旧引擎代际）才进 `doc/archive/`。
8. **施工包留档**：开工前由主 Agent 写 `tmp/<方案名>/施工包.md` 并交用户确认；开发模型随后一次完成大任务，机器验收后由主 Agent 终审。用户验收后，施工包**原样**搬进 `doc/log/<YYYY-MM-DD>-<方案名>/build.md` 并加状态头，此后冻结；结论提炼进同目录 `README.md`，随后删 `tmp/<方案名>/`。`build.md` 只记「当时怎么施工的」，与 `doc/NN` 冲突时以 `doc/NN` 为准。
