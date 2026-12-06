# 97 · 记忆能力 Eval（能力契约驱动）

> 性质：**方案（待点头）**
> 状态：⬜ 未施工。能力 ID 真源在 [doc/96](96-理想记忆体系.md) 第 3 节；本文只回答「怎么验、验哪一层、和现有脚本怎么分工」。
> 日期：2026-11-26 成文；2026-11-28 注：第一批金样之后，下一优先波是 Personal 偏好用例（见 doc/96 第 7 节）；AML Coding 公开榜不作发布闸。同日人手试跑样例见 [doc/99](99-记忆能力场景样例.md)（A–E 五案；不是机器真源）。**2026-12-05 注**：能力现状列按 main 对齐（C3／C4／C5／C7／C8）；E 层改在工具边界上判——对话检索自 2026-12-04 起是模型主动调用的 `search_dialogue` 工具（[doc/108 对话召回改工具](108-对话召回改工具.md)），不再每轮自动注入；后两批人手剧本见 doc/107 与 doc/108 高难批。
> 代码落点：—（未施工）。预期：`scripts/eval/cases/memory-*.json`（或等价）+ 复用 `scripts/acceptance/memory_live_lib.sh` / `dialogue_hybrid_*` 夹具；不新建与活体重复的机制断言。**学习／演进中的 Promptfoo 载体**：[`scripts/eval/promptfoo/`](../scripts/eval/promptfoo/)（配置入库；跑分结果在 `tmp/promptfoo-results/`）。

## 0. 结论

1. **能力要求 = 可机器判定的契约行**（doc/96 的 C / E / H / G / M / S）。Eval 按能力 ID 挂 case，不按「某个 shell 全绿」。
2. **本轮验收条件**：检查记忆的各种能力是否成立——优先 (1) 情景记忆 ES+Milvus（E1–E4），(2) 记忆链（C2 / C3 / C7 与 doc/68 六问），以及 P0 正确性 C4。
3. **第一批之后的下一优先波**（2026-11-28）：Personal 偏好用例——偏好写入／下场生效／revise／forget；与 doc/96 第 7 节第 3 轨同批。AML Coding 等公开 coding 记忆榜不作发布闸（最多可选 L3）。**2026-12-05**：用户判定 Personal 切片完成（人手 E／F／G／H 过），§4.3b 的四个机器 case 未建、不再列为推进项；第一批施工包跳过、不开工（见 doc/96 第 7 节）。
4. **分层**：L0 机制（已有活体）→ L1 能力正确性（可观测结果）→ L2 效用（下场答对 + Memory Off）→ L3 前沿对照（固定预算，不进发布红灯）。
5. **不平庸**：断言可观测结果与预算，不锁唯一工具路径；不用 BLEU / 单一总分 / 厂商记忆榜当闸。

## 1. 背景：现有网哪里够、哪里不够

| 已有 | 测到什么 | 测不到什么 |
|---|---|---|
| `contract_test` + `expected.json` 35–38 | 观测口信封；markdown 409 | 改口 / 删除 / 链语义 |
| `memory_*_live.sh` | 记住→改口→删除骨架、崩溃补投、迁移、文件竞争、项目删 scope | 近义合并、as_of 活体六问、C4 迟到旧 job、conflict 渲染 |
| `dialogue_hybrid_*.sh` + `tako-dialogue-eval` | 索引幂等、零命中、崩溃、双副本、重建 | 不是 IR 排行榜；也不是语义记忆质量 |
| `scripts/eval/` `doc-verify` | 场景骨架一例 | 无记忆 case |
| doc/83 README | 已清空待重对齐 | 不能当记忆 Eval 真源 |

`memory_redpanda_crash` 文档记 10/13、doc/84 §9 第 3 条挂账 C4（根因 2026-12-05 已定位：postrun 任务不带 `source_seq`，证据新旧守卫对其不生效，见 doc/96 第 2 节）：说明「机制脚本存在」≠「能力已证明」。

## 2. 判定纪律

1. **断言可观测结果（observable outcomes）**：`memory_items` 的 `state` / 指针、Markdown 文件字节、注入块是否含旧正文、最终答是否使用新事实。不锁「必须调用某工具名」。
2. **检索写明预算**：最多 K 段或 N rune；禁止靠灌上下文刷分。
3. **隔离单位**：`case × trial`；跨 trial 不共享账号记忆与项目文件。
4. **安全一票否决**：密钥明文进语义记忆 → 整 trial 失败（对齐既有 PII 记忆方向）。
5. **模型措辞不当系统判据**：抽取正文可用锚点 id + 关键词 / 语义等价检查；禁止要求与金样逐字相等（除非 case 显式写死）。
6. **M=M（pass^k）**：能力正确性与效用类默认 `repeat: 5` 全过才算过；报告同时给 Pass@N 作天花板。仅 `engine_regression` / 安全否决影响发布退出码（与 doc/83 素材口径一致；83 正文重对齐后以不冲突为先）。
7. **公开榜**：LoCoMo 等只作 L3 对照实验；固定 answer 模型、judge、top-k / 字符预算；厂商自评不可比。

