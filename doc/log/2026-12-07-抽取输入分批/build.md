> **性质**：施工记录——只回答「当时怎么施工的」，不回答「现在该怎么做」。与 `doc/NN` 冲突时以 `doc/NN` 为准；不进任何机器检查。
> **状态**：以同目录 `README.md` 与代码为准。
> **结果**：代码已施工完成，落在 `feat/109-tako-mem-pack1`（**未 commit、未 push**）；机器验收全绿；活体六项证据全部达成——其中证据 5「跨块 merge 现场」本包内未达成，由同日的「跨块合并收口」包补齐。
> **未做项**：见同目录 `README.md` 的「没做 / 未验证」。
> **归档**：2026-12-07 原样搬入，此后冻结不再更新；`tmp/` 下的原目录按用户决定保留不删。

---

# 施工包 · 抽取改成一段一段看（动态 limit + 逐块裁决）

> 性质：施工包（不入库）。状态：**待施工**——骨架已按 fold 定死，§12 原 4 项待拍已于 2026-12-07 全部收口（每项写清是谁定的、依据是什么）。
> **2026-12-07：本包改为在 109 worktree 施工，落地差异见 §15**（内核已搬进子仓、行号全失效、快闸要加子仓的 `go test`）。顺序与合并路径见 109 worktree 的 `doc/110-记忆线施工路线图.md`。
> 配套：第一批「证据时间（evidence_at）」已施工并验收（未 commit）；本包是第二批，一行都不动第一批。
> 上一版：`施工包-v1-分组独立.md`（把抽取结果 item 分组、每组各自跑一遍 ②③）——已被本版取代，只在 §12 讨论「② 留不留」时当对照。

---

## 0. 一句话

现在：整场对话 + 库里所有记忆，一起塞给模型，让它一口气决定写什么。

改完：像流水线一样一段一段看——对话太长就切几段抽，库太大就切几块比。每一段都**完整**进模型；不够就拆，拆不动就明说。

贯穿全包的一条规矩：**不许有「超了就悄悄切掉」的线**。太大只有两种处理——**拆**（多调几次，一条不丢）或**明确失败**（说清超了什么）。截断一律禁止。

---

## 1. 为什么要改：一场丢钱的对话

题 `129d1232`：终问「我参加的所有慈善活动一共筹了多少钱」，金标 **$5,850** = 250 + 5,000 + 600。今天库里只有 5,000 和 600，模型每次答 **$5,600**。

用户那句「我最近参加了个慈善步行，筹到 $250」在第 3 轮，整句 396 个字符，**从第 207 个字符才开始**。而抽取器把**每条消息**砍到前 200 个字符——这个 200 本来是「一行记忆正文能存多长」（写库时的校验线），被顺手拿来当「一条消息能有多长」。于是那个 250 落在刀口后面，模型压根没看见用户说过。

链路断在哪：

```
用户说了 250（第 207 字符才开始）
  → 抽取输入渲染：每条消息砍到 200 字符      ← 断点
  → 抽取模型：看不见用户说过 250
  → 写库：只抽到别的（无报错、无失败——它本来就没收到这条）
  → 召回：库里没有 250
  → 答句：5,000 + 600 = 5,600
```

A/B 对照（同一份输入，两个引擎，唯一差别是每条消息截不截 200）：现役 **3/8** 抽到 250，不截 **8/8**。

同一个根因还咬掉另外两处：整场输入有个 8000 字符的总闸（实测整场对话中位数 3122 token，8000 字符在英文里只值约 2000 token → **91% 的场次被从尾部砍掉**）；inrun 的「用户刚说的话」也按 200 砍。

---

## 2. 新流程（七步，每步一句话）

括号里是你原来给的编号，方便对照。

```
1 抽取（①）  把对话按预算切成段，每段一次模型调用，抽出「抽取结果 item」——拼起来叫 zy1
2 去重（⑥）  zy1 里同一件事只留最新的一条——处理完叫 zy2（**zy1 只有 1 条、或 zy1 只来自一次抽取调用时跳过这步**）
3 读候选（⑧）把这个用户/项目**看得见的全部**没过期的记忆行一次读出来（不做检索、不设行数上限）
4 切块（⑨）  候选按预算切块，块与块不重叠
5 裁决（⑩）  zy2 **整份**顺序扫候选块，每块额外带上**本 job 前面轮次已变更的行**；deal 为「在这一块里找到归宿」的 item 出动作，**item 不移出 zy2**——它还要看后面的块（这一步的 deal **不许出 insert**，见 §4.3）
6 收尾        全部块扫完，**一条归宿都没出过**的 item → 每条生成一个 insert（程序生成，字段照抄）
7 写库        所有动作按轮次顺序合并，**一个事务**提交
```

**zy2 是什么**：这一场要处理的 item 清单。三个阶段对它的处理不一样：

- **第 2 步（去重）**：出了归宿的移出 zy2（`already_current` 丢弃、`merge` 产物追加）。这一段 zy2 **只增不减**——后面一块看得见前面一块留下的条目，zy1 内部跨块的重复也能合并掉。
- **第 5 步（裁决）**：zy2 **固定不变**，每一轮都送全量。出了动作的 item **不移出**，程序只记一笔「这条已经出过归宿」。
- **第 6 步（收尾）**：一条归宿都没出过的 item = 跟库里任何记忆都不相关 → 新事实，insert。

**zy2 有多大**：很小。inrun 与 postrun 的抽取输入都只是**本场 run 的一轮**（见 §7.7），一次 job 抽出的 item 只有几条、几十到几百 token——跟「库里全部记忆行」不是一个量级。

**为什么第 5 步不消费**：消费（出了动作就移走）会让 item 只看到「找到归宿的那一块」。库里有 #7「住北京」在块 1、#15「住上海（旧）」在块 2，用户说「我搬到上海了」→ 块 1 里把 #7 改掉就收工，#15 没人理 → 库里两条上海。不消费 + 把已变更的行带进后续轮次，item 3 在块 2 里能同时看到 #7'（已改成上海）和 #15 → `merge(#7', #15)`。

