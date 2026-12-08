> **性质**：施工记录——只回答「当时怎么施工的」，不回答「现在该怎么做」。与 `doc/NN` 冲突时以 `doc/NN` 为准；不进任何机器检查。
> **状态**：以同目录 `README.md` 与代码为准。
> **结果**：代码已施工完成，落在 `feat/109-tako-mem-pack1`（**未 commit、未 push**）；子仓 vet+test 绿（主 Agent 独立重跑）；活体四场的字面判据全部达成。**但主判据（硬判据挡住真实的 `replace` 误判）本轮没有被真正检验到**——场景 B 那一场 15 轮裁决的「本轮动作」全是 0，模型没有出手，新规则没有机会生效。详见同目录 `README.md`「没做 / 未验证」。
> **未做项**：见同目录 `README.md` 的「没做 / 未验证」。
> **归档**：2026-12-08 原样搬入，此后冻结不再更新；`tmp/` 下的原目录按用户决定保留不删。

# 施工包 · 指向旧行的判据加固（提示词）

性质：施工材料（不入库，验收后按 AGENTS.md 搬 `doc/log/<日期>-<方案名>/build.md`）。
状态：**待用户点头**（2026-12-07 写）。
施工面：109 worktree `/Users/yuweikang/dev/ykcode/learn/yk-tako-109`（分支 `feat/109-tako-mem-pack1`），内核在子仓 `yk-tako-eino/third_party/yk-tako-mem/memory/`。
前序：同目录上一包 `tmp/merge交回LLM/`（已施工完，交付报告在 `tmp/merge交回LLM/交付报告.md`，主 Agent 复核见其 §4）。本包是它的第二步。

## 1 背景与决定

**用户决定（2026-12-07 23:22）**：上一包活体里查出「过度合并 + 丢事实」，用户在三个选项里选了 **「加强提示词判据」**——仍然只靠提示词约束，**程序不加任何机械校验**（这是用户口径：幻觉与加料用 prompt 控制）。

**已核实的现场（为什么必须动）**——上一包场景 B（题库 `129d1232`）的隔离库 `tako_live109m_2230_b`：

- 「用户正在考虑自己组织一场慈善活动，形式可能是慈善跑步或募捐晚宴，并向助手征求起步建议。」这一行 **superseded**，`superseded_by` 指向「用户参与组织了一场慈善瑜伽活动，为当地动物收容所筹集了 600 美元。」那条 **active** 行；继任行正文里**只有瑜伽**，筹办那几点全丢。全库除 Bike-a-Thon 那条（募捐）外，只有这条被取代的行还留着「跑步／晚宴」字样。上一轮同一题库（`tako_live109y_2115`）里它是**独立 active 行**。
- 同一模式第二次：「用户想了解更多关于可重复使用咖啡杯以及如何改用它们的信息。」superseded，继任行是「用户打算开始使用可重复使用的咖啡杯，目前正在考虑 KeepCup 和 Hydro Flask 两个品牌。」，「如何改用」这个点不在任何 active 行里。
- **动作类型已查实是 `replace`，不是 merge**：整场 ingest 只有两次裁决出了动作（`22:53:20` 与 `22:54:10` 各 1 个），每次只取代**一条**旧行并写**一条**新行；两行被取代行的继任者各不相同；两行与继任行都是 `layer=recall`（排除 `supersede_by_resident`，它要求继任者是常驻行）；`audit_log` 为空、remember 路径的动作不落 `memory_jobs`，所以动作类型是从拓扑推出来的（`merge` 至少取代两条目标，这里每次只有一条）。
- **共享提示词里其实已经有这条规矩**（`memoryDealPrompt`，`memory_deal.go`）：「op=replace **只用于同一件事改了口**……**两件不同的事不能 replace**：不同活动／不同金额／不同时间／不同对象就是两件事」。模型仍然犯了两次——它把「慈善活动 + 组织」当成同一件事、把「咖啡杯 + 改用」当成同一件事。**缺的不是「不许 replace 两件事」，而是「什么才算同一件事」的硬判据。**

**决定**：在**裁决阶段那一段**提示词里追加「判同一件事的硬判据」＋一条 merge「原样照抄」的收紧；不动共享提示词、不动去重阶段那一段、不加任何机械校验。

## 2 范围

做：

1. 裁决阶段提示词追加两段（§3.1）。
2. 提示词用例加断言（§5）。
3. 活体重跑：场景 A（证明加固没有把「同一件事的旧说法」一起挡住）＋ 场景 B（证明那两件事不再被顶掉）＋ 场景 C／D 回归（§6）。

不做（越界即返工）：