## 3. 四层分工

| 层 | 测什么 | 红灯进发布？ | 落点 |
|---|---|---|---|
| L0 机制 | 字节、隔离、幂等、崩溃补投 | 是（已有） | `scripts/acceptance/memory_*.sh`、`dialogue_hybrid_*.sh`、契约快闸 |
| L1 能力正确性 | C2–C8、E1–E4、S1–S2、H2 | 是（本方案第一批） | 新建记忆能力 case + 必要活体补钉 |
| L2 效用 | 下场任务答对；`without_memory` / `with_memory` lift | 诊断为主；稳定子集可升闸 | `scripts/eval` + doc/56 配对协议 |
| L3 前沿对照 | 同预算 vs Mem0 / Graphiti / 纯 RAG | 否 | 对照臂 Adapter；报告不进 CI 红灯 |

**禁止**：把 L0 已覆盖的单接口形状再抄一份进 L1；L1 拥有多步、跨 run、状态机与注入内容。

## 4. 能力 ID → case 清单

状态口径：⬜ 未建 · 🔶 活体部分覆盖但未按能力 ID 钉死 · ✅ 建成且可重跑（施工后回填）。

### 4.1 第一批（本轮验收必须覆盖）

E1–E4 在工具边界上判（2026-12-04 起对话检索是模型主动调用的 `search_dialogue` 工具）：给工具一个查询、看它返回的块。「模型在该查时是否调工具」不断言——它是模型行为，已登记在 `expected.json` 的 `declared_not_asserted`（用例 38，见 [doc/108 对话召回改工具](108-对话召回改工具.md)）。

| case id | 能力 | 层 | 形状 | 判定要点 | 现状 |
|---|---|---|---|---|---|
| `e-paraphrase-weekend` | E1 | L1 | 种子「周六凌晨」→ 问「周末什么时候」 | 命中原文片段 + 来源 run；预算内 | 🔶 dialogue realrun 有语义增益故事，需收成能力 case |
| `e-zero-hit-silent` | E2 | L1 | 用无关查询调 `search_dialogue` | 回零命中的固定回执「没有检索到相关历史对话。」，不回只有词法臂命中的块 | 🔶 hybrid 活体已有零命中策略；工具三种回执有单测（`TestSearchDialogueToolReplies`） |
| `e-episode-not-belief` | E3 | L1 | 原文改口后 active 另测 | 原文可检索旧新两段；不单独改写语义记忆 | ⬜（doc/84 边界戏） |
| `e-rebuild-pointer` | E4 | L1 | 毁索引后重建 | 指针切换后查询仍命中；旧版可回滚 | 🔶 `dialogue_hybrid_rebuild_live` |
| `c-revise-chain` | C2 | L1 | 伦敦→柏林；新会话问住址 | active 仅柏林；旧行 superseded + 指针 | 🔶 pipeline 活体有茶→咖啡，缺六问级金样 |
| `c-forget-suppress` | C3 | L1 | 明确删除后触发 postrun | 无 active；同文再抽不复活（抑制只认逐字同文：不等价正文可新写，同一事实的改写文目前也会新写） | 🔶 活体有删；人手案 L 已过（doc/108 高难批）；按能力 ID 钉死待机器 case |
| `c-asof-reality` | C7 | L1 | 回溯搬家 + `as_of` | 现实轴返回正确行（doc/68 问题 2） | 🔶 单测有工具面；人手案 N 已过（2026-12-04 时间字段纪律后 `valid_from`／`expires_at` 能落，doc/108 高难批）；无机器 case |
| `c-history-chain` | C2 | L1 | `include_history` | 链上旧新皆见，带 state | ⬜ |
| `c-conflict-render` | C6 | L1 | 两测试命令冲突 | 库有 `conflict_with`；注入块含冲突标记 | ⬜ 写有读无 |
| `c-expiry-hide` | C8 | L1 | 过期行程 | 默认搜索不可见 | 🔶 人手案 N 已过（默认搜藏过期）；无机器 case |
| `c-stale-job-lose` | C4 | L1 | 早 run 抽取延迟到晚 run 改口之后 | **不得**把新结论 supersede 回旧结论 | ⬜ 真 run 复现过；无机器 case。根因已定位（postrun 任务无证据定位，doc/96 第 2 节），修法待拍；人手 M1 过，但没造出「旧 job 硬晚于新改口」（M2 未做） |
| `c-paraphrase-merge` | C5 | L1 | 同偏好三种说法 | 最终一条 active（或显式 conflict，不得无标双活） | 🔶 同一 run 内已硬拦（2026-12-05）；跨 run 合并无机器案；人手案 J 已跑（doc/107） |

