# 2026-12-06 LongMemEval core 失败分桶

> 性质：**诊断记录**（`doc/log/`，不作施工真源）。「现在该怎么改抽取／时间戳／召回」以后续拍定的 `doc/NN` 或施工包为准。
> 状态：分桶与证据已写入；**处置方案未拍**——第 4 节先留空位，下一轮讨论填。
> 日期：2026-12-06。依据 `tmp/longmemeval-results/`（core 全量跑完，summary 合计 287 题）与 `scripts/eval/promptfoo/longmemeval/fixtures/`。
> 跑法备忘：几乎全是 `ingest=remember`（284／287），测的是抽取 → 入库 → 召回 → 作答，不是 batch 直灌。
> 抽取与 mem0 的对照见 [2026-12-06-mem0与tako抽取对照.md](2026-12-06-mem0与tako抽取对照.md)。

## 0. 总分（只作背景）

| 切面 | Pass rate |
|---|---|
| overall（core） | **39.7%**（114／287） |
| multi-session | **23.3%**（非拒答约 **16.5%**） |
| single-session-user | 50% |
| knowledge-update | 53.9% |
| 拒答题（`_abs`） | **93.3%** |
| 非拒答题 | 33.5% |

链路能跑通，拒答也准。差分主要砸在非拒答题，尤其跨多场聚合。

浏览：`python3 scripts/eval/promptfoo/longmemeval/view_results.py` → http://127.0.0.1:8765/  
详情栏可对照 **原 sessions**（oracle）与 **抽取后 items**（夹具）。

## 1. 173 道 FAIL 怎么分的桶

对每道 FAIL：看标准答案字符串／词面是否出现在该题 `fixtures/<qid>/items.json` 的 `content`＋`quote` 里（粗粒度 token 重叠；**不是**人工逐题精标）。再结合 hypothesis 是否拒答口吻，得到四桶：

| 桶 | 题数 | 含义 |
|---|---|---|
| `extract_miss` | **111** | 夹具里基本没有标准答案所需事实（重叠 &lt; 0.3） |
| `partial_facts` | **29** | 只剩半截（重叠在 0.3～0.7） |
| `facts_in_store_but_refused` | **27** | 事实在库里（重叠 ≥ 0.7），模型仍说「查不到／不能答」 |
| `facts_in_store_but_wrong` | **6** | 有事实但答错（重叠 ≥ 0.7，且非拒答口吻） |

合计 111＋29＋27＋6＝173。  
173 道 FAIL 里约 **156** 道 hypothesis 是拒答口吻——「没把握就说没有」在 `_abs` 上是加分项，在非拒答题上把抽取缺口和时间戳问题一起放大了。

早期分桶是一次性 token 重叠诊断。之后可用 LLM 归因入库：`python3 scripts/eval/promptfoo/longmemeval/classify_errors.py`（写回每题 `error_category`／`error_reason`，类别 map 在 `tmp/longmemeval-results/error_categories.json`）。边界题（例如答案是纯数字、夹具里碰巧有同数字）仍可能被粗标误伤，处置前对代表题做人工核对。

## 2. 每桶在讲什么戏

### 2.1 `extract_miss`（111）——标准答案所需事实根本没进夹具

**戏**：oracle 会话里用户明说了可计数／可定位的事实；`remember` 抽完之后，夹具里只剩计划、偏好、笼统叙述，关键日期或完成态事件没了。终问模型按库作答，诚实说「凑不出来」——按夹具现状这句话往往说得通，题却判 FAIL。

**例：`00ca467f`（multi-session）**  
问：三月看了几次医生？金标：**2**。  
oracle 原文有：

- March 3rd 去见了 Dr. Smith（支气管炎）  
- March 20th 复诊见了 Dr. Thompson  

夹具却常见「已经去看过初级保健医生」（无 March 3 日期）、「打算预约」、物理治疗计划等；**两次已完成就诊的日期几乎没留下来**。

