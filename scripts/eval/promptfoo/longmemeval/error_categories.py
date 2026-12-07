"""Persist and merge LongMemEval error-category map.

Categories live in results root as error_categories.json (map: key → label).
Classifier must reuse an existing key when it fits; only then may it add a new key.
"""

from __future__ import annotations

import json
import re
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

SCHEMA_VERSION = 1
CATEGORIES_NAME = "error_categories.json"

# 与 doc/log/2026-12-06-longmemeval-core失败分桶.md 对齐的种子；跑分类前即可下拉。
SEED_CATEGORIES: dict[str, str] = {
    "extract_miss": "夹具缺少标准答案所需事实",
    "partial_facts": "夹具只有部分事实",
    "facts_in_store_but_refused": "事实在库仍拒答",
    "facts_in_store_but_wrong": "事实在库但答错",
    "other": "其他／未归入上列",
}

_KEY_RE = re.compile(r"^[a-z][a-z0-9_]{1,63}$")


def utc_now() -> str:
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def categories_path(results_root: Path) -> Path:
    return results_root / CATEGORIES_NAME


def normalize_key(raw: str) -> str:
    s = str(raw or "").strip().lower().replace("-", "_").replace(" ", "_")
    s = re.sub(r"[^a-z0-9_]+", "_", s)
    s = re.sub(r"_+", "_", s).strip("_")
    if not s:
        return "other"
    if s[0].isdigit():
        s = "c_" + s
    if not _KEY_RE.match(s):
        return "other"
    return s


def empty_store() -> dict[str, Any]:
    return {
        "schemaVersion": SCHEMA_VERSION,
        "updated_at": utc_now(),
        "categories": dict(SEED_CATEGORIES),
    }


def load_categories(path: Path, *, seed_if_missing: bool = True) -> dict[str, Any]:
    if path.is_file():
        data = json.loads(path.read_text(encoding="utf-8"))
        cats = data.get("categories")
        if isinstance(cats, dict):
            cleaned = {
                normalize_key(k): str(v).strip() or normalize_key(k)
                for k, v in cats.items()
                if str(k).strip()
            }
            if seed_if_missing:
                for k, label in SEED_CATEGORIES.items():
                    cleaned.setdefault(k, label)
            data["categories"] = cleaned
            data["schemaVersion"] = SCHEMA_VERSION
            return data
        if isinstance(cats, list):
            cleaned = {}
            for item in cats:
                if isinstance(item, dict) and item.get("key"):
                    cleaned[normalize_key(item["key"])] = str(
                        item.get("label") or item["key"]
                    ).strip()
            if seed_if_missing:
                for k, label in SEED_CATEGORIES.items():
                    cleaned.setdefault(k, label)
            return {
                "schemaVersion": SCHEMA_VERSION,
                "updated_at": data.get("updated_at") or utc_now(),
                "categories": cleaned,
            }
    store = empty_store()
    if seed_if_missing:
        path.parent.mkdir(parents=True, exist_ok=True)
        save_categories(path, store)
    return store


def save_categories(path: Path, store: dict[str, Any]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    out = {
        "schemaVersion": SCHEMA_VERSION,
        "updated_at": utc_now(),
        "categories": {
            normalize_key(k): str(v).strip() or normalize_key(k)
            for k, v in (store.get("categories") or {}).items()
            if str(k).strip()
        },
    }
    path.write_text(json.dumps(out, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    store.clear()
    store.update(out)


def merge_category(
    store: dict[str, Any],
    key: str,
    *,
    new_label: str | None = None,
) -> tuple[str, bool]:
    """Reuse existing key if present; otherwise add.

    Returns (canonical_key, added_new).
    """
    cats: dict[str, str] = store.setdefault("categories", {})
    canon = normalize_key(key)
    if canon in cats:
        return canon, False
    # 也容忍模型返回了 label 当 key、但 label 已在 values 里
    label_l = (new_label or "").strip()
    if label_l:
        for k, v in cats.items():
            if v == label_l:
                return k, False
    cats[canon] = label_l or SEED_CATEGORIES.get(canon) or canon
    store["updated_at"] = utc_now()
    return canon, True


def parse_classifier_json(text: str) -> dict[str, Any]:
    """Extract {"category","reason","new_label"?} from model text."""
    raw = (text or "").strip()
    if not raw:
        raise ValueError("empty classifier response")
    if raw.startswith("```"):
        raw = re.sub(r"^```(?:json)?\s*", "", raw)
        raw = re.sub(r"\s*```$", "", raw)
    # 找第一个 { … } 块
    start = raw.find("{")
    end = raw.rfind("}")
    if start < 0 or end <= start:
        raise ValueError(f"no JSON object in classifier response: {raw[:200]!r}")
    obj = json.loads(raw[start : end + 1])
    if not isinstance(obj, dict):
        raise ValueError("classifier JSON must be an object")
    cat = obj.get("category") or obj.get("error_category") or obj.get("key")
    reason = obj.get("reason") or obj.get("error_reason") or obj.get("explanation")
    if not cat:
        raise ValueError(f"missing category in {obj!r}")
    if reason is None or str(reason).strip() == "":
        raise ValueError(f"missing reason in {obj!r}")
    new_label = obj.get("new_label") or obj.get("new_category_label") or obj.get("label")
    return {
        "category": normalize_key(str(cat)),
        "reason": str(reason).strip(),
        "new_label": (str(new_label).strip() if new_label else None),
    }
