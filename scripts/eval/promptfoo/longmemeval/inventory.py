#!/usr/bin/env python3
"""Read LongMemEval JSON and print counts by question_type (and abstention).

Data lives next to this package: longmemeval/data/*.json (gitignored).
Default file: longmemeval_oracle.json (evidence sessions only; good first slice).
"""

from __future__ import annotations

import argparse
import json
import sys
from collections import Counter
from pathlib import Path

HERE = Path(__file__).resolve().parent
DEFAULT_DATA = HERE / "data" / "longmemeval_oracle.json"


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument(
        "--data",
        type=Path,
        default=DEFAULT_DATA,
        help=f"path to LongMemEval JSON (default: {DEFAULT_DATA})",
    )
    ap.add_argument(
        "--sample",
        type=str,
        default="",
        help="print one compact sample for this question_type",
    )
    args = ap.parse_args()

    if not args.data.is_file():
        print(f"missing data: {args.data}", file=sys.stderr)
        print(
            "download:\n"
            "  mkdir -p scripts/eval/promptfoo/longmemeval/data\n"
            "  cd scripts/eval/promptfoo/longmemeval/data\n"
            "  curl -L -o longmemeval_oracle.json \\\n"
            "    https://huggingface.co/datasets/xiaowu0162/longmemeval-cleaned/resolve/main/longmemeval_oracle.json",
            file=sys.stderr,
        )
        return 1

    items = json.loads(args.data.read_text())
    by_type = Counter(x["question_type"] for x in items)
    n_abs = sum(1 for x in items if str(x.get("question_id", "")).endswith("_abs"))

    print(f"file: {args.data}")
    print(f"n: {len(items)}")
    print(f"abstention (_abs): {n_abs}")
    print("by question_type:")
    for k, v in sorted(by_type.items(), key=lambda kv: (-kv[1], kv[0])):
        print(f"  {k}: {v}")

    if args.sample:
        for x in items:
            if x["question_type"] != args.sample:
                continue
            print("--- sample ---")
            print(f"question_id: {x['question_id']}")
            print(f"question: {x['question'][:200]}")
            print(f"answer: {str(x['answer'])[:200]}")
            print(f"question_date: {x.get('question_date')}")
            print(f"n_haystack_sessions: {len(x.get('haystack_sessions') or [])}")
            print(f"answer_session_ids: {x.get('answer_session_ids')}")
            break
        else:
            print(f"no item with question_type={args.sample!r}", file=sys.stderr)
            return 1

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