**中途不写库**：所有动作合并后一次事务提交（§6 不变量 3）。所以第 5 步跑完之前库里什么都不变；「已变更的行」是**内存里的最新视图**（把前面轮次的动作应用到内存副本上），不是库里已经改了。

---

## 3. limit：这一包最关键的一个数

一次模型调用能吃多少，现在写死三个数（3000 token / 12000 token / 8000 字符），单位还不统一。本包改成**一个数**：

```
limit = 窗 × 占用率        窗 = 抽取模型的 context size
```

- **窗从哪来**：新增引擎旗标 `-memory-window`（默认 0 = 没声明）。模型目录里今天没有 context size 字段，所以只能声明——不猜、不联网查。
- **没声明时**按参考窗 **65536（64k）** 算（依据：现在模型普遍 64k 起步；这个数是本包定的，不是文档里的）。
- **占用率默认 0.5**（本包定的，不是文档里的）。依据：占到 80% 上下文判断力会下滑，取一半留余量。

**为什么不照抄 compact 的算式**（`窗 − min(窗/5, 16384)`）：那条是给**压缩摘要**用的，它的输出不随窗口缩放，留 20% 或 16k 就够。记忆 deal 是**判断题**（要分清同一件事 / 改口 / 冲突 / 该删），而那条算式在 64k 窗下正好把占用推到 80%、128k 下推到 87.5%——正好踩在「判断力下滑」的线上。

所以：**未声明时默认预算 32768 token**；声明了就按 `声明窗 × 0.5`。

**撞了怎么办：降档重试，不是整 job 失败。**

部署的模型可能比 64k 小（老模型、本地小模型）。调用撞到厂商的 `context window exceeded`（仓库 `overflow.go` 已经能识别这个错误）时，**把预算减半重试**；减到「可用输入装不下本次最长的一条消息」时停止，转明确失败，`last_error` 建议声明 `-memory-window`。这样「窗没声明」不会让整场白跑。

**一次调用里怎么扣**（别把提示词和输出算漏了）：

```
可用输入 = limit − count(提示词) − count(输出预估)
```

- 第 1 步（抽取）：输出预估 = 0。抽取会吐出几条 item 事先不知道，所以不预留；万一输出被模型侧截断 → JSON 解析失败 → 整 job 重试（既有行为）。登记为缺口（§12）。
- 第 2 / 5 步：输出预估 = count(zy2 渲染)。动作基本是照抄 item 的字段，拿 zy2 自己当输出预估有据可依，不是拍数。

于是每一步能装多少「对手方」：

```
第 2 步：装得下 = 可用输入 − count(zy2)      对手方 = 下一块 zy1
第 5 步：装得下 = 可用输入 − count(zy2)      对手方 = 下一块候选（+ 已变更的行）
```

**zy2 的硬上限**约等于 `(limit − 提示词) / 2`：默认 32768 时约 16000 token ≈ 130 条 item。但这是理论上限——**实际一次 job 只抽几条 item**（inrun / postrun 的输入都只是本场 run 的一轮，见 §7.7），差两三个数量级。所以「zy2 撞预算」在真实流量里不会发生。

**真正会长大的是候选，而且它跟 zy2 无关。** deal 的输入压力全在「库里全部 active 的 resident + recall 行」上：

- 按实测单行约 60 token 估，32768 预算能装约 **500 行**；库超过 500 行才会切块，§12 里 Y 的内存视图机制才用得上。
- **花费的轴是「轮数 × 库规模」**：一段对话 5 轮 = 5 个 inrun job + 1 个 postrun job = 6 次 deal，每次都看全量候选。库 500 行时一场约 6 × 30000 ≈ 18 万 token 输入。这是本包真正要盯的账。

**预算变大后的连锁影响**（写代码和验收时都要知道）：

- 抽取：本场 run 的轨迹实测最大 6060 token（含工具行，工具行不进后更小）→ **一段装完**，几乎不再分段。
- 裁决：候选总量小于约 30000 token 时**一块装完** → 只有一轮 deal → **跨块缺口不存在**。
- 动作数上限「item 数 × 块数」在块数为 1 时退化成「item 数」。
- 代价：deal 一轮要看**全部候选**（没有块内预筛），输入里无关行变多——判断质量与费用都要实测（见 §10 的占用率对照）。

---

## 4. deal：一个函数，两处用

deal 是本包唯一的新模型调用形态。给它两样东西——「还没定归宿的 item」和「一批可以比对的东西」——它回答：**每条 item 在这批东西里有没有归宿**。

去重和比对用**同一个 deal**：同一个提示词、同一种输出形状，只是两处传进去的「可比对的东西」不同。

### 4.1 输出形状

```json
{"resolved":[
  {"entry":3,"op":"replace","targets":[7],"scope":"user","content":"我搬到上海了","quote":"我搬到上海了","valid_from":"2026-12-01T00:00:00Z","expires_at":null},
  {"entry":2,"op":"already_current","targets":[12]},
  {"entry":5,"op":"remove","targets":[9]},
  {"entry":6,"op":"merge","targets":[14,18],"scope":"user","content":"慈善活动一共筹了 5,850 美元","quote":"…","valid_from":null,"expires_at":null}
]}
```

字段规则：

- **`entry`**：必填，指向本轮 zy2 里的序号（1 起）。程序靠它记账：第 2 步移出 zy2，第 5 步只记「这条已出过归宿」。
- **`op`**：必填，必须在白名单里。
- **`targets`**：指向**这一块**里的序号（两个例外见 §4.4）。旧 item 就是靠它被保留不变 / 改写 / 删除。
- **带正文的 op**（`replace`、`merge`）：必须有 `scope` + `content`；`quote` / `valid_from` / `expires_at` 照抄或收敛。
- **不带正文的 op**（`remove`、`conflict`、`covered_by_resident`、`supersede_by_resident`、`already_current`）：不需要 `content`——它们只动旧 item，或者干脆什么都不写。
- 「旧 item 保留不变」= `already_current`（这条 item 跟 #12 是同一件事、#12 仍然正确 → 不写库）。

