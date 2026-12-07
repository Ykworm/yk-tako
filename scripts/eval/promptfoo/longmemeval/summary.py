"""Aggregate LongMemEval by_question results into dimension summaries."""

from __future__ import annotations

import json
from collections import defaultdict
from datetime import datetime, timezone
from pathlib import Path
from typing import Any


def label_of(row: dict[str, Any]) -> str:
    v = row.get("autoeval_label", row.get("label"))
    if v is True or v in ("pass", "yes", "PASS", "true", "True"):
        return "pass"
    if v is False or v in ("fail", "no", "FAIL", "false", "False"):
        return "fail"
    if isinstance(v, dict) and "label" in v:
        return label_of({"autoeval_label": v["label"]})
    return "unknown"


def abstention_of(row: dict[str, Any]) -> bool:
    if "abstention" in row:
        return bool(row["abstention"])
    return str(row.get("question_id") or "").endswith("_abs")


def bucket_stats(rows: list[dict[str, Any]]) -> dict[str, Any]:
    p = f = u = 0
    for row in rows:
        lab = label_of(row)
        if lab == "pass":
            p += 1
        elif lab == "fail":
            f += 1
        else:
            u += 1
    n = len(rows)
    judged = p + f
    return {
        "n": n,
        "pass": p,
        "fail": f,
        "unknown": u,
        "pass_rate": round(p / judged, 4) if judged else None,
        "judged": judged,
    }


def build_summary(
    rows: list[dict[str, Any]],
    *,
    golden: dict[str, Any] | None = None,
) -> dict[str, Any]:
    by_type: dict[str, list] = defaultdict(list)
    by_abs: dict[str, list] = defaultdict(list)
    by_tier: dict[str, list] = defaultdict(list)
    by_type_abs: dict[str, list] = defaultdict(list)
    by_error_cat: dict[str, list] = defaultdict(list)

    golden_by_id = {}
    if golden:
        for g in golden.get("questions") or []:
            golden_by_id[g["question_id"]] = g

    for row in rows:
        qid = str(row.get("question_id") or "")
        g = golden_by_id.get(qid) or {}
        typ = str(row.get("question_type") or g.get("question_type") or "unknown")
        tier = str(row.get("tier") or g.get("tier") or "unset")
        if "abstention" in row:
            abs_flag = bool(row["abstention"])
        elif "abstention" in g:
            abs_flag = bool(g["abstention"])
        else:
            abs_flag = qid.endswith("_abs")
        abs_key = "abstention" if abs_flag else "non_abstention"
        by_type[typ].append(row)
        by_abs[abs_key].append(row)
        by_tier[tier].append(row)
        by_type_abs[f"{typ}|{abs_key}"].append(row)
        err = str(row.get("error_category") or "").strip()
        if err:
            by_error_cat[err].append(row)
        elif label_of(row) == "fail":
            by_error_cat["__unset__"].append(row)

    def map_stats(groups: dict[str, list]) -> dict[str, Any]:
        return {k: bucket_stats(v) for k, v in sorted(groups.items())}

    expected = None
    missing = []
    extra = []
    if golden:
        expected_ids = {q["question_id"] for q in golden.get("questions") or []}
        got = {str(r.get("question_id")) for r in rows}
        missing = sorted(expected_ids - got)
        # extra only vs golden universe when comparing coverage
        extra = sorted(got - expected_ids)
        expected = {
            "total": golden.get("counts", {}).get("total", len(expected_ids)),
            "by_tier": golden.get("counts", {}).get("by_tier"),
            "by_type": golden.get("counts", {}).get("by_type"),
            "abstention": golden.get("counts", {}).get("abstention"),
            "have": len(got & expected_ids),
            "missing": len(missing),
            "extra": len(extra),
        }

    return {
        "schemaVersion": 1,
        "updated_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "overall": bucket_stats(rows),
        "by_question_type": map_stats(by_type),
        "by_abstention": map_stats(by_abs),
        "by_tier": map_stats(by_tier),
        "by_question_type_and_abstention": map_stats(by_type_abs),
        "by_error_category": map_stats(by_error_cat),
        "golden_coverage": expected,
        "missing_question_ids": missing[:200],
        "missing_truncated": max(0, len(missing) - 200),
        "note": "按题型／拒答／tier／错误类别看分；overall 只作合计，不作发布单一分数",
    }


def load_result_rows(by_question_dir: Path) -> list[dict[str, Any]]:
    rows = []
    if not by_question_dir.is_dir():
        return rows
    for path in sorted(by_question_dir.glob("*.json")):
        if path.name == "index.json":
            continue
        try:
            rows.append(json.loads(path.read_text(encoding="utf-8")))
        except (json.JSONDecodeError, OSError):
            continue
    return rows


def write_summary(
    results_root: Path,
    *,
    golden_path: Path | None = None,
) -> dict[str, Any]:
    by_q = results_root / "by_question"
    by_q.mkdir(parents=True, exist_ok=True)
    rows = load_result_rows(by_q)
    ids = sorted(str(r.get("question_id")) for r in rows if r.get("question_id"))
    (by_q / "index.json").write_text(
        json.dumps({"question_ids": ids}, ensure_ascii=False, indent=2) + "\n",
        encoding="utf-8",
    )

    golden = None
    if golden_path and golden_path.is_file():
        golden = json.loads(golden_path.read_text(encoding="utf-8"))

    summary = build_summary(rows, golden=golden)
    (results_root / "summary.json").write_text(
        json.dumps(summary, ensure_ascii=False, indent=2) + "\n",
        encoding="utf-8",
    )
    suite = results_root / "suite"
    suite.mkdir(parents=True, exist_ok=True)
    (suite / "latest.json").write_text(
        json.dumps(summary, ensure_ascii=False, indent=2) + "\n",
        encoding="utf-8",
    )
    return summary
