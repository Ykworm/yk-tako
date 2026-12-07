#!/usr/bin/env python3
"""用 Judge／小米模型给已有 LongMemEval 结果打 error_category + error_reason.

对 FAIL（默认）逐题：
  读 by_question/<qid>.json + 可选 fixtures/<qid>/items.json
  → 把「现有类别 map」塞进 prompt → 调 LLM
  → 类别已存在则复用；否则写入 error_categories.json
  → 回写该题 json 的 error_category / error_reason

用法（仓库根或本目录）:
  python3 scripts/eval/promptfoo/longmemeval/classify_errors.py
  python3 scripts/eval/promptfoo/longmemeval/classify_errors.py --limit 5
  python3 scripts/eval/promptfoo/longmemeval/classify_errors.py --rerun
"""

from __future__ import annotations

import argparse
import json
import sys
import time
from pathlib import Path
from typing import Any

from error_categories import (
    CATEGORIES_NAME,
    categories_path,
    load_categories,
    merge_category,
    parse_classifier_json,
    save_categories,
    utc_now,
)
from judge import call_judge
from summary import label_of, write_summary

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[3]
DEFAULT_RESULTS = REPO / "tmp" / "longmemeval-results"
DEFAULT_SETTINGS = HERE / "eval.settings.json"
DEFAULT_FIXTURES = HERE / "fixtures"
DEFAULT_GOLDEN = HERE / "golden_set.json"


def load_json(path: Path) -> Any:
    return json.loads(path.read_text(encoding="utf-8"))


def save_json(path: Path, data: Any) -> None:
    path.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def fixture_snippet(fixtures_dir: Path, qid: str, *, max_items: int = 24, max_chars: int = 3500) -> str:
    path = fixtures_dir / qid / "items.json"
    if not path.is_file():
        return "(无夹具 items.json)"
    try:
        raw = load_json(path)
    except (json.JSONDecodeError, OSError) as exc:
        return f"(夹具读取失败: {exc})"
    items = raw.get("items") if isinstance(raw, dict) else raw
    if not isinstance(items, list):
        return "(夹具格式异常)"
    lines: list[str] = []
    total = 0
    for i, it in enumerate(items[:max_items]):
        if not isinstance(it, dict):
            continue
        content = str(it.get("content") or "").strip()
        quote = str(it.get("quote") or "").strip()
        line = f"- {content}"
        if quote:
            line += f"\n  quote: {quote[:180]}"
        if total + len(line) > max_chars:
            lines.append(f"… 另有 {len(items) - i} 条未展示")
            break
        lines.append(line)
        total += len(line)
    if not lines:
        return "(夹具 items 为空)"
    if len(items) > max_items:
        lines.append(f"… 共 {len(items)} 条，仅展示前 {max_items}")
    return "\n".join(lines)


def build_prompt(
    row: dict[str, Any],
    categories: dict[str, str],
    items_text: str,
) -> str:
    cat_json = json.dumps(categories, ensure_ascii=False, indent=2)
    return f"""你是 LongMemEval 失败归因助手。根据题目、金标答案、模型回答（hypothesis），以及抽取后入库的记忆条目摘要，判断失败主因。

现有错误类别 map（key → 中文说明）。**优先复用已有 key**；只有确实对不上时才提出新的 snake_case key，并给出 new_label。

{cat_json}

输出要求：只输出一个 JSON 对象，不要 markdown 代码块，不要其它说明。字段：
{{"category":"<key>","reason":"<一两句中文，写这道题的具体原因>","new_label":null}}
若必须新建类别：new_label 填中文说明；否则 new_label 必须为 null。

归类提示：
- 夹具摘要里几乎看不到金标关键事实 → extract_miss
- 夹具只有半截、拼不出金标 → partial_facts
- 夹具已有金标事实，但 hypothesis 因时间戳／查不到而拒答 → facts_in_store_but_refused
- 夹具有事实，模型给了错误的具体答案 → facts_in_store_but_wrong
- 其它 → other 或新建 key

question_id: {row.get("question_id")}
question_type: {row.get("question_type")}
abstention: {row.get("abstention")}
ingest: {row.get("ingest")}

question:
{row.get("question")}

gold answer:
{row.get("answer")}

hypothesis:
{row.get("hypothesis")}

fixture items 摘要:
{items_text}
"""


def list_result_paths(by_q: Path) -> list[Path]:
    return sorted(
        p for p in by_q.glob("*.json") if p.name != "index.json" and p.is_file()
    )


def needs_classify(row: dict[str, Any], *, rerun: bool, only_fail: bool) -> bool:
    if "question_id" not in row:
        return False
    lab = label_of(row)
    if only_fail and lab != "fail":
        return False
    if lab == "pass":
        return False
    if rerun:
        return True
    return not (row.get("error_category") and row.get("error_reason"))