### 4.2 zy2 由程序算，不让模型给清单

第 2 步（去重）——出了归宿的移出，`merge` 产物追加：

```
新的 zy2 = 这一轮的 zy2 − resolved 里出现的 entry + merge 产出的新条目
```

（`merge` 的正文由模型给，程序把它当一条新 item 追加。这是 zy2 唯一会变大的地方。）

第 5 步（裁决）——zy2 不变，程序只记「哪些 item 已经出过归宿」，收尾时用。

理由：模型吐一份新清单，漏一条就是**悄悄丢一条事实**，没有任何校验能发现。程序算的话，「该移走的移走、该留的留」是硬保证。

所以 deal 只负责判断，zy2 的维护是程序的事。

### 4.3 新增 `already_current`，以及 deal 不许出 `insert`

**新增动作词 `already_current`**：这条 item 跟某条已有记忆是同一件事、而且那条记忆仍然正确 → **不写库**，只标记这条 item 已经出过归宿（第 2 步里是移出 zy2；第 5 步里只是记一笔）。

为什么必须新增：现在这种情况模型是「不产出动作」；但第 6 步会把「一条归宿都没出过」的 item 全部 insert——不显式表达，就会被当成新事实**重复写一遍**。

**第 5 步的 deal 不许出 `insert`**：insert 只由程序在第 6 步统一生成（对一条归宿都没出过的 item 各生成一个）。理由：deal 若在第 1 块就能出 insert，这条 item 就被当成新事实定死了，而它可能在第 5 块里其实是某条旧记忆的改口。让每条 item **看完所有块再定性**是不是新事实。

### 4.4 两处的白名单

| 阶段 | 「可比对的东西」 | 允许的 op | targets 指向 |
|---|---|---|---|
| 第 2 步 去重 | 一块 zy1（同场更早抽出的条目） | `already_current`、`merge` | 这块 zy1 里的序号 |
| 第 5 步 裁决 | 一块候选（库里的记忆行）**+ 本 job 已变更的行** | `replace`、`merge`、`conflict`、`remove`、`covered_by_resident`、`supersede_by_resident`、`already_current`（**没有 insert**） | 本块候选的全局序号，或已变更行的序号 |

三个例外：

- **`covered_by_resident` 的 `targets` 留空**（它不指向任何行：常驻已经覆盖了这次的内容）。
- **`supersede_by_resident` 的 `resident` 序号指向常驻行，常驻行可能不在本块** → 校验放宽到「在**全部候选**里且 `layer=resident`」。理由：它只是被指向的对象，不参与裁决竞争；不放宽的话，切块会把这个动作弄丢。
- **targets 指向「本 job 已变更的行」时，只允许 `merge`**；`replace` / `remove` / `conflict` / `supersede_by_resident` 指向已变更行 → 丢该条。理由：已变更的行是本 job 刚写的，再改一次会来回改。

### 4.5 两个 resident op 的区别（别混）

- **`covered_by_resident`**：这次抽出来的内容，**常驻记忆里已经有了** → 什么都不写。程序侧直接跳过，连一行都不碰（注释：这是模型的判断，程序不推翻）。
- **`supersede_by_resident`**：库里有一条**旧的召回行**，它已经被某条常驻行覆盖 → 把那条旧召回行标记为被这条常驻行取代（写 `superseded_by` 指针，历史链查得到）。`targets` 指向旧召回行，`resident` 指向常驻行。程序侧校验：resident 是常驻行、targets 都是召回行、`source=user` 的跳过（不机械级联）。

一句话：前者是「这次的内容不用写」，后者是「库里那条旧的要去掉、指向常驻」。一个不动库，一个动库。

### 4.6 校验：丢动作不丢事实

每条 `resolved` **独立**校验，坏的**丢那一条**，其他继续（沿用 doc/65 §4.8「单条非法丢单条」的口径）：

- `entry` 越界 / 重复（重复的丢后面那条——每条 item 每块至多一个归宿）
- `op` 不在白名单（含第 5 步出现 `insert`）
- `targets` 里出现不在本块、也不是已变更行的序号
- `targets` 指向已变更行但 `op` 不是 `merge`（§4.4 例外三）
- `replace` / `merge` 缺 `content`
- 第 2 步的 `already_current` 方向给反或同序号（见 §4.7）

**丢一条动作不会丢事实**：被丢的动作不算数 → 这条 item 在这一块里当作「没找到归宿」，继续看后面的块；到第 6 步还一条归宿都没出过，就按新事实 insert。最坏是多写一条重复的，不是少记一条。

整体 JSON 解析不了 → 整 job 重试（既有口径）。

### 4.7 第 2 步的「以最新为准」由程序复核

zy1 按时间顺序编号，`already_current` 的 `entry` 必须**小于**它的 `target`（先说的那条被丢）。模型给反了，程序纠正成丢序号小的那条并记一行日志；给成同一个序号 → 无法判定，丢该条。

---

## 5. 每一步超预算怎么办

| 阶段 | 超了什么 | 怎么办 | 失败文案要说什么 |
|---|---|---|---|
| 1 抽取 | 一条消息自己就超预算 | **明确失败** | 消息序号 + token 数 + 预算 |
| 1 抽取 | 一段装不下了 | **拆成两段**，不切单条消息 | 不失败，日志一行 |
| 2 去重 | zy2 大到装不下下一块 zy1 | **明确失败** | zy2 条数 + token + 预算 + 建议把这场拆成多次派工 |
| 4 切块 | 一条候选行自己就超预算 | **明确失败** | 候选序号 + token + 预算 |
| 4 切块 | 一块装不下了 | **拆成两块**，块不重叠 | 不失败，日志一行 |
| 5 裁决 | zy2 + 已变更行 + 一条候选就超预算 | **明确失败** | zy2 条数 + 已变更行数 + token + 预算 + 建议把这场拆成多次派工 |
| 任意 | 模型侧报 context window exceeded | **预算减半重试**（§3）；减到装不下本次最长的一条消息时转明确失败 | 降档次数 + 最终预算 + 建议声明 `-memory-window` |

