# LongMemEval × tako（方案）

**不用 Promptfoo。** 自写 Runner（Python）按 LongMemEval 协议跑：灌历史 → 终问一次 → **照抄**官方 `get_anscheck_prompt` 拼 Judge 提示 → 调 Judge LLM → yes／no。  
原因：官方是「question + answer + response 已在同一段 prompt」；Promptfoo `llm-rubric` 是另一套外层包装，对不齐。  
能力面取舍见 [memory-benchmark-suitability.md](../../memory-benchmark-suitability.md)。  
**Golden set**（[`golden_set.json`](./golden_set.json)）：对照层 `tier=core` 收齐 oracle 内全部 knowledge-update／single-session-user／multi-session，并收齐叠在 temporal 上的 `_abs`（约 287 题）；`conditional` 为 temporal 探针 + preference 全收（不当发布闸）；**不含** `single-session-assistant`。默认 `--golden` 跑 core；按题型报分，不认 overall 500。  
未接完之前，只说「链路／子集就绪」，不说「已验过 tako 的 LongMemEval」。

目录暂放 `scripts/eval/promptfoo/longmemeval/`（历史路径）；与根上 tea 的 Promptfoo 配置无关。

## 已拍定

### 一题一条龙

```text
clear
  → 有 fixtures/<qid>/items.json 且未强制刷新？
        ├─ 是 → batch 写入 items[]（不抽）
        └─ 否 → dates 升序 → 成对 remember（同步）→ dump 成 items.json（+ 可选 meta.json）
  → 新 session 终问（text 带【提问时间】← question_date + question）
  → 收 hypothesis
  → get_anscheck_prompt(题型, question, answer, hypothesis[, abstention])
        → 整段发给 Judge LLM → yes／no
  → 下一题再 clear …
```

强制刷新：删该题 `items.json` 或 `--refresh-fixture`。  
报告注明 ingest 是 batch 还是 remember；仅 batch 绿不得写成「抽取已验过」。

**续跑（默认开）**：`--golden` 会跳过 `by_question/<qid>.json` 里已有完整 hypothesis 的题；中途 token 过期／刷新会写回 `eval.settings.json`；遇 429／113001／模型暂不可用会退避重试，单题失败标 `incomplete` 并继续后面的题。再跑同一条命令即续上。全量重跑加 `--no-resume`；只重跑 Judge 判 FAIL 的加 `--rerun-failed`。

**夹具**

```text
fixtures/<question_id>/items.json
fixtures/<question_id>/meta.json     # 可选
```

batch = `POST /api/memory/batch`（直写 `items[]`，不抽）；`remember` 语义不改。

**两个日期**

| 字段 | 用途 |
|---|---|
| `haystack_dates` | remember 分支：排场 + `observedAt` |
| `question_date` | 终问：用户 `text` 前缀 |

### 引擎口

```bash
POST /api/memory/clear
POST /api/memory/remember          # 无夹具／刷新时（同步抽）
POST /api/memory/batch             # 有夹具时直写 items[]，不抽
GET  /api/memory/items             # remember 后 dump 夹具
# 启动日志：memory: mode=pipeline extract=false postrun=… recall=… rag=…
POST /api/runs                     # 终问
```

pipeline；`TAKO_MEMORY_EXTRACT=off`／`-memory-extract=false`；开跑后对上日志 `extract=false`。终问不登记 inrun／postrun；remember／batch 仍可写库。

### 连接配置（JSON，不靠环境变量）

**填这里（本机真值，已 gitignore）：**  
[`eval.settings.json`](./eval.settings.json)

可先从样例抄：[`eval.settings.example.json`](./eval.settings.example.json)

| 字段 | 填什么 |
|---|---|
| `baseUrl` | tako 评测引擎 HTTP 根 |
| `login` / `token` | 测账号；有 token 可空着 login |
| `workspaceId` | 评测用项目 id |
| `judge.baseUrl` / `apiKey` / `model` | **Judge 用的 LLM**（官方模板打分）；可与引擎模型不同 |

默认共用一个 `workspaceId`，题间 `clear`；`per_question` 仅并行／强隔离时用。`baseUrl` 按整次评测换引擎，不按题换。

### Judge（已拍：复刻官方，不用 Promptfoo）

