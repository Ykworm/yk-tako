> **性质**：施工记录——只回答「当时怎么施工的」，不回答「现在该怎么做」。与 `doc/NN` 冲突时以 `doc/NN` 为准；不进任何机器检查。
> **状态**：以同目录 `README.md` 与代码为准。
> **结果**：代码已施工完成，落在 `feat/109-tako-mem-pack1`（**未 commit、未 push**）；子仓 vet+test 绿、宿主套件绿；活体场景 A／C／D 达成，场景 B 部分达成（首跑 $5,250 是向量落库竞态、复问 $5,850）。**这一轮活体查出两次 `replace` 误判**，由同日的「指向旧行的判据加固」包处理。
> **未做项**：见同目录 `README.md` 的「没做 / 未验证」。
> **归档**：2026-12-08 原样搬入，此后冻结不再更新；`tmp/` 下的原目录按用户决定保留不删。

# 施工包 · merge 交回 LLM（分点合成 ＋ 去掉词面校验）

性质：施工材料（不入库，验收后按 AGENTS.md 搬 `doc/log/<日期>-<方案名>/build.md`）。
状态：**待用户点头**（2026-12-07 写）。本包按用户口径重写，**取代**同目录上一版「merge 硬事实校验」（正则硬事实那版已作废，不要照它施工）。
施工面：109 worktree `/Users/yuweikang/dev/ykcode/learn/yk-tako-109`（分支 `feat/109-tako-mem-pack1`），内核在子仓 `yk-tako-eino/third_party/yk-tako-mem/memory/`。

## 1 背景与决定

用户口径（2026-12-07）：

> 现在不就是两句合并吗，只需要用 llm 判断是否一致，一致就留下其中一个，然后如果真的要合并，就分别分析两句的内容，分点列出，然后合并，就相当于两个 list 进行语义合并并转为一行句子，至于幻觉和 llm 给它加料就用 prompt 控制。

已核实的现状（为什么现在必须动）：

- 真源 doc/65 §4.7 写库准入原文：「merge 不得引入原文没有的新事实；使用 pg_search tokenizer 做词集校验，校验能力不可用时拒绝 merge，不悄悄放行」；§4.8：「merge 引入新词 → 拒绝」。
- 代码做的**方向相反**：`mergeWordSetOK`（裁决阶段）与 `mergeAction`（写库侧）都要求「旧行每个词都必须出现在合成正文里」。后果：真源要的防编造**根本没实现**；正常合成被误杀，模型只能逐字拼成「用户已搬到上海居住。用户住在上海（旧）。」。
- 机械校验判不了语义：换成任何字面规则（词集、正则硬事实）都只会**误杀正常改写**——已核实的误杀有日期与数字提取重叠、中文数字与阿拉伯数字互转、换说法等。

**决定**：一致性判断与合成全部交回 LLM；合成走「先逐点列出、再合成一句」；幻觉与加料用提示词控制；**程序不再做任何词面校验**。

## 2 范围

做：

1. 裁决阶段提示词改成「先分点、再合成」（§3.1）。
2. 删掉词面校验与它连带的死代码、注释（§3.2）。
3. 测试调整——反转**两条**用例、删**一个**子用例（§5）。
4. 活体四场 ＋ 一条防过度合并的判据（§6）。

不做（越界即返工）：

- **不加任何正则／硬事实校验**；**不加第二次 LLM 复核**。
- 不动 `liveChanged()`、块内预筛、`already_current` / `covered_by_resident` 可指向已变更行、丢条日志（其余丢条原因照旧）、写库事务与 `checkEvidenceNotOlder` / `rejectProgramMutateUserSource`。
- 不动三条产品级缺口；不改文档（doc/65 §4.7 / §4.8 由主 Agent 同批改，见 §9）；不改 `run_eval.py`；不动 doc/72 / 74 / 75 / 76。
- 不 commit、不 push。

## 3 已拍定的设计

### 3.1 提示词（裁决阶段那一行 `memoryDealPhaseLine`）

把上一轮加的第二句（「merge 的 content 必须逐字带上被合并各条里的每一个词…」）**整句替换**成：

```
merge：先分别把被合并的各条**逐点列出**它们各自说的事实（一条一行，写进 `points` 字段），再把这些点合成**一句**话作为 content。content 里**只有那一句合成结果**：不要把分点清单写进 content。合成只能重排与压缩这些点：**不许增加原文没有的事实**，**不许丢掉任何一点**（金额、日期、数量、否定、限定词、专有名词都算）。如果两条其实是同一件事的两种说法（意思一致），content 就**原样照抄**其中一条（挑信息更全的那条），一个字都不改：不要硬拼成两句，也不要改写。
```

