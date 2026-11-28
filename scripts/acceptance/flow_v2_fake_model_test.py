#!/usr/bin/env python3
import json
import unittest

from flow_v2_fake_model import choose


def tool_call(name, arguments=None):
    return {"id": "call_" + name, "type": "function", "function": {
        "name": name, "arguments": json.dumps(arguments or {})}}


class FlowV2FakeModelTests(unittest.TestCase):
    def test_recovery_ignores_historical_tool_results(self):
        request = {
            "tools": [{"function": {"name": "start_flow"}}],
            "messages": [
                {"role": "user", "content": "FLOW_V2_SCENARIO=waiting"},
                {"role": "assistant", "content": None, "tool_calls": [tool_call("start_flow")]},
                {"role": "tool", "content": '{"flowId":"fl_old"}'},
                {"role": "user", "content": "FLOW_V2_SCENARIO=recovery FLOW_V2_RECOVERY_OF=fl_old"},
            ],
        }
        content, call, _ = choose(request)
        self.assertEqual(content, "")
        self.assertEqual(call["name"], "start_flow")
        self.assertEqual(call["arguments"]["recoveryOf"], "fl_old")
        self.assertEqual(call["arguments"]["goal"], "Flow v2 deterministic recovery")

    def test_recovery_tool_call_is_not_repeated(self):
        request = {
            "tools": [{"function": {"name": "start_flow"}}],
            "messages": [
                {"role": "user", "content": "FLOW_V2_SCENARIO=recovery FLOW_V2_RECOVERY_OF=fl_old"},
                {"role": "assistant", "content": None, "tool_calls": [tool_call("start_flow", {"recoveryOf": "fl_old"})]},
            ],
        }
        content, call, _ = choose(request)
        self.assertEqual(content, '{"result":"DONE"}')
        self.assertIsNone(call)

    def test_task_ignores_historical_tool_results(self):
        request = {
            "tools": [{"function": {"name": "TaskCreate"}}],
            "messages": [
                {"role": "user", "content": "FLOW_V2_SCENARIO=waiting"},
                {"role": "assistant", "content": None, "tool_calls": [tool_call("start_flow")]},
                {"role": "tool", "content": '{"flowId":"fl_old"}'},
                {"role": "user", "content": "FLOW_V2_TASK_OF=fl_old"},
            ],
        }
        _, call, _ = choose(request)
        self.assertEqual(call["name"], "TaskCreate")
        self.assertEqual(call["arguments"]["source_flow_id"], "fl_old")

    def test_serial_map_script_keeps_all_items(self):
        request = {"tools": [{"function": {"name": "start_flow"}}],
                   "messages": [{"role": "user", "content": "FLOW_V2_SCENARIO=serialmap"}]}
        _, call, _ = choose(request)
        self.assertEqual(call["arguments"]["script"].count("FLOW_V2_CALL="), 3)
        self.assertIn("concurrency=1", call["arguments"]["script"])

    # —— 恢复轮（doc/95 §8）：种子 → read_flow → ask_user → 按答案分支 ——

    TAKEOVER_TOOLS = [{"function": {"name": n}} for n in ("start_flow", "read_flow", "ask_user", "TaskCreate")]
    SEED = "接手处理 Flow fl_takeover1：它已停在 waiting_user。请先 read_flow 读现场，再向我解释问题，并用 ask_user 问下一步（给选项，我也可以自己写）。"

    def test_takeover_first_round_reads_flow(self):
        request = {"tools": self.TAKEOVER_TOOLS, "messages": [{"role": "user", "content": self.SEED}]}
        content, call, _ = choose(request)
        self.assertEqual(content, "")
        self.assertEqual(call["name"], "read_flow")
        self.assertEqual(call["arguments"]["flowId"], "fl_takeover1")

    def test_takeover_second_round_asks_user(self):
        request = {"tools": self.TAKEOVER_TOOLS, "messages": [
            {"role": "user", "content": self.SEED},
            {"role": "assistant", "content": None, "tool_calls": [tool_call("read_flow", {"flowId": "fl_takeover1"})]},
            {"role": "tool", "content": "状态 waiting_user；调用 b 输出违反 schema。"},
        ]}
        content, call, _ = choose(request)
        self.assertEqual(content, "")
        self.assertEqual(call["name"], "ask_user")
        self.assertLessEqual(len(call["arguments"]["options"]), 4)
        self.assertGreaterEqual(len(call["arguments"]["options"]), 2)

    def test_takeover_restart_answer_calls_start_flow(self):
        request = {"tools": self.TAKEOVER_TOOLS, "messages": [
            {"role": "user", "content": self.SEED},
            {"role": "assistant", "content": None, "tool_calls": [tool_call("read_flow", {"flowId": "fl_takeover1"})]},
            {"role": "tool", "content": "状态 waiting_user。"},
            {"role": "assistant", "content": None, "tool_calls": [tool_call("ask_user", {"question": "怎么继续？"})]},
            {"role": "tool", "content": "重开新 Flow：start_flow(recoveryOf=旧FlowId)\n补充：复用旧 result.md 的产物。"},
        ]}
        content, call, _ = choose(request)
        self.assertEqual(content, "")
        self.assertEqual(call["name"], "start_flow")
        self.assertEqual(call["arguments"]["recoveryOf"], "fl_takeover1")

    def test_takeover_task_answer_calls_task_create(self):
        request = {"tools": self.TAKEOVER_TOOLS, "messages": [
            {"role": "user", "content": self.SEED},
            {"role": "assistant", "content": None, "tool_calls": [tool_call("read_flow", {"flowId": "fl_takeover1"})]},
            {"role": "tool", "content": "状态 waiting_user。"},
            {"role": "assistant", "content": None, "tool_calls": [tool_call("ask_user", {"question": "怎么继续？"})]},
            {"role": "tool", "content": "转成会话 Task：在本会话把剩余工作做完"},
        ]}
        content, call, _ = choose(request)
        self.assertEqual(content, "")
        self.assertEqual(call["name"], "TaskCreate")
        self.assertEqual(call["arguments"]["source_flow_id"], "fl_takeover1")

    def test_takeover_defer_answer_ends_round_without_tools(self):
        request = {"tools": self.TAKEOVER_TOOLS, "messages": [
            {"role": "user", "content": self.SEED},
            {"role": "assistant", "content": None, "tool_calls": [tool_call("read_flow", {"flowId": "fl_takeover1"})]},
            {"role": "tool", "content": "状态 waiting_user。"},
            {"role": "assistant", "content": None, "tool_calls": [tool_call("ask_user", {"question": "怎么继续？"})]},
            {"role": "tool", "content": "先不处理：本轮不动，Flow 保持 waiting_user"},
        ]}
        content, call, _ = choose(request)
        self.assertEqual(content, '{"result":"RECOVERY_DEFERRED"}')
        self.assertIsNone(call)

    def test_takeover_options_words_do_not_leak_into_branch(self):
        # ask_user 的 options 里的词不能被当成答案：答案还没回来（tool 结果是 read_flow 的）时
        # 只会先问 ask_user，不会直接开分支。
        request = {"tools": self.TAKEOVER_TOOLS, "messages": [
            {"role": "user", "content": self.SEED},
            {"role": "assistant", "content": None, "tool_calls": [tool_call("read_flow", {"flowId": "fl_takeover1"})]},
            {"role": "tool", "content": "状态 waiting_user。"},
        ]}
        _, call, _ = choose(request)
        self.assertEqual(call["name"], "ask_user")


if __name__ == "__main__":
    unittest.main()