**单条 item / 单个动作字段非法**（序号越界、序号重复、op 不在白名单、字段缺失）→ **丢这一条，其他继续**（沿用 doc/65 §4.8 既有口径）；这条 item 在这一块里当作「没找到归宿」，继续看后面的块。

**整体 JSON 解析不了** → 整 job 重试（既有口径）。

---

## 6. 数据怎么在步骤之间流

```
对话消息 ──1 切段──▶ 每段一次抽取 ──▶ zy1（item 列表，带 valid_from/expires_at）
zy1 ──2 按预算切块、逐块 deal（zy2 累积）──▶ zy2
候选（全部 active，一次读）──4 按预算切块──▶ 候选块序列
zy2 + 候选块 ──5 逐块 deal（item 不消费）──▶ 动作列表（按轮次顺序）＋「哪些 item 已出过归宿」
   每轮动作同时应用到**内存候选副本**，产出的行作为「已变更的行」进下一轮的输入
没出过归宿的 zy2 ──6 每条一个 insert（字段照抄）──▶ 补进动作列表末尾
全部动作 ──7 一个事务、按顺序执行──▶ memory_items + batch_id/batch_payload/batch_committed_at + job done
```

四条不变量（改代码时别破）：

1. **每个原候选恰好进一个块** → 每个原候选只被一轮看到 → 不同轮的动作不会指向同一个**原**候选，**不需要「跨轮冲突检测」**。同一轮里两个动作指向同一候选，写库事务逐条执行时会发现目标状态已变 → 整批拒绝（既有行为）。
2. **每条 item 每块至多一个归宿**（同一轮 resolved 里 entry 重复 → 丢后面那条）→ 动作数 ≤ item 数 × 块数，结构性上限，写库事务内按这个复核。
3. **写库永远一个事务、一次提交、按轮次顺序执行**（doc/65 §4.8）：分的是模型调用，不是事务。任一轮失败 → 什么都还没写 → 重试干净。
   - 这也是**中途不写 PG** 的原因：中途写会留下「行写了、批次没记」的中间态，重试会重新分析、重复写行。
4. **已变更的行只进后续轮次的输入，且只能被 `merge` 指向**（§4.4 例外三）：它已经被本 job 改过，再 `replace` / `remove` 会来回改。

---

## 7. 新流程要有哪些函数

按七步列。每个函数写清**做什么、签名、不做什么**。名字是建议——开发模型可以按仓库习惯调整，但职责和边界不能变。

### 7.1 预算（§3）

- `memoryLimit(window int) int`：纯函数。`window > 0` → `window × memoryOccupancy`；`window ≤ 0` → `memoryDefaultWindow × memoryOccupancy`。默认 `memoryDefaultWindow = 65536`、`memoryOccupancy = 0.5` → 32768。
- 降档重试：调用撞到厂商 `context window exceeded` 时把预算减半再试（`overflow.go` 已能识别这个错误）；减到「可用输入装不下本次最长的一条消息」就停，转明确失败。
- `memoryInputBudget(prompt string, outputReserve int) int`：`limit − count(prompt) − outputReserve`。
- `count(s string) int`：有 token 计数器就用它，没有就按字符数估（单测直接构造时不报错）。
- 装配：`Server` 加 `counter` 字段 + `SetTokenCounter`（不改 `NewServer` 签名）；引擎旗标 `-memory-window`（默认 0）。

### 7.2 第 1 步 抽取

- `batchInputMessages([]RunlogEntry, budget int) ([][]RunlogEntry, error)`：按**整条消息**切段，不切单条；单条自己超预算 → 返回错误。
- `renderInputSegment([]RunlogEntry) string`：渲染一段，**不截断**。postrun / inrun 路径只渲染 user / assistant / system 三种 role——**工具行整行不进**。
- `renderRememberInput(messages, evidenceAt) string`：remember 路径的渲染，**不截断**，但**照旧渲染工具行**（这条路径不动）。
- `extractEntries(ctx, m, job, input string) ([]memoryEntry, error)`：一次抽取调用 + 解析 + 存储上限校验。
  - 存储上限（**不是**输入截断，保留）：正文超 200 rune → 丢该 item；原话超 200 rune → 截断。
  - 抽取提示词加一句：「这是对话现场的一段（片段 k/N）。只抽这一段里明确说过的；别的片段里说过的事会由程序合并。」

### 7.3 deal（§4，第 2 步和第 5 步共用）

- `memoryDealPrompt`：deal 的系统提示词，一份、两处用。
- `dealRound(ctx, m, job, items []memoryEntry, opponents string, allowedOps []string) ([]dealResolved, error)`：一次 deal 调用。输入 = 渲染后的 items（带序号）+ 渲染后的对手方（带序号）；输出 = 解析并逐条校验过的 resolved（坏的丢单条；整体解析不了返回错误）。
- `applyResolved(items []memoryEntry, resolved []dealResolved, phase) (kept []memoryEntry, actions []memoryAction)`：程序维护 zy2 与动作列表。第 2 步：出了归宿的移出，`merge` 产物作为新 item 追加。第 5 步：**不移出**，只记「这条已出过归宿」。两处都把能写库的 op 转成动作（`already_current` / `covered_by_resident` 只标记、不产动作）。
- `parseDealResolved(raw string) ([]dealResolved, error)` + §4.6 的逐条校验。
- 第 2 步专用：「最新为准」复核（entry 必须小于 target，反了纠正、同序号丢弃）。
- **第 2 步的跳过条件**：`len(zy1) ≤ 1` **或** zy1 只来自一次抽取调用（只有一段输入）→ 不调 deal，zy2 = zy1。理由：一次 job 的输入只是本场 run 的一轮（§7.7），只抽几条 item，跨段重复几乎不出现；预算变大后抽取几乎不切段，所以这一步大多数时候本来就该跳过。