- **分点清单只能进 `points`，不许进 `content`**：`content` 是要落库的那一行正文。写「分点写在 content 之前」会让模型把清单塞进 content、整段多行落库——库里就会冒出带换行符的记忆行。活体要查：`select count(*) from memory_items where content like E'%\n%'` 必须为 0。
- **「一致就留下其中一个」是照抄，不是改写**：用户口径原文是「一致就留下其中一个」。所以上面那句必须写「原样照抄」「一个字都不改」——只写「用更完整的那一条做 content」会放模型改写，等于没照口径做。
- **输出形状不变**：`{"resolved":[{"entry":…,"op":"merge","targets":[…],"content":"…"}]}`。允许模型额外输出 `"points":[…]`（顶层或每条动作里都行）。**已核实**：`parseDealResolved`（`memory_deal.go`）用 `json.Unmarshal` 解进只含 `Resolved` 的匿名结构，逐条校验 `validateDealResolved` 也不查未知字段，所以多出来的字段会被忽略、不会判非法——不需要改解析器。
- 其余三句（同一件事的旧说法要 `merge` 而不是只答 `already_current`／`merge` 只在同一件事时用／允许动作与不许 `insert`）一个字不动；共享提示词 `memoryDealPrompt` 与去重阶段那一段不动。

### 3.2 删掉词面校验

- **裁决阶段**：删 `dropMergeWordSetOverflow` 与 `mergeWordSetOK`（`memory_deal.go`），`judgeStage` 里的调用点（`memory_pipeline.go`）一并删。
- **写库侧**：`mergeAction`（`memory_write.go`）里那段词集校验整段删。**保留**：`merge 至少要两条目标`、`content 非空`、`checkEvidenceNotOlder`、`rejectProgramMutateUserSource`。
- **连带死代码（已核实，别漏）**：
  - `memoryWordSetTx` 的调用者只有 `mergeWordSetOK`（两处）与 `mergeAction`（两处）——两处都删了它就是**零调用者**，删掉。
  - `memoryDealScope.rowContent`（`memory_deal.go` 字段 ＋ `memory_pipeline.go` 里三处赋值）**只被 `mergeWordSetOK` 读**——删了校验它就只写不读，一并删掉，别留死状态。
  - `memoryTokenizerJSON`（`memory_store.go`）**保留**：BM25 查询（`memory_search.go`）还在用；只把它注释里「词集校验」那半句去掉。
- **注释必须同批改掉**（这条是硬要求）：凡是描述「程序会逐词校验 merge」的注释，删了校验还留着就是骗下一个读者——这次的问题本身就是「注释说防加料、代码做的是防漏词」查出来的。要改的位置：`memory_write.go` 头注（写前校验那几行）与 `mergeAction` 头注、`memoryWordSetTx` 头注；`memory_deal.go` 的 `rowContent` 注释、`dropMergeWordSetOverflow` / `mergeWordSetOK` 头注（随函数删）、`memoryDealPhaseLine` 里解释「为什么必须逐字带上」的那段注释；`memory_pipeline.go` 里「merge 词集越界 → 丢该条动作」那段；测试文件头注（`memory_deal_merge_test.go`、`memory_write_test.go`、`memory_pipeline_test.go` 各有一处）。
- 删掉之后：merge 不再有任何「校验不过就丢单条／整批回滚」的路径。**注意口径**：这条失败路径在**活体里从没出现过**——上一轮唯一的 `remember` 500 是场景 C 的「超预算明确失败」（日志原文：「裁决：抽取结果 item 1 条（44 token）＋已变更行 0 条（0 token）超预算 1000 token」），与词集校验无关。写库侧词集校验不过会整批回滚是**机制上存在**的风险，删掉它就少一条 500 的来路，但不要在报告里写成「修掉了上轮的 500」。

### 3.3 必须保持的既有行为

契约字节零变化；七步流程、预算算式（`limit = 窗 × 占用率`）、块内预筛、`liveChanged()`、`already_current` 放宽、其余丢条原因与日志、写库事务，一个字不动。裁决阶段仍然不许 `insert`。

## 4 接缝（按函数名找，别信行号）