- **不加任何正则／硬事实／词集校验；不加第二次 LLM 复核；不改任何 Go 逻辑**（只改提示词字符串与测试）。
- 不动共享提示词 `memoryDealPrompt`、不动去重阶段那一段（`memoryDealPhaseLine` 的 dedupe 分支）、不动上一包换上的 merge 合成那句与另外三句。
- 不动 `liveChanged()`、块内预筛、丢条日志、写库事务与既有校验、`memoryDealTargetsOK` 等。
- 不改文档（doc/65 / doc/110 / doc/16 由主 Agent 同批改，见 §9）；不改 `run_eval.py`；不动 doc/72 / 74 / 75 / 76。
- 不 commit、不 push。

## 3 已拍定的设计

### 3.1 提示词（追加到 `memoryDealPhaseLine` 的**裁决**分支末尾）

在现有四句（允许动作与不许 insert／同一件事的旧说法要 merge／merge 分点合成那句／merge 只在同一件事时用）之后**追加**下面两段，一个字都不要改前面的：

```
- **指向旧行的动作（replace / merge / supersede_by_resident）只许指向「同一条事实的旧说法」**。判是不是同一条事实，按下面几条硬判据，**任何一条不满足就是两件事**，不许指向它：
  · 一条是**计划／打算／考虑／想了解**（还没发生），另一条是**已经做过／正在做／已经发生** → 两件事；
  · 一条讲**自己筹办**的活动，另一条讲**参加或协助别人组织**的活动 → 两件事；
  · 一条讲**想学／想了解**某件事，另一条讲**已经决定怎么做**（选了哪个品牌、哪种方式） → 两件事；
  · 金额、日期、数量、专有名词、否定词任一处不同 → 两件事。
  **拿不准就当成两件事**：这条 item 在这批记忆里没有归宿时，就不要输出指向旧行的动作（程序会在收尾按新事实写一条新的）。**宁可多留一条旧行，也不要把一件不同的事顶掉。**
- merge 的「原样照抄其中一条」只在两条说的是**完全相同的事实**（只是措辞不同）时用；只要一条里有另一条没有的**任何一点**（哪怕只是一个限定词），就必须把两边的点**全部**写进 content，不许只留一条。
```

- 输出形状不变；`points` 字段的容忍不变；不许 `insert` 不变。
- 这两段**只加在裁决分支**，共享提示词与去重分支保持原样（用例要钉住这一点）。

### 3.2 必须保持的既有行为

契约字节零变化；七步流程、预算算式、块内预筛、`liveChanged()`、`already_current` 放宽、其余丢条原因与日志、写库事务，一个字不动。

## 4 接缝（按函数名找，别信行号）

| 文件 | 函数 |
|---|---|
| `memory/memory_deal.go` | `memoryDealPhaseLine`（裁决分支末尾追加两段）、`memoryDealPrompt`（**不动**，但用例要断言它不含新判据） |
| 测试 | `memory/memory_deal_merge_test.go` 的 `TestMemoryDealJudgePhaseLineCarriesMergeRules`（加断言） |

## 5 测试

1. **提示词防误删**：裁决那一行含「计划／打算／考虑／想了解」「自己筹办」「想学／想了解」「拿不准就当成两件事」「宁可多留一条旧行」「完全相同的事实」；且**共享提示词与去重分支都不含**这些字样（证明只加在裁决阶段）。
2. **既有端到端用例全部保持绿**：`TestMemoryCrossBlockMergeIntoOneRow`、`TestMemoryCrossBlockMergeMissingWordsStillApplies`、`TestMemoryLiveChangedDropsMergedRowFromNextDeal`、`TestMemoryJudgeMissingWordsMergeStillApplies`、`TestMemoryDealParseToleratesPointsField`——一条都不许改。
3. **变异验证**：把追加的两段临时删掉 → 用例 1 红；逐字还原（备份 + sha256 比对）后全绿。

## 6 活体完成线

环境照上一包：新起干净隔离库 ＋ 隔离 Redis ＋ 引擎（端口用 8957–8999 里空闲的，起前 `lsof` 确认；**不许动 8901 / 8943 / 6390**）；模型槽照旧（`agent` / `memory.extract` 走租户 runtime-config 的 `deepseek/deepseek-flash`，`embedding` = `aliyun-tokenplan/qwen3.7-text-embedding`）。上一包的搭建脚本在 `tmp/live-109-merge/`（`setup_a.py` / `setup_b.py` / `seed_a.py` / `remember_a.py` / `ask_b.py` / `start_engine.sh`），照做法重搭一套新的，**别复用旧库**。

- **场景 A · 跨块 merge 现场**（证明加固没把「同一件事的旧说法」一起挡住）：候选 ＝「用户住在北京。」＋填充行＋「用户住在上海（旧）。」；`POST /api/memory/remember` 传「我搬到上海了」。
  - 判据：`state='active'` 且含「上海」的行**恰好一条**；日志有一条 merge；合成正文抄进报告；`select count(*) from memory_items where content like E'%\n%'` 为 0。
  - **达不到就是加固写过头了**——如实写「未达成」并把模型原文贴出来。