### 7.4 第 3–4 步 候选

- `loadCandidates(ctx, job) ([]memoryExtractCandidate, error)`：读可见域**全部** active 的 resident + recall（不做检索、不设行数上限），按 id 排序后从 1 编号（job 内稳定，模型只认序号）。
- `groupCandidates(candidates []memoryExtractCandidate, budget int) ([][]memoryExtractCandidate, error)`：按预算切块、块不重叠、单条超预算返回错误。
- `candidateView`：**内存里的最新候选副本**。每轮 deal 出的动作先应用到它上面（`replace` 改正文、`merge` 合成、`remove` 标删、`insert` 追加），产出的行成为「已变更的行」，编号接在原候选之后（如 `#101`），进下一轮的输入。**它不是库里的状态**——第 7 步之前库里什么都不变。
- 渲染：`renderCandidateBlock(block) string`（序号 + 层 + scope + 正文；已变更的行加一个「本次已改」标记）、`renderItemList(items) string`（序号 + scope + 正文 + 原话 + valid_from / expires_at）。

### 7.5 第 5–7 步 裁决与写库

- 主循环：zy2 整份顺序扫候选块 → `dealRound`（对手方 = 这一块候选 **+ 已变更的行**）→ `applyResolved`（**只记「这条 item 已出过归宿」，不移出 zy2**）→ 动作按轮次顺序累积 → 动作应用到 `candidateView`。
- `finalInserts(items []memoryEntry, resolved map[int]bool) []memoryAction`：第 6 步，对**一条归宿都没出过**的 item 各生成一个 insert，字段照抄。
- `applyActions(ctx, job, candidates, actions, maxActions int) (int, error)`：第 7 步，**一个事务、按动作列表顺序**写库。动作数上限 = `item 数 × 块数`（§6 不变量 2），**在事务内复核**（doc/65 §4.8：写库前必须复核）。空批次收尾传 0。
- **写库侧要能解析「本 job 前面动作产生的行」**：`merge(#7', #15)` 的 `#7'` 是本 job 将要产生的行，不在候选表里。`resolveTargets` 现在的做法是「序号 → 候选表里的行」，要扩成「序号 → 候选表里的行 **或** 本 job 内已产生的行（内容从 `candidateView` 取）」。证据新旧检查、删除抑制这类只对库里已有的行成立的校验，对本 job 产生的行要跳过。
- `applyRememberActions(...)`：remember 路径的同款写库，不碰 `memory_jobs`（无批次行、无重放闸）。

### 7.6 观测

- `memoryExtractResult` 加 `InputBatches` / `DedupeRounds` / `JudgeRounds` / `ChangedRows` / `InputTok`（不要复用含义不同的字段）。
- `batch_payload` 改对象；`last_error` 带阶段和轮号；日志每段每块一行（含已变更行数）。

### 7.7 三条路径的差别

| | postrun | inrun | remember |
|---|---|---|---|
| 输入 | 本场 run 的整条轨迹（user / assistant / system；工具行不进） | **锚点那句用户原话 + 本场 run 内它之后至多 10 条人话/助手行**（先按 role 过滤再取窗口；工具行不进）。锚点就是本场 run 的那条用户消息，run 从它开始，所以它前面在本 run 内通常没有行；窗口被 `run_id` 限死，**跨不到历史轮** | 请求里的 messages（**照旧含工具行**） |
| 写库 | `applyActions`（写批次行、有重放闸） | 同左 | `applyRememberActions`（不碰 `memory_jobs`） |
| 失败 | job 重试 / 第三次 failed | 同左 | HTTP 错误 |

### 7.8 附录：旧代码对照（给开发模型，读方案不需要）

新流程**取代**掉的旧函数与常量（名字以当前工作区为准）：

| 旧的东西 | 它的活现在归谁 |
|---|---|
| 「筛相关候选」那一步：函数、提示词、`{"relevant":[…]}` 解析、候选切批函数、`3000` 批预算 | 切块（`groupCandidates`）+ deal |
| 「最终裁决」那一步：函数、提示词、`12000` 预算、`{"actions":[…]}` 解析 | `dealRound` + `parseDealResolved` |
| 动作数上限常量 `20` | 改成「item 数 × 块数」（三处引用 + 三个单测） |
| 整场输入总闸 `8000`、每条消息 `200` 截断 | 删——输入侧不截断 |
| 存储上限两个常量（正文 200 / 原话 200） | **留着**——它们是写库校验，不是输入截断 |

写库事务的形状（advisory lock、job 归属复核、逐条动作、常驻预算、批次标记同笔提交）**一行不改**，只换动作数阈值。

---

## 8. 契约：改什么 / 不改什么

**不改**（所以不需要动 doc/40、`expected.json`、`contract_test.go`）：

- `GET /api/memory/items`、`GET /api/memory/jobs`、`POST /api/memory/remember` 的**响应形状一个字节都不变**。
- 记忆写入的行为契约（一个事务、一个写批次、重放闸）不变。
- 不新增任何数据库列。

**会变的**：

- `memory_jobs.last_error` 的**文案**（新增几种失败，见 §5）。它会被 `GET /api/memory/jobs` 回显——**落地时核对** `expected.json` 与 `contract_test.go` 里有没有断言 lastError 具体文案的用例，有就同批更新。
- `memory_jobs.batch_payload` 的**形状**（改成对象，见 §9）。该列生产只写不读，不影响任何读取方。
- 模型提示词与动作词表（新增 `already_current`）。