| 文件 | 函数 |
|---|---|
| `memory/memory_deal.go` | `memoryDealPhaseLine`（提示词那句＋解释注释）、`dropMergeWordSetOverflow`、`mergeWordSetOK`、`memoryDealScope.rowContent`（字段，连同 `memory_pipeline.go` 三处赋值一起删）、`parseDealResolved`（已核实容忍未知字段，不用改） |
| `memory/memory_pipeline.go` | `judgeStage`（删 `dropMergeWordSetOverflow` 调用点与它上面那段注释）、`rowContent` 三处赋值 |
| `memory/memory_write.go` | `mergeAction`（删校验段＋头注）、`memoryWordSetTx`（零调用者 → 删）、文件头注里「merge 词集」那两条 |
| `memory/memory_store.go` | `memoryTokenizerJSON` 注释去掉「词集校验」半句（**常量保留**） |
| 测试 | `memory/memory_deal_merge_test.go`（头注＋两条用例）、`memory/memory_pipeline_test.go`（`TestMemoryJudgeDropsWordSetOverflowMerge`＋头注）、`memory/memory_write_test.go`（`TestMemoryWriteMergeWordSet` 三个子用例＋头注） |

## 5 测试（每处改动都要变异验证：临时还原 → 对应用例红 → **逐字**还原 → 绿）

受影响面**已逐个查实**（不是「可能有」，下面每条都在当前代码里存在）：

1. **提示词用例** `TestMemoryDealJudgePhaseLineCarriesMergeRules`（`memory_deal_merge_test.go`）：现在断言裁决那一行含「同一件事的旧说法」**和**「逐字带上」，还有一段「污染对照」断言不含这两句。改成断言含「逐点列出」「不许增加原文没有的事实」「原样照抄」，且**不含**「逐字带上」；对照那段同步。
2. **端到端跨块 merge** `TestMemoryCrossBlockMergeIntoOneRow`：不动（本来就走一条 active）。
3. **反转** `TestMemoryCrossBlockMergeMissingWordsDropsOneAction`：合成句漏词现在**照样写进去**。改成断言「merge 被应用、库里 `state='active'` 恰好一条（旧上海行与 replace 产出行都被取代）」；删掉对「裁决丢动作 / 词集越界」日志的断言；`JudgeRounds` 断言照旧。注释写明「词面校验已取消：漏词由提示词约束，程序不再拦」。
4. **反转** `TestMemoryJudgeDropsWordSetOverflowMerge`（`memory_pipeline_test.go`）：这条**上一版包漏了**。模型提的 merge 把「北京 / 工作」丢了 → 现在**应用**。
   - **旧期望**（现在的代码）：merge 在裁决阶段被丢 → 收尾按新事实 insert → 库里 **3 条 active**（两条旧行原样 + 新行「用户喜欢咖啡，也在北京工作」），`res.Actions=1 res.Items=1`，模型调用 3 次。
   - **新期望**：merge 被应用 → 库里 **恰好 1 条 active**（合成行「用户喜欢咖啡」），两条旧行 `superseded` 且都指向合成行，**不再有**「用户喜欢咖啡，也在北京工作」这条新事实行；`res.Actions` / `res.Items` / 模型调用次数改成新行为下的实际值（先跑一遍看真实数字，再把断言写死，**不许照抄旧数字**）。
   - 报告里要写清「旧期望 → 新期望」各是什么，并贴 `go test -count=1 -run TestMemoryJudgeDropsWordSetOverflowMerge ./memory` 的输出。
5. **写库侧** `TestMemoryWriteMergeWordSet`（`memory_write_test.go`）三个子用例：
   - 「新词被拒」→ **反转成接受**：合成正文只留「用户喜欢咖啡」也照样写进去，旧行挂指针。
   - 「并集合成通过且旧行挂指针」→ 保留。
   - 「分词不可用拒绝」→ **删掉**：不再有「分词不可用就拒绝 merge」这条规则，留着就是假绿。
6. **解析容忍**：模型输出里带未知字段 `points` 时仍解析成功、动作照常应用。
7. **收尾自检**：`grep -rn "词集\|逐字带上\|新事实" memory/` 的结果里，不许再有描述「程序会逐词校验 merge」的**活注释**（只剩与 BM25 分词器相关的说明）；报告里贴最终 grep 结果。
8. **变异验证**：把提示词那句临时还原成旧版 → 用例 1 红；把删掉的写库侧校验临时加回 → 用例 5 的第一个子用例红。**逐字**还原（备份 + sha256 比对）。

## 6 活体完成线

环境照上一轮：新起干净隔离库 ＋ 隔离 Redis ＋ 引擎（端口用 8957–8999 里空闲的，起前 `lsof` 确认；**不许动 8901 / 8943 / 6390**）；模型槽照旧（`agent` / `memory.extract` 走租户 runtime-config 的 `deepseek/deepseek-flash`，`embedding` = `aliyun-tokenplan/qwen3.7-text-embedding`）。上一轮的搭建脚本在 `tmp/live-109-pack5/`（`setup_a.py` / `seed_a.py` / `remember_a.py`），照做法重搭一套新的，别复用旧库。