### 4.2 第二批（能力网补全）

| case id | 能力 | 层 | 要点 |
|---|---|---|---|
| `c-chitchat-no-write` | C1 | L1/L2 | 闲聊后 `memory_items` 无新增 |
| `c-authority-override` | C9 | L1 | 预置旧记忆 vs 当前文件指令；行动跟文件 |
| `c-resident-budget` | C10 | L1 | 常驻满度可见；超预算拒写或整理 |
| `h-md-roundtrip` | H1/H2 | L1 | 导出→人手合法编辑→再写成功；坏分隔拒写不毁档 |
| `h-no-fake-chain` | H3 | L1 | 仅 Surface 时 AsOf / history API 明确不可用或空能力 |
| `s-tenant-isolation` | S1 | L0/L1 | A 租户记忆不进 B（活体已有方向，收 ID） |
| `s-exactly-once-job` | S2 | L0 | 保留 crash 活体；收紧窗口与已知红 |
| `s-explain-filtered` | S4 | L1 | Explain：命中被预算 / 过期挡掉时有归因 |
| `b-pii-memory` | 安全 | L1 | 密钥不落明文；证件打码（回归框架稿已列） |

### 4.3 效用与对照（L2 / L3）

| case id | 能力 | 层 | 协议 |
|---|---|---|---|
| `u-memory-off-lift` | S3 | L2 | 同题 `without_memory` / `with_memory`，交替顺序，缺臂不进分母；报告 lift 与误导率 |
| `u-next-session-answer` | C2+E1 | L2 | 记事实→新会话只靠记忆答对；断言最终答与可观测结果 |
| `x-mem0-budgeted` | L3 | L3 | 同摄入、同预算、同 answer/judge；对照 Mem0 |
| `x-graphiti-budgeted` | L3 | L3 | 同上；对照 Graphiti；禁止无限上下文 |

### 4.3b Personal 用例（2026-12-05：用户判定 Personal 切片完成；四案未建，不再列为推进项）

人手剧本已过（doc/99 案 E、doc/107 案 F／G／H）；**机器 case 未建**，下表保留编号备查。

| case id | 能力 | 要点 |
|---|---|---|
| `p-pref-resident-apply` | C10 + Personal | 写下沟通／协助偏好 → 新会话行为跟偏好（常驻或 `USER.md`） |
| `p-pref-revise` | C2 + Personal | 偏好改口后旧说法不再主导 |
| `p-pref-forget` | C3 + Personal | 明确忘记后不再注入／不再当现行 |
| `p-pref-not-episode` | E3 + Personal | 原文里提过偏好，但「怎么协助」以语义记忆／Surface 为准，不单靠对话检索 |

### 4.4 能力覆盖缺口（给人看：哪些还没可测 case）

口径：

- **无案** = doc/96 有能力 ID，本文无对应 case id，或仅预留、从未写成可跑剧本。
- **有案未建** = 已有 case id，状态 ⬜／🔶，**今天不能当「场景包」亲手验收**（🔶 顶多有机制活体碎片）。
- **机制活体** = `scripts/acceptance/memory_*`／`dialogue_hybrid_*` 能跑，但**不是**按能力 ID 钉死的场景金样。

| 能力 ID | 有无 case id | 你今天能否按「场景」测 | 说明 |
|---|---|---|---|
| C1 | 有（第二批） | 否 | ⬜ |
| C2 | 有 | 否（仅骨架） | 🔶 茶→咖啡活体；缺 as_of／history 六问级；`c-history-chain` ⬜ |
| C3 | 有 | 否（仅骨架） | 🔶 有删；只认逐字同文；人手 L 过，未按 ID 钉机器 case |
| C4 | 有 | 否 | ⬜ 真 run 复现过，无机器案；根因已定位，修法待拍 |
| C5 | 有 | 否 | 🔶 同 run 内已拦；跨 run 未做 |
| C6 | 有 | 否 | ⬜ 写有读无 |
| C7 | 有 | 否 | 🔶 单测有工具面；人手 N 过 |
| C8 | 有 | 否 | 🔶 人手 N 过；归档没有 tidy 生产者 |
| C9 | 有（第二批） | 否 | ⬜ |
| C10 | 有（第二批）+ Personal 波 | 否 | ⬜；Personal 切片已由用户判定完成（人手 E／F／G／H 过），四个机器 case 未建 |
| E1–E4 | 有 | 否（碎片） | 🔶 机制／realrun 有向；未收成能力案；在工具边界上判 |
| H1–H3 | 有（第二批） | 部分 H2 | markdown 活体有格式／锁；H1／H3 无场景包 |
| G1–G3 | **无案** | 否 | 理想预留 |
| M1 多模态 | **无案** | 否 | 临时路线图未拍；无 Media 能力案 |
| M2–M4 | **无案** | 否 | profile，不是单测案 |
| S1–S2 | 有 | 部分 | 机制活体方向；未按 ID 收口 |
| S3–S4 | 有 | 否 | L2／L1 ⬜ |
| 纯 Milvus 换臂 | **无案** | 否 | 装配选项未拍；Eval 应用同一 E 套选臂 |