**落地后仍要跑一遍活体契约**证明没碰字节：`python3 scripts/acceptance/assert_contract.py`。

---

## 9. 观测

用现成的批次机制，零新列、零回显：

- `batch_payload` 从「动作数组的 JSON」改成对象：
  ```json
  {"actions":[…],"inputBatches":[{"k":1,"tokens":8123}],"dedupeRounds":2,"judgeRounds":5,"changedRows":3}
  ```
  `memory_write_test.go` 里那条 `Contains(row.BatchPayload, "deck 放在 output/v2.html")` 的断言继续成立。
- `last_error` 必须带阶段和轮号，例：「抽取第 2/3 段失败：…」「裁决第 2/5 块失败：…」。
- 引擎日志：每段一行（job_id、段号、token、item 数）、每块一行（job_id、块号、token、本轮动作数、已变更行数、已出过归宿的 item 数）。
- **不设调用次数上限**（太大就拆）；实际调了多少次从日志和 `batch_payload` 里看。
- remember 路径不写 `memory_jobs`，观测只进日志；**不改它的响应形状**。

---

## 10. 测试与验收（完成线）

**纯函数单测**（不打模型、不用 API Key）：`memoryLimit`（声明窗 / 未声明 / 占用率换算）+ 降档重试的停止条件；`batchInputMessages` 不切单条 + 单条超预算报错；`groupCandidates` 不重叠 + 覆盖全部 + 单条超预算报错；`parseDealResolved` 的 entry 越界 / 重复 / 未知 op / targets 不在本块也不是已变更行 / 缺 content / 第 5 步出现 `insert`；**已变更行只能被 `merge` 指向**（`replace` / `remove` 指向它 → 丢该条）；**丢动作不丢事实**（被丢的动作不算数，这条 item 这一块当「没找到归宿」）；`resident` 序号跨块可引用（不在本块也通过）；zy2 由程序算（第 2 步移出已出归宿的 + 追加 merge 产物；第 5 步**不移出**）；**item 不消费**（同一条 item 在两块里各出一个动作，两个都进列表）；`candidateView` 把动作应用到内存副本（replace 改正文 / merge 合成 / remove 标删 / insert 追加）；**写库侧能解析本 job 产生的行**（`merge(#7', #15)` 跑得通）；第 2 步「最新为准」的纠正与同序号丢弃；**第 2 步的跳过条件（≤1 条，或 zy1 只来自一次抽取调用）**；第 6 步「一条归宿都没出过」的 item → insert（字段照抄）；动作数 ≤ item 数 × 块数（事务内复核）。

**占用率对照**（建议做，用来检验 0.5 这个默认）：同一份输入分别用占用率 0.3 / 0.5 / 0.8 跑，看三件事——$250 是否进库、合并是否正确、调用次数与 token 花费。结果只用于调默认值，不阻塞交付。

**快闸**：`go test -count=1 ./internal/runengine` + `go vet` 全绿。

**活体题（决定性验收）**：`129d1232` 必须答出 **5,850**（$250 进库）。跑法沿用现有评测脚本，隔离库 + 隔离引擎端口。

**必须带 `--refresh-fixture`，否则验收假红**（2026-12-07 核出）。`run_eval.py:614` 的分支是 `use_batch = fixture.is_file() and not args.refresh_fixture`，而 `scripts/eval/promptfoo/longmemeval/fixtures/129d1232/items.json` **已经存在**——旧夹具 17 条，`grep 250` 命中 0 次。不带这个参数就走 batch 直灌旧夹具：**抽取器根本不参与本次跑**，`$250` 永远不在库，答案必是 5,600。结果是代码修对了、验收却判红，开发模型会转去别处找原因，浪费一轮甚至改错地方。

正确跑法：

```bash
python3 scripts/eval/promptfoo/longmemeval/run_eval.py --qid 129d1232 \
  --settings <隔离引擎的 settings.json> --fixtures <空的临时目录> \
  --results <结果目录> --skip-judge --no-resume --refresh-fixture
```

`--fixtures` 指到一个**空的临时目录**更稳：旧夹具连读都不会被读到，跑完它会把新抽出来的结果 dump 成新夹具，那份才是修好之后的真夹具。

**判读**：日志里必须出现 `ingest=remember`（`run_eval.py:623` 打印）。出现 `ingest=batch` ＝ 这次验收没测到抽取器，不算数，必须重跑。

**生产路径活体**：起一个干净库，走一场真实 run 让 postrun 与 inrun 各跑一次，证明：工具行没进抽取输入、输入没被截断、记忆写进去了。

**机器验收命令**（交付时必须全绿）：

```bash
cd yk-tako-eino && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test -count=1 ./internal/runengine
cd yk-tako-eino && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go vet ./internal/runengine
python3 scripts/acceptance/assert_contract.py     # TAKO_BASE / TAKO_ENV 参数化
bash scripts/acceptance/check-expected.sh
bash scripts/check-master-plan.sh
bash scripts/check-doc-layout.sh
```

---

## 11. 文档同步（与代码同批）

- `doc/65` §4.7：三段流（抽 → 筛 → 裁）改成 §2 的七步；写清 limit 的来源与算式；`already_current` 进动作词表。
- `doc/65` §4.8：失败语义表按 §5 增删行。
- `doc/29` §4.4：抽取校验那段同步。
- `doc/16`：能力表 #6 与 §2c 若状态有变就改；头注基线日期同步。
- `doc/README.md`：状态与代码落点。
- 收尾跑 `scripts/check-master-plan.sh` 与 `scripts/check-doc-layout.sh`。

---

## 12. 待拍与已知缺口

### 已定（4 项，2026-12-07 收口）

