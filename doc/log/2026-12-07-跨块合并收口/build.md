> **性质**：施工记录——只回答「当时怎么施工的」，不回答「现在该怎么做」。与 `doc/NN` 冲突时以 `doc/NN` 为准；不进任何机器检查。
> **状态**：以同目录 `README.md` 与代码为准。
> **结果**：两处修法（裁决阶段提示词三句 ＋ `liveChanged()`）已施工完成，落在 `feat/109-tako-mem-pack1`（**未 commit、未 push**）；机器验收全绿；活体四场（跨块 merge 现场两遍、题库回归、超预算、契约断言）达成。
> **未做项**：见同目录 `README.md` 的「没做 / 未验证」。
> **归档**：2026-12-07 原样搬入，此后冻结不再更新；`tmp/` 下的原目录按用户决定保留不删。

---

# 施工包 · 跨块合并收口（提示词规则 + 已合并行不再进下一轮）

性质：施工材料（不入库，验收后按 AGENTS.md 搬 `doc/log/<日期>-<方案名>/build.md`）。
状态：2026-12-07 用户在四个选项里选了「补提示词规则 + 修已合并行，重跑活体」。
施工面：109 worktree `/Users/yuweikang/dev/ykcode/learn/yk-tako-109`（分支 `feat/109-tako-mem-pack1`），内核在子仓 `yk-tako-eino/third_party/yk-tako-mem/memory/`。

## 1 背景：这场戏怎么走的、卡在哪

doc/65 §4.7 原文要的行为（真源）：

> 库里有 #7「住北京」在块 1、#15「住上海（旧）」在块 2，用户说「我搬到上海了」→ 块 1 里把 #7 改掉，块 2 的输入里同时有 #7'（已改成上海）与 #15 → `merge(#7', #15)` → 一条。

活体实测（2026-12-07，隔离库 `tako_live109x_2005`）跨块成立，但模型从不提 merge：

```
用户说「我搬到上海了」
 └→ 抽取：item「用户已经搬到上海居住。」
     ├→ 块 1（候选含「住北京」）      预筛留 1 → replace → 产出已变更行 #8
     ├→ 块 2/4/5（候选与 item 无关）  预筛 0 → 仍打 deal（只送 #8）→ already_current → 0 动作
     ├→ 块 3（候选含「住上海（旧）」）预筛留 1 → 模型答 already_current 指向 #8 → 0 动作
     └→ 收尾：item 在块 1 已有归宿 → 不 insert
库终态：住北京 superseded ／ #8 active ／「住在上海（旧）」active  ← 两条上海
```

两个原因叠加：

1. **提示词没有「同一件事的旧说法要并进来」这条规则**。`already_current` 的定义是「跟某条已有记忆是同一件事、而且那条记忆仍然正确 → 不写库」，模型答 already_current 指向刚改出来的行完全合规；提示词又写「每条 item 至多给一条结果」，它没法同时表达「把旧说法并进来」。
2. **merge 的词集校验要求旧行每个词都出现在合成正文里**（pack1 的债，本包**不动**）：旧行「用户住在上海（旧）。」的词集是 `{上海,住,在,旧,用户}`，合成正文不逐字带上「住 / 在 / 旧」这条 merge 就在裁决阶段被丢单条。所以提示词必须同时告诉模型这条硬约束，否则它提了也白提。

另有一处本轮核出的缺陷（顺手一起修，见 §3.2）：**已被本 job 前一轮 merge 掉的产出行，仍以「本次已改」的样子进下一轮 deal 的输入**（渲染不带状态、`changed()` 只看标记），模型可能再拿它当 merge 目标 → 多出一条内容相近的 active 行。上一轮新增的「筛出 0 也打 deal」让这种轮次变多了。

## 2 范围

做：

1. 裁决阶段提示词补两条规则（§3.1）。
2. 已合并／已删的本 job 产出行不再进下一轮 deal 的输入（§3.2）。
3. 单测，含变异验证（§5）。
4. 活体重跑：跨块 merge 现场（证据 5）＋ 题库回归（证据 1/3）＋ 契约断言（§6）。

不做（越界即返工）：

