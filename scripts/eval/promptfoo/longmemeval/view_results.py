#!/usr/bin/env python3
"""Serve LongMemEval result viewer over HTTP (file:// cannot fetch JSON).

Rebuilds by_question/index.json + summary.json（含各题型／拒答／tier），
then serves tmp/longmemeval-results/ so the viewer can load them.

Extra paths（详情栏用）:
  GET /sessions/<qid>.json   ← oracle 里该题的 haystack_sessions 等
  GET /fixtures/<qid>/…      ← remember／batch 落盘的夹具（items.json 等）
  GET /handled.json          ← 人工「已处理」标记（qid → true）
  PUT /handled               ← body {"question_id","handled"} 写回 handled.json
    （与 by_question 分开，避免 run_eval 覆盖）

Usage (repo root or this directory):
  python3 scripts/eval/promptfoo/longmemeval/view_results.py
  # open http://127.0.0.1:8765/
"""

from __future__ import annotations

import argparse
import json
import shutil
import sys
import threading
from functools import partial
from http import HTTPStatus
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any
from urllib.parse import unquote, urlparse

from summary import write_summary

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[3]
DEFAULT_RESULTS = REPO / "tmp" / "longmemeval-results"
DEFAULT_GOLDEN = HERE / "golden_set.json"
DEFAULT_ORACLE = HERE / "data" / "longmemeval_oracle.json"
DEFAULT_FIXTURES = HERE / "fixtures"
VIEWER_NAME = "results_viewer.html"
HANDLED_NAME = "handled.json"

SESSION_FIELDS = (
    "question_id",
    "question_type",
    "question_date",
    "haystack_dates",
    "haystack_session_ids",
    "answer_session_ids",
    "haystack_sessions",
)


def load_oracle_index(path: Path) -> dict[str, dict[str, Any]]:
    if not path.is_file():
        return {}
    raw = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(raw, list):
        raise SystemExit(f"oracle must be a JSON array: {path}")
    out: dict[str, dict[str, Any]] = {}
    for row in raw:
        if isinstance(row, dict) and row.get("question_id"):
            out[str(row["question_id"])] = row
    return out


def session_payload(row: dict[str, Any]) -> dict[str, Any]:
    return {k: row.get(k) for k in SESSION_FIELDS}


def load_handled(path: Path) -> dict[str, bool]:
    if not path.is_file():
        return {}
    try:
        raw = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, json.JSONDecodeError):
        return {}
    if not isinstance(raw, dict):
        return {}
    out: dict[str, bool] = {}
    for k, v in raw.items():
        qid = str(k).strip()
        if not qid or qid.startswith("_"):
            continue
        out[qid] = bool(v)
    return out


