#!/usr/bin/env python3
import tempfile
import unittest
from pathlib import Path

from error_categories import (
    SEED_CATEGORIES,
    load_categories,
    merge_category,
    normalize_key,
    parse_classifier_json,
    save_categories,
)


class ErrorCategoriesTest(unittest.TestCase):
    def test_normalize_key(self):
        self.assertEqual(normalize_key("Extract-Miss"), "extract_miss")
        self.assertEqual(normalize_key("  partial facts "), "partial_facts")
        self.assertEqual(normalize_key("9bad"), "c_9bad")

    def test_parse_plain_and_fenced(self):
        a = parse_classifier_json(
            '{"category":"extract_miss","reason":"夹具没有三月就诊","new_label":null}'
        )
        self.assertEqual(a["category"], "extract_miss")
        self.assertIn("三月", a["reason"])
        self.assertIsNone(a["new_label"])

        b = parse_classifier_json(
            "```json\n{\"category\":\"other\",\"reason\":\"杂\",\"new_label\":null}\n```"
        )
        self.assertEqual(b["category"], "other")

    def test_merge_reuses_existing(self):
        store = {"categories": dict(SEED_CATEGORIES)}
        key, added = merge_category(store, "extract_miss", new_label="应被忽略")
        self.assertEqual(key, "extract_miss")
        self.assertFalse(added)
        self.assertEqual(store["categories"]["extract_miss"], SEED_CATEGORIES["extract_miss"])

    def test_merge_adds_new(self):
        store = {"categories": dict(SEED_CATEGORIES)}
        key, added = merge_category(
            store, "timestamp_skew", new_label="事实时间与提问时间错位"
        )
        self.assertEqual(key, "timestamp_skew")
        self.assertTrue(added)
        self.assertEqual(store["categories"]["timestamp_skew"], "事实时间与提问时间错位")

    def test_load_save_roundtrip(self):
        with tempfile.TemporaryDirectory() as td:
            path = Path(td) / "error_categories.json"
            store = load_categories(path, seed_if_missing=True)
            self.assertIn("extract_miss", store["categories"])
            merge_category(store, "brand_new", new_label="新桶")
            save_categories(path, store)
            again = load_categories(path, seed_if_missing=False)
            self.assertEqual(again["categories"]["brand_new"], "新桶")


if __name__ == "__main__":
    unittest.main()
