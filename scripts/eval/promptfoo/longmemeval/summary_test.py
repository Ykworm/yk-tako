#!/usr/bin/env python3
import unittest

from summary import build_summary, label_of


class SummaryTest(unittest.TestCase):
    def test_label_of(self):
        self.assertEqual(label_of({"autoeval_label": True}), "pass")
        self.assertEqual(label_of({"autoeval_label": False}), "fail")
        self.assertEqual(label_of({"autoeval_label": "yes"}), "pass")
        self.assertEqual(label_of({}), "unknown")

    def test_dimensions(self):
        rows = [
            {
                "question_id": "a",
                "question_type": "knowledge-update",
                "abstention": False,
                "tier": "core",
                "autoeval_label": True,
            },
            {
                "question_id": "b_abs",
                "question_type": "knowledge-update",
                "abstention": True,
                "tier": "core",
                "autoeval_label": False,
            },
            {
                "question_id": "c",
                "question_type": "multi-session",
                "tier": "core",
                "autoeval_label": True,
            },
        ]
        golden = {
            "counts": {"total": 4, "by_type": {}, "by_tier": {}, "abstention": 1},
            "questions": [
                {"question_id": "a", "question_type": "knowledge-update", "abstention": False, "tier": "core"},
                {"question_id": "b_abs", "question_type": "knowledge-update", "abstention": True, "tier": "core"},
                {"question_id": "c", "question_type": "multi-session", "abstention": False, "tier": "core"},
                {"question_id": "d", "question_type": "multi-session", "abstention": False, "tier": "core"},
            ],
        }
        s = build_summary(rows, golden=golden)
        self.assertEqual(s["overall"]["n"], 3)
        self.assertEqual(s["overall"]["pass"], 2)
        self.assertEqual(s["overall"]["fail"], 1)
        self.assertAlmostEqual(s["overall"]["pass_rate"], 2 / 3, places=4)
        self.assertEqual(s["by_question_type"]["knowledge-update"]["n"], 2)
        self.assertEqual(s["by_abstention"]["abstention"]["fail"], 1)
        self.assertEqual(s["golden_coverage"]["missing"], 1)
        self.assertEqual(s["missing_question_ids"], ["d"])


if __name__ == "__main__":
    unittest.main()