def write_handled(path: Path, data: dict[str, bool]) -> None:
    # 只落 true；取消打钩 = 删键。排序方便 diff。
    cleaned = {k: True for k, v in sorted(data.items()) if v}
    path.parent.mkdir(parents=True, exist_ok=True)
    tmp = path.with_suffix(path.suffix + ".tmp")
    tmp.write_text(json.dumps(cleaned, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    tmp.replace(path)


class ViewerHandler(SimpleHTTPRequestHandler):
    """results 根目录 + /sessions/<qid>.json + /fixtures/<qid>/… + PUT /handled"""

    oracle_by_id: dict[str, dict[str, Any]] = {}
    fixtures_dir: Path = DEFAULT_FIXTURES
    results_dir: Path = DEFAULT_RESULTS
    handled_lock = threading.Lock()

    def __init__(self, *args: Any, directory: str | None = None, **kwargs: Any) -> None:
        super().__init__(*args, directory=directory, **kwargs)

    def log_message(self, fmt: str, *args: Any) -> None:
        # keep default; quieter than dumping every fixture byte
        sys.stderr.write("%s - %s\n" % (self.address_string(), fmt % args))

    def do_GET(self) -> None:  # noqa: N802
        parsed = urlparse(self.path)
        path = unquote(parsed.path or "/")

        if path.startswith("/sessions/") and path.endswith(".json"):
            qid = path[len("/sessions/") : -len(".json")]
            self._send_session(qid)
            return

        if path.startswith("/fixtures/"):
            rel = path[len("/fixtures/") :]
            self._send_fixture(rel)
            return

        super().do_GET()

    def do_PUT(self) -> None:  # noqa: N802
        parsed = urlparse(self.path)
        path = unquote(parsed.path or "/")
        if path.rstrip("/") == "/handled":
            self._put_handled()
            return
        self.send_error(HTTPStatus.NOT_FOUND, "not_found")

    def _put_handled(self) -> None:
        length = int(self.headers.get("Content-Length") or 0)
        if length <= 0 or length > 65536:
            self._send_json(HTTPStatus.BAD_REQUEST, {"error": "bad_body"})
            return
        try:
            payload = json.loads(self.rfile.read(length).decode("utf-8"))
        except (UnicodeDecodeError, json.JSONDecodeError):
            self._send_json(HTTPStatus.BAD_REQUEST, {"error": "bad_json"})
            return
        if not isinstance(payload, dict):
            self._send_json(HTTPStatus.BAD_REQUEST, {"error": "bad_json"})
            return
        qid = str(payload.get("question_id") or "").strip()
        if not qid or "/" in qid or ".." in qid:
            self._send_json(HTTPStatus.BAD_REQUEST, {"error": "bad_question_id"})
            return
        handled = bool(payload.get("handled"))
        path = self.results_dir / HANDLED_NAME
        with self.handled_lock:
            data = load_handled(path)
            if handled:
                data[qid] = True
            else:
                data.pop(qid, None)
            write_handled(path, data)
            saved = load_handled(path)
        self._send_json(
            HTTPStatus.OK,
            {"ok": True, "question_id": qid, "handled": bool(saved.get(qid)), "n": len(saved)},
        )

    def _send_json(self, code: int, body: Any) -> None:
        data = json.dumps(body, ensure_ascii=False, indent=2).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(data)

    def _send_session(self, qid: str) -> None:
        if not qid or "/" in qid or ".." in qid:
            self._send_json(HTTPStatus.BAD_REQUEST, {"error": "bad_question_id"})
            return
        row = self.oracle_by_id.get(qid)
        if row is None:
            self._send_json(
                HTTPStatus.NOT_FOUND,
                {"error": "session_not_found", "question_id": qid},
            )
            return
        self._send_json(HTTPStatus.OK, session_payload(row))

    def _send_fixture(self, rel: str) -> None:
        if not rel or rel.startswith("/") or ".." in Path(rel).parts:
            self.send_error(HTTPStatus.BAD_REQUEST, "bad_fixture_path")
            return
        target = (self.fixtures_dir / rel).resolve()
        try:
            target.relative_to(self.fixtures_dir.resolve())
        except ValueError:
            self.send_error(HTTPStatus.FORBIDDEN, "fixture_escape")
            return
        if not target.is_file():
            self.send_error(HTTPStatus.NOT_FOUND, "fixture_not_found")
            return
        data = target.read_bytes()
        ctype = "application/json; charset=utf-8" if target.suffix == ".json" else "application/octet-stream"
        self.send_response(HTTPStatus.OK)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(data)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(data)


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument(
        "--results",
        type=Path,
        default=DEFAULT_RESULTS,
        help=f"results root (default: {DEFAULT_RESULTS})",
    )
    ap.add_argument("--golden-set", type=Path, default=DEFAULT_GOLDEN)
    ap.add_argument("--oracle", type=Path, default=DEFAULT_ORACLE)
    ap.add_argument("--fixtures", type=Path, default=DEFAULT_FIXTURES)
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=8765)
    ap.add_argument(
        "--write-only",
        action="store_true",
        help="只重写 index／summary，不起 HTTP",
    )
    args = ap.parse_args()

    results_dir = args.results.resolve()
    results_dir.mkdir(parents=True, exist_ok=True)
    (results_dir / "by_question").mkdir(parents=True, exist_ok=True)
    handled_path = results_dir / HANDLED_NAME
    if not handled_path.is_file():
        write_handled(handled_path, {})

    viewer_src = HERE / VIEWER_NAME
    if not viewer_src.is_file():
        print(f"missing viewer: {viewer_src}", file=sys.stderr)
        return 1
    shutil.copy2(viewer_src, results_dir / "index.html")
    if args.golden_set.is_file():
        shutil.copy2(args.golden_set, results_dir / "golden_set.json")

    summary = write_summary(results_dir, golden_path=args.golden_set)
    overall = summary.get("overall") or {}
    print(f"results: {results_dir}")
    print(
        f"questions={overall.get('n', 0)} "
        f"PASS={overall.get('pass', 0)} FAIL={overall.get('fail', 0)} "
        f"未知={overall.get('unknown', 0)}"
    )
    for typ, st in (summary.get("by_question_type") or {}).items():
        rate = st.get("pass_rate")
        rate_s = f"{rate:.1%}" if rate is not None else "—"
        print(f"  {typ}: n={st['n']} pass_rate={rate_s}")
    cov = summary.get("golden_coverage")
    if cov:
        print(
            f"golden coverage: {cov.get('have')}/{cov.get('total')} "
            f"missing={cov.get('missing')}"
        )

    if args.write_only:
        print(f"wrote {results_dir / 'summary.json'}")
        return 0

    oracle_by_id = load_oracle_index(args.oracle.resolve())
    fixtures_dir = args.fixtures.resolve()
    print(f"oracle: {args.oracle} ({len(oracle_by_id)} questions)")
    print(f"fixtures: {fixtures_dir} (exists={fixtures_dir.is_dir()})")
    print(f"open http://{args.host}:{args.port}/")

    ViewerHandler.oracle_by_id = oracle_by_id
    ViewerHandler.fixtures_dir = fixtures_dir
    ViewerHandler.results_dir = results_dir
    print(f"handled: {handled_path} (n={len(load_handled(handled_path))})")
    handler = partial(ViewerHandler, directory=str(results_dir))
    with ThreadingHTTPServer((args.host, args.port), handler) as httpd:
        try:
            httpd.serve_forever()
        except KeyboardInterrupt:
            print("\nbye")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