def classifier_cfg(settings: dict) -> dict:
    """优先 settings.classifier；否则复用 judge（当前小米模型）。"""
    c = settings.get("classifier")
    if isinstance(c, dict) and c.get("apiKey") and c.get("baseUrl"):
        return c
    j = settings.get("judge") or {}
    if not j.get("apiKey") or not j.get("baseUrl"):
        raise RuntimeError(
            "需要 eval.settings.json 里的 judge（或 classifier）配置 baseUrl + apiKey + model"
        )
    return j


def run(args: argparse.Namespace) -> int:
    results = args.results.resolve()
    by_q = results / "by_question"
    if not by_q.is_dir():
        print(f"无结果目录: {by_q}", file=sys.stderr)
        return 1
    if not args.settings.is_file():
        print(f"缺配置: {args.settings}", file=sys.stderr)
        return 1

    settings = load_json(args.settings)
    cfg = classifier_cfg(settings)
    cat_file = categories_path(results)
    store = load_categories(cat_file, seed_if_missing=True)
    cats: dict[str, str] = store["categories"]

    paths = list_result_paths(by_q)
    todo: list[Path] = []
    for path in paths:
        try:
            row = load_json(path)
        except (json.JSONDecodeError, OSError):
            continue
        if needs_classify(row, rerun=args.rerun, only_fail=args.only_fail):
            todo.append(path)
    if args.limit and args.limit > 0:
        todo = todo[: args.limit]

    print(f"results: {results}")
    print(f"categories: {cat_file} ({len(cats)} keys)")
    print(f"model: {cfg.get('model')} @ {cfg.get('baseUrl')}")
    print(f"to classify: {len(todo)} (of {len(paths)} files)")

    ok = fail = skip = 0
    for i, path in enumerate(todo, 1):
        row = load_json(path)
        qid = str(row.get("question_id") or path.stem)
        print(f"\n==== [{i}/{len(todo)}] {qid} ====")
        items_text = fixture_snippet(args.fixtures, qid)
        prompt = build_prompt(row, cats, items_text)
        try:
            raw, usage = call_judge(cfg, prompt, timeout=args.timeout)
            parsed = parse_classifier_json(raw)
            key, added = merge_category(
                store, parsed["category"], new_label=parsed.get("new_label")
            )
            if added:
                save_categories(cat_file, store)
                cats = store["categories"]
                print(f"  + new category {key} = {cats[key]}")
            row["error_category"] = key
            row["error_reason"] = parsed["reason"]
            row["error_classified_at"] = utc_now()
            row["error_classifier_model"] = str(cfg.get("model") or "")
            row["error_classifier_raw"] = raw.strip()[:2000]
            save_json(path, row)
            print(
                f"  category={key} tokens={usage.get('total_tokens')} "
                f"reason={parsed['reason'][:120]}"
            )
            ok += 1
        except Exception as exc:
            print(f"  FAIL classify: {exc}", file=sys.stderr)
            fail += 1
            if args.stop_on_error:
                break
            time.sleep(args.backoff)
            continue
        if args.sleep > 0:
            time.sleep(args.sleep)

    # PASS 行保持无错误字段；可选清掉误标
    if args.clear_pass_errors:
        for path in paths:
            row = load_json(path)
            if label_of(row) == "pass" and (
                row.get("error_category") or row.get("error_reason")
            ):
                row.pop("error_category", None)
                row.pop("error_reason", None)
                row.pop("error_classified_at", None)
                row.pop("error_classifier_model", None)
                row.pop("error_classifier_raw", None)
                save_json(path, row)
                skip += 1

    save_categories(cat_file, store)
    summary = write_summary(results, golden_path=args.golden_set)
    by_err = summary.get("by_error_category") or {}
    print(f"\ndone ok={ok} classify_fail={fail} cleared_pass={skip}")
    print(f"wrote {cat_file} ({len(store.get('categories') or {})} categories)")
    print(f"summary by_error_category keys: {len(by_err)}")
    return 0 if fail == 0 else 2


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--results", type=Path, default=DEFAULT_RESULTS)
    ap.add_argument("--settings", type=Path, default=DEFAULT_SETTINGS)
    ap.add_argument("--fixtures", type=Path, default=DEFAULT_FIXTURES)
    ap.add_argument("--golden-set", type=Path, default=DEFAULT_GOLDEN)
    ap.add_argument("--limit", type=int, default=0, help="只处理前 N 道待分类题；0=全部")
    ap.add_argument("--rerun", action="store_true", help="已有 error_category 也重打")
    ap.add_argument(
        "--all-non-pass",
        dest="only_fail",
        action="store_false",
        help="连 unknown 也打（默认只 FAIL）",
    )
    ap.set_defaults(only_fail=True)
    ap.add_argument("--timeout", type=float, default=90.0)
    ap.add_argument("--sleep", type=float, default=0.2, help="题间休眠秒")
    ap.add_argument("--backoff", type=float, default=2.0)
    ap.add_argument("--stop-on-error", action="store_true")
    ap.add_argument(
        "--clear-pass-errors",
        action="store_true",
        help="清掉 PASS 行上误写的 error_* 字段",
    )
    return run(ap.parse_args())


if __name__ == "__main__":
    raise SystemExit(main())