1. **deal 之前不加「块内预筛」的模型调用。**
   - 2026-12-07 复盘确认：这项**讨论过但当时没拍**——用户问过「删是删除什么」，主 Agent 解释过删的是 `screenCandidates` 那一整套（不是功能），并建议不加；用户未表态。
   - 顾虑由 §10 的**占用率对照**兜底：同一份输入分别用 0.3 / 0.5 / 0.8 跑，看 deal 输入里的无关行是否真的拖累判断质量与花费。实测若显示拖累，再把预筛加回来——那时它只回序号、响应形状不变。
2. **zy2 撞预算 → 明确失败**（文案建议把这场拆成多次派工）。依据：用户口径「超了明确失败可接受，悄悄砍不可接受」。且实际不会撞——要一场抽出约 130 条 item，而一次 job 的输入只是本场 run 的一轮（§7.7），实际只抽几条。备选「zy2 内部再 deal 一次压回去」不采用：压回去等于合并近义 item，而仓库现成的 `memorySameFact` 实测对真实近义判否（Jaccard 0.635 / 0.500）。
3. **参考窗 65536（64k）＝ 用户定的；占用率 0.5 ＝ 本包定的。**
   - 用户原话（2026-12-07）：「现在模型都128k起步的哦；按一般算都有64k token；我觉得 怎么都够用吧？ 而且你应该用这个64k做 参考去变更其他参数 例如4000 token」。主 Agent 据此把原先拍的 4000 换成 `limit = 窗 × 占用率`、参考窗 65536。
   - 占用率 0.5 的依据：deal 是**判断题**（要分清同一件事 / 改口 / 冲突 / 该删），占到 80% 上下文判断力会下滑，取一半留余量。不照抄 compact 的 `窗 − min(窗/5, 16384)`——那条在 64k 窗下正好把占用推到 80%、128k 下推到 87.5%，踩线。
   - §10 的占用率对照用实测检验 0.5 这个默认值，不阻塞交付。
4. **inrun 继续看全量候选。**
   - 与 doc/65 §4.7 现有纪律「不设行数上限，第 151 条之后也要有机会参与」一致，也与用户口径「不设限额、太大就拆而不是截断」一致。
   - 花费的轴是「轮数 × 库规模」（§3）：每轮对话一个 inrun job，每个 job 都把库里全部行喂给 deal。库小的时候无所谓，库攒到几千行时每一轮都要付这个钱——§10 的对照会把真实数字打出来。
   - 另两个方向登记在此，本包不做：inrun 用「本轮摘要做 BM25 检索的 top-N + 常驻全量」（便宜很多，但检索不到的旧行没机会参与合并，可能留下重复行）；postrun 全量、inrun 检索（折中）。

### 已定：跨块相关走 Y（不消费 + 内存最新视图）

**修掉了什么**：库里有 #7「住北京」在块 1、#15「住上海（旧）」在块 2，用户说「我搬到上海了」。消费式做法在块 1 把 #7 改掉就收工，#15 没人理 → 库里两条上海。Y 之下 item 3 不移出，块 2 的输入里有 #7'（已改成上海）和 #15 → `merge(#7', #15)` → 一条。

**代价**（都已写进 §4 / §5 / §6 / §7，不再是待拍）：

- 每轮都要重送**全量 zy2**（不消费），后面几轮不比前面几轮便宜。
- 一条 item 可能出多个动作 → 动作数上限从「item 数」改成「item 数 × 块数」。
- **写库侧要能解析本 job 前面动作产生的行**（`resolveTargets` 多一个来源），这是新机制。
- 已变更的行只能被 `merge` 指向，不能再被 `replace` / `remove`（防止来回改）。
- 预算更紧：每轮输入 = zy2 + 已变更行 + 一块候选。
- **一块装得下时这套机制用不上**：默认 32768 预算下，候选小于约 30000 token 就是一块 → 只有一轮 deal，没有「后续轮次」，也没有跨块缺口。库攒到几千行才会真正走到它。

### 已知缺口（登记，不做）

- 第 1 步的输出不预留预算：一次抽太多条时输出可能被模型侧截断 → 整 job 重试（既有行为）。
- 窗是引擎级声明，不是按模型逐个查的：抽取模型和主对话模型如果窗不同，声明时取**抽取模型**那个。
- **只出现在工具回执里的事实不会被记住**（工具行不进抽取输入的代价，**仅 postrun / inrun**）：用户没说、助手也没转述的事实不进记忆。remember 路径不受影响。
- inrun 的窗口是「锚点之后至多 10 条人话/助手行」：一轮里锚点之后的人话/助手行超过 10 条时，最后几句落在窗口外（罕见）。
- 近义重复行：同一件事两种措辞仍可能各写一条（现状已有；实测同一个 5,000 事实两种措辞两条都在库）。
- postrun 证据时间缺口（doc/65 §1.8 第 8 条）、`as_of` 现实回放缺口（doc/65 §4.4）：本包不修。

---

## 13. 禁止事项

- **不许出现任何新的截断线**。太大就拆，或明确失败。
- 第 5 步的 deal **不许出 `insert`**；insert 只由第 6 步程序生成（§4.3）。
- 新的 zy2 由程序算，不让模型吐清单（§4.2）。
- 第 5 步**不许消费 item**（出了归宿不移出 zy2）；「已变更的行」只能被 `merge` 指向，不许再 `replace` / `remove`（§4.4 例外三）。
- 不新增数据库列；不改任何 API 响应形状；不改 remember 的响应形状。
- 不动抽取输入之外的 200 截断（`memory_search.go` 的渲染、`memory_pipeline.go` 的 quote 截断、`memory_write.go` 与 `memory_batch.go` 的写库校验）——它们是存储上限，该留。
- remember 路径的工具行行为不动。
- 不改任何**会进 `last_error` 回显的既有错误文案**（例：解析抽取结果失败那条）——它们属契约面，另立任务。
- 不调 `DELETE /api/dev/reset`；不动开发库 `tako`。
- 不覆盖别人在途未提交的改动（`worker.go`、`internal/config/model.go`、`scripts/eval/*` 其余文件、`doc/log/*`）。
- 不 commit、不 push、不 deploy。