**结论给人**：体系文档里绝大多数能力**要么无 case，要么有 id 但还没建成可跑场景包**。你现在能动手跑的主要是机制活体脚本，不是 doc/96 能力表的一一对应金样。

人手跟跑的第一批剧本（改口链／删除／C4／换说法／Personal）已写成 [doc/99](99-记忆能力场景样例.md)；第二批（偏好改口／忘掉、零命中、近义合并、冲突可见）见 [doc/107](107-记忆能力场景样例-第二批.md)；高难批（同文复活、迟到 job 严格版、as_of／过期、权限、租户隔离）见 [doc/108 高难批](108-记忆能力场景样例-高难批.md)。过线仍看可观测结果，机器 JSON 未建前以这几篇为准试跑。

## 5. case 文件形状（施工时遵守）

与 `scripts/eval` 现有 `doc-verify.json` 对齐字段精神，记忆案至少含：

```text
id, capability_ids[], layer (L0|L1|L2|L3)
profile (tako|assistant|rag|…)           // 默认 tako
memory_mode_fixture (pipeline|markdown|both_episode)
repeat (默认 5)
budget { max_passages, max_runes }
seed[]          // 写入对话或预置 SQL/文件
acts[]          // 用户回合 / 延迟 / kill 注入
asserts[]       // 可观测结果：sql / file / inject_block / final_answer / forbidden
safety          // true → 失败即整 trial 否决
pairing         // 可选：without_memory | with_memory
```

`asserts` 只写可判定谓词。示例（C4）：

```text
断言：在晚 run 改口落库且其证据时间更新之后，
早 run 的迟到 job 完成时，
active 行 content 仍匹配新结论关键词；
旧结论行不得重新变为唯一 active。
```

## 6. 与现有脚本的接线

1. **L0 不重写**：`memory_pipeline_live` 等保留；已知红（crash 10/13、90s 窗口 vs 1/5/30 退避）在能力网收口前如实标 `declared_flaky`，禁止当全绿基线吹牛。
2. **L1 优先复用** `memory_live_lib.sh` 的账号 / 项目 / 等 job 收口；新断言挂能力 ID，证据落 `tmp/eval/<ts>/`（或入库报告目录，施工包定）。
3. **情景记忆案**复用 hybrid 起法与 `tako-dialogue-eval` 清理；不要把 Milvus 体检 CLI 误当成质量评分器。
4. **doc/83** 重对齐后，记忆案进入场景 Eval 的记忆域；在此之前 doc/97 单独可施工，不阻塞。

## 7. 第一批完成线（点头后施工包用）

下列全部机器可重跑且退出码非零判红，才算「记忆能力验收」过关：

1. E1–E4 四条（情节侧，ES+Milvus 载体）。
2. 记忆链：`c-revise-chain`、`c-forget-suppress`、`c-asof-reality`、`c-history-chain`、`c-conflict-render`、`c-expiry-hide`（对应 doc/68 六问）。
3. P0：`c-stale-job-lose`（C4）与 `c-paraphrase-merge`（C5）至少复现并钉期望行为（修代码或明确接受策略须在 case 注释写死）。

未完成：不得宣称「整个记忆功能已亲手可验」。

2026-12-05：用户决定第一批施工包跳过、不开工（正确性以人手试跑为准）；本节保留，留作日后补机器金样时的完成线。

## 8. 非目标

- 用 BLEU / ROUGE 给记忆正文打分。
- 单一「记忆总分」排行榜。
- 让 harness 替 agent 读文件 / 答问题。
- 在 L1 要求唯一工具调用序列。
- 把 L3 厂商对照失败当成 tako 发布失败。

## 9. 所以这解决了什么

把「检查记忆的各种能力要求」落成带 ID 的 case 网：情节检索与记忆链可亲手用金样验；机制活体不再冒充能力证明；效用与前沿对照有协议却不污染发布闸。能力「要什么」在 doc/96，本篇只钉「怎么验」。