同类形态：婚礼赴宴场次、露营天数、看房套数——夹具常变成「筹划中／偏好／计划」，可计数的完成事件没落盘。这是 multi-session 低分的主因。

### 2.2 `partial_facts`（29）——有碎片，拼不出金标

夹具里能对上一部分词面，但缺拼出金标所需的另一半（缺人数、缺金额、缺「哪几对新人」等）。模型可能半答、拒答或猜错。与 `extract_miss` 同属抽取保真问题，只是丢得没那么干净。

### 2.3 `facts_in_store_but_refused`（27）——库里有，仍拒答

**戏**：`content` 里已经有金标事实，终问却以提问时间（多为 **2023**）为准，发现记忆条目的墙钟时间是 **2026-12-05／06**，当成「未来记录」丢掉，于是拒答。

**例：**

| qid | 金标 | 夹具里有 | 拒答理由（大意） |
|---|---|---|---|
| `ad7109d1` | 500 Mbps | 「已升级到 500 Mbps」 | 条目日期 2026，提问在 2023 |
| `8ebdbe50` | Data Science 认证 | 有该认证 | 同上，时间对不上「上个月」 |
| `9ea5eabc` | Paris | 「最近全家去了巴黎」 | 登记时间晚于提问时间三年多 |

根因指向：`remember` 时 haystack 的会话日期（`observedAt`／`haystack_dates`）**没有成为模型作答时认的事实时间**；墙钟 `createdAt` 抢了戏。Viewer 里对照 sessions 与 items 的日期字段即可复现。

### 2.4 `facts_in_store_but_wrong`（6）——有事实但答错

数量少。有的是跨场计数少计／多计，有的是实体没对齐却硬答。需要逐题看 hypothesis，不宜和「拒答」混成一类处置。

## 3. 和题型的交叉（阅读用，不是第二套真源）

- **multi-session** 失败最多，且高度重叠 `extract_miss`：跨场聚合依赖「每场关键完成态都留下」，抽取一漏，终问无法补。  
- **拒答题** 很强：策略「证据不足就承认不知道」本身成立。  
- 因此：**先修抽取保真与事实时间锚定，再谈调终问口吻**；只把模型改得更敢答，会在 `extract_miss` 上换成乱答，分不一定真高。

## 4. 如何处理（待填）

下面只挂题目，**不预设选项权重**；讨论后把拍定写进本节，必要时再开 `doc/NN`／施工包。

1. **`extract_miss`／`partial_facts`**：抽取 prompt、合并规则、是否对 LongMemEval 会话结构（多轮、旁支计划）单独加压？是否先用 batch 金夹具把「召回＋作答」与「抽取」拆开报分？  
2. **`facts_in_store_but_refused`**：`observedAt`／haystack 日期如何进入存储、召回过滤与终问可见字段？与墙钟 `createdAt` 的分工？  
3. **`facts_in_store_but_wrong`**：6 题人工归类后再说要不要动推理侧。  
4. **评测产品**：分桶是否固化进 `summary.json`／viewer？代表题是否钉成回归清单？  
5. **和 doc/109／记忆内核的关系**：这些问题算评测暴露的产品缺口，还是评测夹具／时间协议缺口——处置归属写清，避免和 tako-mem 第一包抢面。

## 5. 证据落点

| 材料 | 路径 |
|---|---|
| 汇总 | `tmp/longmemeval-results/summary.json` |
| 逐题结果 | `tmp/longmemeval-results/by_question/<qid>.json` |
| 抽取夹具 | `scripts/eval/promptfoo/longmemeval/fixtures/<qid>/items.json` |
| 原会话 | oracle `data/longmemeval_oracle.json`（经 viewer `/sessions/<qid>.json`） |
| 跑法说明 | `scripts/eval/promptfoo/longmemeval/README.md` |

---

**所以这解决了什么（本文范围）**：把「LongMemEval 很差」收成四类可对质的失败形态，并各挂至少一例；下一步只讨论处置，不再从总分重新猜原因。