- **场景 B · 题库 ＋ 不再丢事实**（本包的主判据）：`129d1232`。
  - **先等向量落库再提问**：上一包首跑答 $5,250，根因是瑜伽那行的 embedding 比 run 起点晚 11 秒落库（竞态，与本包无关）。ingest 完成后轮询到没有在飞的 embed 任务（引擎日志里 `memory vector done` 不再新增）再问；若仍然缺行，复问一次并把两次都写进报告。
  - 判据 ①：三条金额行各是独立 active 行（慈善瑜伽 600／慈善步行 250／Bike-a-Thon 5,000），金额行没有被取代。
  - 判据 ②（**本包核心**）：「计划／考虑自己办慈善活动」那两点**必须在某条 active 行里**——查 `content ~ '跑步|晚宴|筹款|慈善跑'` 至少命中一条 active 行，且该行不是瑜伽那条；上一包这一条是 superseded、内容丢了。
  - 判据 ③：咖啡杯「想了解更多…如何改用」那一点必须在某条 active 行里（查 `content ~ '了解|改用|如何'` 命中含可重复使用咖啡杯语义的那条）；上一包这一条被顶掉了。
  - 判据 ④：答案 **$5,850**（`ingest=remember`）。
  - 判据 ⑤：库里 `state<>'active'` 的行逐条列出并说明每一条为什么被取代（人工判读有没有再出现「不同的事被顶掉」）。
- **场景 C · 超预算**：小窗引擎复现「超预算明确失败」，文案与上一轮逐字相同（上一轮原文在 `tmp/live-109-merge/engine-C.log`）。
- **场景 D · 契约**：`assert_contract.py`（引擎带 `-task-interval=-1s`；环境带 `TAKO_PG_DSN`/`TAKO_PSQL`/`TAKO_WS_ROOT`/`TAKO_DIALOGUE_RETRIEVAL=pg_search`），结果与上一轮一致（PASS 754 / FAIL 0 / SKIP 5）。
- 达不到就如实写「未达成」＋模型原文与日志，**不许伪造通过**。

## 7 交付证据（缺一项不算完成）

- 两个仓库 `git status --short` 与 `git diff --stat` 的开工与交付各一次，逐项对比（**改动面应当只有** `memory_deal.go` 的提示词与那一个测试文件）。
- 子仓 `go vet ./...` ＋ `go test -count=1 ./...`；宿主 `go vet ./internal/runengine` ＋ `go test -count=1 ./internal/runengine`（**宿主套件同一时刻只能跑一个**）。
- `scripts/check-master-plan.sh`、`scripts/acceptance/check-expected.sh`、`scripts/check-package-boundaries.sh` 输出；`check-doc-layout.sh` 在 109 是既有红（doc/72/74/75/76），别去改那四篇。
- 活体四场的真实结论与证据：场景 A 的合成正文原文与库终态；场景 B 的 ①–⑤ 逐条查库输出与答案；场景 C 文案；场景 D 结果。
- 与本包不一致之处逐条列出。

## 8 禁止事项

- 不许 `git checkout` / `restore` / `stash` / `revert` / `reset`；109 worktree 里叠着多轮未提交改动，不许覆盖别人在途的改动。
- 不 commit、不 push；绝不调 `DELETE /api/dev/reset`；不碰 `tako` / `tako_cookie` / `tako_mem109` 三个库。
- **脱敏纪律（硬要求）**：这台机器上 `ps` 的输出带着凭证样赋值（用户自己那个 8901 引擎的启动命令行），上一包有两个 worker 的回合因此被平台拦掉。**不许跑未过滤的 `ps` / `ps aux` / `ps -Ao command`**——看端口与进程用 `lsof -nP -iTCP:<端口> -sTCP:LISTEN` 或 `pgrep -f <窄模式>`；确实要列命令行时必须管道过滤 `sed -E 's/(SECRET|KEY|TOKEN|PASSWORD)=[^ ]*/\1=<redacted>/g'`。**不许把任何密钥值打印出来**（不 `cat .env`、不 grep 出值、不写进报告／日志／命令行）；引擎要的两个变量用 `set -a; . <.env>; set +a` 走环境。读带示例密钥的文档段落前先过滤。
- 不许悄悄截断、不许降级成「挑一批」；不许伪造通过。
- 文档改动不由你做（见 §9）。

## 9 文档同步（主 Agent 同批做，不在施工范围）

- doc/65 §4.7：裁决提示词那段补上「指向旧行的硬判据」；写库准入那句（现写「程序不做词面校验」）补一句「同一件事的判定由提示词约束，程序不拦，误判会丢被顶掉那条的内容」；§7.2 里「merge 引入新词」那条删掉。
- doc/110：登记本包与结论（含上一包活体实测的两次 replace 误判、以及向量落库竞态这条新发现）。
- doc/16 头注：按 AGENTS.md 同批更新状态基线（能力表未翻，本次是提示词判据加固）。