- **不动** merge 词集校验的方向与分词（`memoryWordSetTx` / `mergeWordSetOK` / 写库那道，一个字不改）。
- 不动三条产品级缺口（向量任务永不收口、前 50 只回 40、10% 可见档中位 0 条）。
- 不动 doc/72 / 74 / 75 / 76；不改活体引擎模型槽；不改 `scripts/eval/promptfoo/longmemeval/run_eval.py`。
- 不 commit、不 push。

## 3 已拍定的设计

### 3.1 提示词：只加在裁决阶段那一行

改 `memoryDealPhaseLine`（`memory/memory_deal.go`）里 `case memoryDealPhaseJudge` 那一段。**共享的 `memoryDealPrompt` 一个字不动**（去重阶段也用它，不能被这条规则污染）；`memoryDealPhaseDedupe` 那一段不动。

现有那一段原文保留：

```
本次只允许 replace、merge、conflict、remove、covered_by_resident、supersede_by_resident、already_current；**不要输出 insert**（新事实由程序统一生成）。
```

在它后面追加下面这几句（措辞照抄，不要自行改写）：

```
【本次已改的行】是这一场里前面的轮次刚写出来的行，它的编号可以当 merge 的 targets。两条规矩：
- 这批候选里若有已有记忆与【本次已改的行】说的是**同一件事的旧说法**，不要只答 already_current——只答 already_current 那条旧说法会原样留着，库里就有两条说同一件事的行。改成 op=merge，targets **同时**指向那条已改的行与这条旧记忆，content 是合成后的说法。
- merge 的 content 必须**逐字带上**被合并各条里的每一个词：程序会逐词校验，旧条目里任何一个词没出现在 content 里，这条 merge 整条作废、这条 item 会被当作「没找到归宿」。宁可写长一点，也不要漏词。
merge 只在两条说的是**同一件事**时用（同一对象、同一属性）；不同活动／不同金额／不同时间／不同对象是两件事，不能 merge。
```

### 3.2 已合并行不再进下一轮

- `memoryCandidateView`（`memory/memory_deal.go`）加一个方法 `liveChanged() []memoryViewRow`：返回 `Changed && State == MemoryStateActive` 的行。**`changed()` 保持原样**（它的计数进 `batch_payload` 的 `changedRows`，语义不变）。
- `judgeStage`（`memory/memory_pipeline.go`）里凡是**进 deal 输入**的已变更行一律改用 `liveChanged()`：预算扣减（`changedTok`）、`scope.changedIdx` / `rowLayer` / `rowContent`、渲染进 `opponents`、以及「筛出 0 且无已变更行 → 跳过 deal」那个判断。
- **只有观测计数保持 `changed()`**：`changed = len(view.changed())` 与日志里的「已变更行=%d」不动。
- `renderChangedRows` 的格式不动（它现在只会拿到 active 的行）。

### 3.3 必须保持的既有行为

- 契约字节零变化；七步流程、预算算式（`limit = 窗 × 占用率`）、块内预筛（`{"relevant":[序号]}`）、裁决丢单条、写库那道词集兜底，一个字不动。
- 上一轮修的两处保持：`already_current` / `covered_by_resident` 指向已变更行仍然放行；降档重试仍然 `view.reset(candidates)`。
- 裁决阶段仍然不许出 `insert`；丢条仍然只丢那一条、继续看后面的块。

## 4 接缝（按函数名找，别信行号）

| 位置 | 函数 |
|---|---|
| `memory/memory_deal.go` | `memoryDealPhaseLine`、`memoryCandidateView`（`changed` / `apply` / `reset` / `renderChangedRows`） |
| `memory/memory_pipeline.go` | `judgeStage`（已变更行的取用与渲染）、`applyJudgeResolved` |
| `memory/memory_write.go` | `mergeAction`（写库侧，**不动**）、`memoryWordSetTx`（**不动**） |

## 5 测试

