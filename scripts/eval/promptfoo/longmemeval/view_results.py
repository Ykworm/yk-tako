#!/usr/bin/env python3
"""Serve LongMemEval result viewer over HTTP (file:// cannot fetch JSON).

Rebuilds by_question/index.json, then serves tmp/longmemeval-results/ so the
viewer can load ./by_question/<qid>.json.

Usage (repo root or this directory):
  python3 scripts/eval/promptfoo/longmemeval/view_results.py
  # open http://127.0.0.1:8765/
"""

from __future__ import annotations

import argparse
import json
import shutil
import sys
from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[3]
DEFAULT_RESULTS = REPO / "tmp" / "longmemeval-results"
VIEWER_NAME = "results_viewer.html"


def rebuild_index(results_dir: Path) -> list[str]:
    qdir = results_dir / "by_question"
    qdir.mkdir(parents=True, exist_ok=True)
    ids = sorted(p.stem for p in qdir.glob("*.json") if p.name != "index.json")
    (qdir / "index.json").write_text(
        json.dumps({"question_ids": ids}, ensure_ascii=False, indent=2) + "\n",
        encoding="utf-8",
    )
    return ids


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument(
        "--results",
        type=Path,
        default=DEFAULT_RESULTS,
        help=f"results root (default: {DEFAULT_RESULTS})",
    )
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=8765)
    args = ap.parse_args()

    results_dir = args.results.resolve()
    results_dir.mkdir(parents=True, exist_ok=True)
    (results_dir / "by_question").mkdir(parents=True, exist_ok=True)

    viewer_src = HERE / VIEWER_NAME
    if not viewer_src.is_file():
        print(f"missing viewer: {viewer_src}", file=sys.stderr)
        return 1
    shutil.copy2(viewer_src, results_dir / "index.html")

    ids = rebuild_index(results_dir)
    print(f"results: {results_dir}")
    print(f"questions indexed: {len(ids)}")
    print(f"open http://{args.host}:{args.port}/")

    handler = partial(SimpleHTTPRequestHandler, directory=str(results_dir))
    with ThreadingHTTPServer((args.host, args.port), handler) as httpd:
        try:
            httpd.serve_forever()
        except KeyboardInterrupt:
            print("\nbye")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