| 项 | 说明 |
|---|---|
| 真源 | [evaluate_qa.py](https://github.com/xiaowu0162/LongMemEval/blob/main/src/evaluation/evaluate_qa.py) 的 `get_anscheck_prompt` **原文** |
| 输入 | `question_type`（选模板）、`question`、`answer`、`hypothesis`（作 response）；`_abs` → abstention 模板 |
| 输出 | Judge 模型 yes／no → 记 `autoeval_label` |
| 落地 | Runner 内嵌或 `judge.py` 抄模板函数；可直接调官方脚本对 hypothesis jsonl 打分 |

knowledge-update 官方允许旧新并列但现行对也算对——对榜照抄；不当 tako「现行唯一」产品闸。

### Runner 文件（拟）

| 文件 | 作用 |
|---|---|
| `run_eval.py` | 一条龙入口：读 settings、子集、clear／batch|remember、终问、调 Judge、写结果 |
| `judge.py` | `get_anscheck_prompt` + 调 Judge API（或封装调用官方 evaluate_qa） |
| `eval.settings*.json` | 连接与 Judge 模型 |
| `fixtures/<qid>/` | 夹具 |
| `inventory.py` | 已有：题型盘点 |

不建 `promptfooconfig.yaml`／provider／llm-rubric。根目录 tea Promptfoo 套件仍可单独练判断器，与本评测无关。

### 测试结果放哪（已拍：按题看，不用 run_id 目录）

主视角是 **question_id**，和夹具对齐；**不要**用一层 opaque `run_id/` 当主浏览结构。

```text
tmp/longmemeval-results/
  by_question/
    <question_id>.json     # 该题最近一次（或覆盖写）：hypothesis、label、ingest、时间、judge 摘要
  suite/
    latest.json            # 最近整次跑的汇总：按题型准确率、题列表指针
    history/               # 可选：整次跑的归档，文件名用时间戳即可（给人偶尔翻，不是日常入口）
```

- 打开／对题：直接看 `by_question/gpt4_2655b836.json`。  
- 夹具仍在 `fixtures/<qid>/`；结果在 `tmp/…/by_question/`（**不入库**）。  
- 同题再跑默认 **覆盖** 该题 json；若要留旧结果，再拷到 `suite/history/`，不把 history 当默认浏览方式。

**HTML 浏览**

```bash
python3 scripts/eval/promptfoo/longmemeval/view_results.py
# 浏览器打开 http://127.0.0.1:8765/
```

页面：[`results_viewer.html`](./results_viewer.html)（脚本会拷到结果目录作 `index.html`，并写 `summary.json`／`suite/latest.json`）。左侧 Summary 含 overall 合计、按题型、按拒答、按 tier、题型×拒答、**按错误类别**，以及相对 golden 的覆盖；中间列表可筛题型／拒答／tier／判分／**错误类别**／**已处理**；点开看 hypothesis、**错误类别／原因**、Judge、**原 sessions**（`/sessions/<qid>.json` ← oracle）与 **抽取后 items**（`/fixtures/<qid>/items.json`）。列表与详情可打钩「已处理」，经 `PUT /handled` 写入结果根 `handled.json`（`qid → true`；与 `by_question` 分开，避免重跑覆盖）。overall 只作合计，按题型报分。无结果时可「打开 JSON 文件」多选 `by_question/*.json`（也可顺带选 `golden_set.json`）；sessions／fixtures／打钩落盘仍要靠 `view_results.py` 起的 HTTP。

### 失败归因（错误类别）

对已有 `by_question/*.json` 的 FAIL，用与 Judge 相同的 LLM（`eval.settings.json` 的 `judge`，可另写 `classifier`）打标：

```bash
python3 scripts/eval/promptfoo/longmemeval/classify_errors.py
python3 scripts/eval/promptfoo/longmemeval/classify_errors.py --limit 5   # 先小批
python3 scripts/eval/promptfoo/longmemeval/classify_errors.py --rerun    # 重打
```

- 每题回写 `error_category`、`error_reason`（另有 `error_classified_at`／模型名）。
- 类别 map 持久化在结果目录 `tmp/longmemeval-results/error_categories.json`（`key → 中文说明`）；**已有 key 不新增**，模型只有对不上时才加新 key。
- 种子类别与 [doc/log/2026-12-06-longmemeval-core失败分桶.md](../../../doc/log/2026-12-06-longmemeval-core失败分桶.md) 四桶对齐。页面下拉读这份文件。

## 数据（不入库）

- `data/longmemeval_oracle.json` 起步；S／M cleaned 后做  
- `data/` gitignore  

```bash
mkdir -p scripts/eval/promptfoo/longmemeval/data && cd scripts/eval/promptfoo/longmemeval/data
curl -L -o longmemeval_oracle.json \
  https://huggingface.co/datasets/xiaowu0162/longmemeval-cleaned/resolve/main/longmemeval_oracle.json
python3 ../inventory.py
```

## 施工进度

| 步 | 内容 | 状态 |
|---|---|---|
| 1 | oracle + `inventory.py` | **已有** |
| 2 | `remember`／`clear` HTTP | **已有** |
| 3 | `POST /api/memory/batch` + remember 后 dump `fixtures/<qid>/items.json` | **已有** |
| 4 | `run_eval.py` 一条龙（batch\|remember → 终问 → Judge → 落盘／summary） | **已有** |
| 5 | `judge.py` 复刻官方 `get_anscheck_prompt` | **已有** |
| 6 | 结果 + HTML Summary（按题型／拒答／tier） | **已有** |
| 7 | `golden_set.json`（对照加厚：core≈287／含 conditional≈319） | **已有** |
| 8 | 对照绿跑 `--golden`（默认 tier=core，按题型报分） | 冒烟已通（`6a1eabeb` remember→dump→batch→终问→Judge=PASS）；全量 core 用 `--golden`／`--limit` 分批开跑 |