1. **端到端跨块 merge**（脚本模型 + 真分词库 `newMemoryStoreWithSearch`）：块 1 对「住北京」出 `replace` → 产出行 #3；块 2 预筛留下旧上海行 #2，deal 答 `merge([#3,#2], content="用户住在上海（旧），现在已经搬到上海居住。")` → 库终态：#1 superseded、#2 superseded、**恰好一条** active 合成行。
2. **同一场景但 content 漏词**（`content="用户已经搬到上海居住。"`）→ 裁决阶段丢单条 + 有一行丢条日志，**不整批回滚**（写库那道兜底仍会拒，但这一条已经在 deal 阶段丢掉了）。
3. **`liveChanged()`**：merge 之后被取代的产出行不再出现在下一轮 deal 的输入里（断言第 3 次 deal 的输入不含它），且 `changed()` 计数不变。
4. **提示词防误删**：断言裁决阶段那一行含「同一件事的旧说法」与「逐字带上」两句。
5. **变异验证**：每处修复都临时还原 → 对应用例必须红 → 还原 → 绿。还原必须逐字恢复，不许留残。

## 6 活体（完成线）

环境：新起一个干净隔离库 + 隔离 Redis + 引擎（端口用 8957–8999 里空闲的，起前 `lsof` 确认；**不许动 8901 / 8943 / 6390**）。模型槽照旧：`agent` / `memory.extract` 走租户 runtime-config 的 `deepseek/deepseek-flash`；`embedding` = `aliyun-tokenplan/qwen3.7-text-embedding`（语义召回臂必须开）。上一轮的搭建脚本可参考 `tmp/live-109-pack4/{setup.py,setmodel.py,remember.py}`（**那套脚本要按本轮新库改库名/端口**，别直接复用旧库）。

- **场景 A · 证据 5（跨块 merge 现场）**：候选 = 「用户住在北京。」＋若干填充行（把窗压到让「用户住在上海（旧）。」落在**后面的块**）＋「用户住在上海（旧）。」；`POST /api/memory/remember` 传「我搬到上海了」。
  - **判据**：库里 `state='active'` 且正文含「上海」的行**恰好一条**；引擎日志里出现一条 merge 动作，且没有「校验丢条 / 裁决丢动作」把它丢掉。
  - 达不到就如实报「未达成」＋模型原文与日志，**不许伪造**。
- **场景 B · 回归**：题库带 `--refresh-fixture` 跑一遍，日志须出现 `ingest=remember`；证据 1（假设题答「累计 $5,850」）与证据 3（超预算明确失败的那句文案）必须仍然成立。`run_eval.py` 的 `login()` 是既有坏（发 `email`，109 要 `identifier`），用带 token 的 settings 绕开，不改脚本。
- **场景 C · 契约**：`assert_contract.py` 对隔离引擎跑一遍（必须带 `-task-interval=-1s` 与 `TAKO_PG_DSN`/`TAKO_PSQL`/`TAKO_WS_ROOT`/`TAKO_DIALOGUE_RETRIEVAL=pg_search`，只给 `TAKO_BASE`+`TAKO_ENV` 会假红）。用例 84 `dialogue-status` 需要 ES+Milvus 的 hybrid 形态，隔离引擎跑 pg_search 档时它红属环境错配，记一笔即可。

## 7 交付证据（缺一项不算完成）

- 两个仓库 `git status --short` 与 `git diff --stat` 的**开工**与**交付**各一次，逐项对比。
- 子仓 `go vet ./...` + `go test -count=1 ./...`；宿主 `go vet ./internal/runengine` + `go test -count=1 ./internal/runengine`（**宿主套件同一时刻只能跑一个**，子仓可与宿主并发）。
- `scripts/check-master-plan.sh`、`scripts/acceptance/check-expected.sh`、`scripts/check-package-boundaries.sh` 的输出。`check-doc-layout.sh` 在 109 是既有红（doc/72/74/75/76），别去改那四篇。
- 活体：库终态查询 SQL 与输出、引擎日志里 deal 相关的关键行、题库结果、`assert_contract.py` 结果。
- 与本包不一致的地方逐条列出（自己做的判断也要写出来）。

## 8 禁止事项

- 不许 `git checkout` / `restore` / `stash` / `revert` / `reset`；109 worktree 里叠着多轮未提交改动，不许覆盖别人在途的改动。
- 绝不调 `DELETE /api/dev/reset`；不碰 `tako` / `tako_cookie` / `tako_mem109` 三个库。
- 不许悄悄截断、不许降级成「挑一批」；不许伪造通过。
- 文档同步由主 Agent 做，本包**不含**文档改动（doc/65 / doc/16 / doc/110 的口径主 Agent 已同批改过）。
