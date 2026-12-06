"""Offline checks for the copied LongMemEval judge templates."""

import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from judge import get_anscheck_prompt, label_yes


class JudgePromptTest(unittest.TestCase):
    def test_temporal_mentions_off_by_one(self):
        text = get_anscheck_prompt("temporal-reasoning", "Q?", "18", "19 days", False)
        self.assertIn("off-by-one", text)
        self.assertIn("Question: Q?", text)
        self.assertIn("Correct Answer: 18", text)
        self.assertIn("Model Response: 19 days", text)

    def test_preference_uses_rubric_label(self):
        text = get_anscheck_prompt("single-session-preference", "eat?", "likes spicy", "try mapo", False)
        self.assertIn("Rubric: likes spicy", text)
        self.assertNotIn("Correct Answer:", text)

    def test_abstention_ignores_task(self):
        text = get_anscheck_prompt("knowledge-update", "cat name?", "never said", "I don't know", True)
        self.assertIn("unanswerable", text)
        self.assertIn("Explanation: never said", text)

    def test_update_allows_old_plus_new(self):
        text = get_anscheck_prompt("knowledge-update", "job?", "bookstore", "used to bake, now bookstore", False)
        self.assertIn("previous information", text)

    def test_brief_suffix(self):
        text = get_anscheck_prompt("knowledge-update", "job?", "bookstore", "bookstore", False)
        self.assertTrue(text.endswith("\n简答"))

    def test_yes_rule(self):
        self.assertTrue(label_yes("Yes"))
        self.assertTrue(label_yes("yes."))
        self.assertFalse(label_yes("No"))
        # official rule: substring "yes", even inside a longer sentence
        self.assertTrue(label_yes("No, wait yes"))


if __name__ == "__main__":
    unittest.main()