---

## 14. 交付证据（缺一不可）

1. `go vet` 与 `go test -count=1 ./internal/runengine` 的完整输出（全绿）。
2. 活体题 `129d1232` 的答句（必须是 5,850）与库里 `$250` 那条 item 的输出（id / content / quote / evidence_at）。
3. 生产路径活体：postrun 与 inrun 各一次的日志，能看到工具行没进输入、输入没被截断。
4. 一次「超预算明确失败」的现场：`last_error` 原文 + job 状态。
5. 一份 `batch_payload` 样例（含 inputBatches / dedupeRounds / judgeRounds / changedRows）。
6. **一次跨块 merge 的现场**（Y 的决定性证据）：库里造「住北京」和「住上海（旧）」两条且分处不同候选块，用户说「我搬到上海了」→ 日志与库里能看到它们被 merge 成一条，而不是两条上海。
7. 四个脚本的输出（`assert_contract.py` / `check-expected.sh` / `check-master-plan.sh` / `check-doc-layout.sh`）。
8. 改动清单（文件 + 函数），以及「没碰哪些东西」的核对结果（提示词字面量、测试数据、Go 标识符、他人在途改动）。

---

## 15. 在 109 worktree 落地的差异（2026-12-07 补）

本包写在 main 的 `internal/runengine/` 之上；从 2026-12-07 起**在 109 worktree 施工**。两处代码结构已经不同，下面每一条都是「照本包原文做会撞」的地方。

**在哪做**：`/Users/yuweikang/dev/ykcode/learn/yk-tako-109`，分支 `feat/109-tako-mem-pack1`。本施工包只在 main worktree 的 `tmp/` 下，109 worktree 读绝对路径 `/Users/yuweikang/dev/ykcode/learn/yk-tako/tmp/抽取输入分批/施工包.md`。

**文件在哪**（§7 的函数全部落在子仓）：

| 本包写的 | 109 里的位置 |
|---|---|
| `memory_pipeline.go` | `yk-tako-eino/third_party/yk-tako-mem/memory/memory_pipeline.go` |
| `memory_write.go` / `memory_search.go` / `memory_store.go` / `memory_batch.go` / `memory_remember.go` | 同一目录、同名 |
| `internal/runengine/` 里剩下的 15 个 `memory_*` | **宿主适配层**（`memory_host.go`、`memory_ports.go`、`memory_http.go`、`memory_vector_host.go`、`memory_migrate.go`、`memory_clear.go`、`memory_filelock.go`、`memory_diagnostics_api.go` 等），不是内核 |

**行号全部失效**：§7.8 附录里的行号是 main 的。109 里按**函数名**找。

**快闸命令要加子仓**（§10 与 §14 的 `go test ./internal/runengine` 在 109 覆盖不到内核）：

```bash
cd yk-tako-eino && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test -count=1 ./internal/runengine
cd yk-tako-eino/third_party/yk-tako-mem && PATH="$HOME/sdk/go1.27.0/bin:$PATH" go test -count=1 ./...
```

两条都要绿，缺一条就是没验到。

**两个仓库都不 commit、不 push**：父仓 `yk-tako-109`，子仓 `third_party/yk-tako-mem`（它有自己的 `.git` 和远端 `github.com/Ykworm/yk-tako-mem`）。

**109 已经变了的地方，别按本包的「现状」假设去做**：

1. **200 rune 截断在 109 一样存在**：两处 `clipMemoryText` 都在子仓 `memory_pipeline.go` 的 **`buildInrunInput`** 函数里——`clipMemoryText(job.Quote, memoryQuoteCap)`（用户刚说的话那一行）与 `return clipMemoryText(b.String(), memoryExtractInputCap)`（整个输入兜底）。本包要修的就是这两处。**别按行号找**：第 1 步的术语改名会再挪动这个文件的行号。
2. **向量臂在 109 是正式实现**，三个文件：`memory_vector.go`（索引空间 ＋ 向量存取，652 行）、`memory_vector_search.go`（召回）、`embedding.go`（算向量）。main 那套实验表 `memory_vec_exp` 在 109 不存在。本包不碰向量，别去找它。
3. **证据时间**：main 的新口径（`evidence_at` 列 ＋ `COALESCE(evidence_at, valid_from, created_at)`）由第 1 步搬进 109（见 doc/110）。本包不动它，但排序键与注入块前缀已经是事实时间口径。
4. **109 第一包自己登记了三条未修缺口**（doc/16 的 2026-12-06 深夜基线）：向量任务永不收口（`CompleteMemoryJob` 生产路径无调用方 → 租约过期 → 对账器补投 → 重跑 → 反复调 embedding 接口；真调接口要「记忆还在 ＋ 还是 active ＋ 用户配了 embedding ＋ 空间对得上」四条都满足，否则只是空转查库）、「前 50 名」实测只回 40 条、10% 可见档中位命中 0 条。**2026-12-07 用户决定三条都推后修**（见 doc/110 第 3 步），本包不修它们；但第 1 条会干扰 §14 第 4 项「一次『超预算明确失败』的现场：`last_error` 原文 ＋ job 状态」——若观测到 embed 任务一直 `pending`／`running`，**那是第一包的缺口，不是本包的问题**，在报告里写清楚。

**库与端口**：不碰 `tako`（开发库）、`tako_cookie`（别人的引擎在用）、`tako_mem109`（109 自己的）；活体新建隔离库（`CREATE DATABASE` ＋ `vector` ＋ `pg_search CASCADE`）。端口避开 8901（用户）与 8943（别人的），用 8957–8999 里空闲的，起之前 `lsof -nP -iTCP:<端口>`。

**合并路径**：本包在 109 分支上做；109 合并回 main 的顺序与冲突面见 109 worktree 的 `doc/110-记忆线施工路线图.md` §5。
