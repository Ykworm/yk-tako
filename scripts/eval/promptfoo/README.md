# Promptfoo Eval（记忆语义缝 · 学习／演进中）

目的：用 Promptfoo 当 **runner**，写可入库的金样（配置与准则），练「金样 → 跑受试 → 断言 → 报告」。

- **本体**（本目录）：`promptfooconfig.yaml`、rubric、`package.json` —— 进版本库，方便别人看见 Eval。  
- **结果**：写到仓库根 `tmp/promptfoo-results/`（`tmp/` 已 gitignore，不入库）。  
- **依赖**：`node_modules/` 本地 `npm install`，不入库。

## 这轮覆盖什么

1. `promptfooconfig.yaml`：cases、`vars`、表述变体  
2. `llm-rubric`／`not-llm-rubric`：书面标准判语义等价（不是 raw 概率当闸）  
3. `npm run eval`：离线跑一遍看 PASS／FAIL  

**踩坑**：`file://rubrics/*.txt` 里的 `{{expected}}` **不会展开**（2026-12-04 实测）。准则先内联在 yaml 的 `assert.value`（可用 YAML anchor）。`rubrics/` 可留人读副本，断言以 yaml 内联为准。

**尚未接**：tako 真引擎、查 `memory_items`。下一刀：custom provider + javascript assert（可观测结果）。

**2026-12-04**：4／4 绿（2 条同义 PASS + 2 条负例 `not-llm-rubric` PASS）。

**LongMemEval**：方案见 [longmemeval/README.md](./longmemeval/README.md)（**不用 Promptfoo**；自写 Runner + 官方 Judge 模板）。目录暂挂于此；与上面 tea 套件无关。

## 怎么跑

需要 OpenAI 兼容的判断模型密钥（可用本机 `yk-tako-eino/.env` 的 DeepSeek）：

```bash
cd scripts/eval/promptfoo
npm install
set -a && source ../../../yk-tako-eino/.env && set +a
export OPENAI_API_KEY="$DEEPSEEK_API_KEY"
export OPENAI_BASE_URL="${DEEPSEEK_BASE_URL:-https://api.deepseek.com}"
npm run eval
# 看 UI：npm run view
```

JSON 报告默认落在 `tmp/promptfoo-results/latest.json`。

## 和 tako 记忆 Eval 的关系

| 本目录现在 | 以后接到 tako |
|---|---|
| 判「两句偏好是否等价」 | custom provider 真跑会话 |
| 只看模型输出字符串 | 再加 javascript：查库／文件等可观测结果 |

能力 ID 与分层口径仍以 [doc/97](../../../doc/97-记忆能力Eval.md) 为准；本目录是 Promptfoo 载体上的第一刀，不是取代 `scripts/eval/run_eval.py` 全家桶。