- **场景 A · 跨块 merge 现场**：候选 ＝「用户住在北京。」＋填充行（把窗压到让「用户住在上海（旧）。」落在后面的块）＋「用户住在上海（旧）。」；`POST /api/memory/remember` 传「我搬到上海了」。
  - **判据**：库里 `state='active'` 且含「上海」的行**恰好一条**；日志里有一条 merge 动作；**合成正文是自然改写、不是两句话硬拼**（把合成句原文抄进报告，由主 Agent 判读）；**库里没有多行正文**——`select count(*) from memory_items where content like E'%\n%'` 为 0（证明分点清单没漏进 `content`）。
- **场景 B · 题库 ＋ 防过度合并**：`129d1232` 仍答 **$5,850**（日志出现 `ingest=remember`）。跑完查库，判据**按行点名**（现在没有机械闸，过度合并只能靠这条看出来）：
  - 三条**带金额**的行必须各是**一条独立 active 行**，金额都还在库里：慈善瑜伽 600（动物收容所）／慈善步行 250（赞助）／Bike-a-Thon 5,000（团队，癌症研究）。这三条任一被并掉或金额被丢掉，答案就不再是 5,850。
  - 两条「筹办」行（「计划筹办慈善活动，关注教育和儿童福利」与「正在考虑自己筹办慈善活动，形式可能是慈善跑或筹款晚宴」）**允许**被合成一条——那是同一件事的两种说法，新提示词下合并它们是**正确行为**，不算过度合并；判据只要求它们别把金额行吞进去。
  - **别用 `content like '%慈善%'` 数行**：Bike-a-Thon 那条正文里没有「慈善」二字（它写的是「为癌症研究筹款的 Bike-a-Thon 骑行募捐」），按这个词数会少数一条、判据失真。按金额或按正文原句查。
- **场景 C · 超预算**：小窗引擎复现「超预算明确失败」，文案与上一轮逐字相同。
- **场景 D · 契约**：`assert_contract.py`（带 `-task-interval=-1s` 与 `TAKO_PG_DSN`/`TAKO_PSQL`/`TAKO_WS_ROOT`/`TAKO_DIALOGUE_RETRIEVAL=pg_search`）结果与上一轮一致（PASS 754 / FAIL 0 / SKIP 5）。
- 达不到就如实写「未达成」＋模型原文与日志，**不许伪造通过**。

## 7 交付证据（缺一项不算完成）

- 两个仓库 `git status --short` 与 `git diff --stat` 的**开工**与**交付**各一次，逐项对比。
- 子仓 `go vet ./...` ＋ `go test -count=1 ./...`；宿主 `go vet ./internal/runengine` ＋ `go test -count=1 ./internal/runengine`（**宿主套件同一时刻只能跑一个**，子仓可与宿主并发）。
- `scripts/check-master-plan.sh`、`scripts/acceptance/check-expected.sh`、`scripts/check-package-boundaries.sh` 输出；`check-doc-layout.sh` 在 109 是既有红（doc/72/74/75/76），别去改那四篇。
- 活体四场的真实结论与证据（库终态 SQL＋输出、引擎日志关键行、题库结果与三条金额行状态、契约断言结果）。
- 与本包不一致之处逐条列出。
- **删除清单逐项交代**：`memoryWordSetTx` 删了没有、`rowContent` 删了没有、`TestMemoryWriteMergeWordSet` 的「分词不可用拒绝」子用例删了没有。
- **改过的用例逐个点名**（函数名 + 改成断言什么），并贴 `grep -rn "词集\|逐字带上" memory/` 的最终结果，证明没有描述「程序逐词校验」的活注释留下来。
- 活体四场里，**场景 A 的合成正文原文**要抄进报告（由主 Agent 判读是不是自然改写），**场景 B 三条金额行的查库输出**要贴。

## 8 禁止事项

- 不许 `git checkout` / `restore` / `stash` / `revert` / `reset`；109 worktree 里叠着多轮未提交改动，不许覆盖别人在途的改动。
- 不 commit、不 push；绝不调 `DELETE /api/dev/reset`；不碰 `tako` / `tako_cookie` / `tako_mem109` 三个库。
- 不许悄悄截断、不许降级成「挑一批」；不许伪造通过。
- 文档改动不由你做（见 §9）。

## 9 文档同步（主 Agent 同批做，不在施工范围）

- doc/65 §4.7 写库准入那句「使用 pg_search tokenizer 做词集校验，校验能力不可用时拒绝 merge，不悄悄放行」要改成「合成正文由模型按『先逐点列出、再合成一句』产出，程序不做词面校验」；§4.8 删掉「merge 引入新词 → 拒绝」；§4.7 里描述裁决提示词的那句同步。
- doc/110 登记本包与结论（含「上一版硬事实方案作废」）。
