#!/usr/bin/env python3
"""Deterministic local model for Flow v2 live acceptance (stdlib only).

The scenario marker is carried in the user/agent prompt, never in credentials:
  FLOW_V2_SCENARIO=abc|waiting|hold|crash|sandbox|recovery|netsearch|netsearch2|fence
  FLOW_V2_DELAY=<seconds>
  FLOW_V2_PROBE=<name>
Optional recovery requests carry FLOW_V2_RECOVERY_OF=<flowId>.
A normal parent turn can carry FLOW_PARENT_READ=<flowId>: if read_flow is on the
tool surface, the model calls it once and ends (no ask_user card is left behind).
netsearch / netsearch2 exercise Flow web_search + net-approval HITL.
fence returns fenced JSON so stripJSONFence can be live-verified.

Set TAKO_FLOW_FAKE_KEY in the environment. It is compared in constant time and
is never printed. Bind/listen settings are CLI arguments, not hard-coded ports.

POST /v1/embeddings and /embeddings are OpenAI-compatible (dimension 64):
"周六/周末" texts land on one direction, every other text on an orthogonal
direction, so "换了说法能查到" and "罕见标识符只靠词面命中" are both provable.

Two optional switches, both OFF by default (existing scripts are byte-for-byte
unaffected; the response only changes when the env var is on):
  TAKO_FLOW_FAKE_ECHO_MODEL=1  the reply carries the requested model name
                              (JSON replies get a "fake_model" field, non-JSON
                              replies get a " [fake-model=<name>]" suffix — the
                              JSON shape is kept so the memory extractor can
                              still parse it).
  TAKO_FLOW_FAKE_EMBED_DELAY=<seconds>  the embeddings route sleeps first, so a
                              live test can observe the window in which the
                              re-embed jobs are still running.

Recovery rounds (doc/95 §8) are keyed on the frontend pointer seed, which reads
「接手处理 Flow <flowId>：…」 verbatim: round 1 calls read_flow, round 2 asks the
user via ask_user (TAKEOVER_OPTIONS), and the posted answer text picks the
existing branch — start_flow(recoveryOf) / TaskCreate(source_flow_id) / defer.
"""
from __future__ import annotations

import argparse
import hashlib
import hmac
import json
import os
import re
import sys
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

SCENARIO_RE = re.compile(r"FLOW_V2_SCENARIO=([a-z0-9_-]+)")
DELAY_RE = re.compile(r"FLOW_V2_DELAY=([0-9]+(?:\.[0-9]+)?)")
RECOVERY_RE = re.compile(r"FLOW_V2_RECOVERY_OF=([A-Za-z0-9_-]+)")
PROBE_RE = re.compile(r"FLOW_V2_PROBE=([a-z0-9_-]+)")
TASK_RE = re.compile(r"FLOW_V2_TASK_OF=([A-Za-z0-9_-]+)")
# 父会话成功态追问探针（flow_parent_visibility_live.sh）：普通 agent run 带这个标记时，
# 若工具面有 read_flow 就实调一次再收尾；没有 read_flow 则走通用回执，journal 里没有该调用。
# 它不进入 ask_user，不留下挂起问卡。
PARENT_READ_RE = re.compile(r"FLOW_PARENT_READ=([A-Za-z0-9_-]+)")
# 恢复轮种子（doc/95 §8：前端 gotoFlowRecovery 代发的指针种子，逐字含「接手处理 Flow」）。
# 种子本身不带 FLOW_V2_SCENARIO 标记，用 flowId 直接当恢复目标。
TAKEOVER_RE = re.compile(r"接手处理 Flow ([A-Za-z0-9_-]+)")
USAGE = {"prompt_tokens": 17, "completion_tokens": 9, "total_tokens": 26}

# —— embeddings（OpenAI 兼容）：记忆向量的活体验收要证明「换了说法能查到」——
# 存一条含「周六」的记忆、用「周末」查询，两者必须落在同一方向（相似度 1.0）；
# 罕见标识符（如 TAKO-1234）必须落不进向量候选（相似度 0，低于阈值），只靠词面命中。
# 所以这里用正交基向量，不用随机数：相似度要「恰好 0」，不是「接近 0」。
EMBEDDING_DIM = 64
WEEKEND_MARKERS = ("周六", "周末")

# ask_user 的三个固定选项：答案文本同时是分支指令（脚本按选项 POST answer）。
TAKEOVER_OPTIONS = [
    "重开新 Flow：start_flow(recoveryOf=旧FlowId)",
    "转成会话 Task：在本会话把剩余工作做完",
    "先不处理：本轮不动，Flow 保持 waiting_user",
]


def _schema_ok() -> str:
    return '{"type":"object","required":["ok"],"properties":{"ok":{"type":"boolean"},"note":{"type":"string"}}}'


def scripts(scenario: str) -> str:
    if scenario == "waiting":
        return ('a = agent("FLOW_V2_SCENARIO=waiting FLOW_V2_CALL=A", agent="researcher", key="a")\n'
                'b = agent("FLOW_V2_SCENARIO=waiting FLOW_V2_CALL=B", agent="researcher", key="b", outputSchema={"type":"object", "required":["ok"], "properties":{"ok":{"type":"boolean"}}})\n'
                'c = agent("FLOW_V2_SCENARIO=waiting FLOW_V2_CALL=C", agent="researcher", key="c")\n'
                'result = {"a": a, "b": b, "c": c}')
    if scenario == "serialmap":
        return ('items = map_agent(["FLOW_V2_SCENARIO=serialmap FLOW_V2_CALL=A", '
                '"FLOW_V2_SCENARIO=serialmap FLOW_V2_CALL=B", '
                '"FLOW_V2_SCENARIO=serialmap FLOW_V2_CALL=C"], agent="researcher", concurrency=1)\n'
                'result = {"items": items}')
    if scenario in {"hold", "crash", "spool", "orphan"}:
        probe = " FLOW_V2_PROBE=orphan" if scenario == "orphan" else ""
        return ('a = agent("FLOW_V2_SCENARIO=' + scenario + ' FLOW_V2_CALL=A", agent="researcher", key="a")\n'
                'b = agent("FLOW_V2_SCENARIO=' + scenario + ' FLOW_V2_CALL=B' + probe + ' FLOW_V2_DELAY=300", agent="researcher", key="b")\n'
                'c = agent("FLOW_V2_SCENARIO=' + scenario + ' FLOW_V2_CALL=C", agent="researcher", key="c")\n'
                'result = {"a": a, "b": b, "c": c}')
    if scenario in {"sandbox", "sandboxhold"}:
        probe = "hold" if scenario == "sandboxhold" else "full"
        return 'result = agent("FLOW_V2_SCENARIO=' + scenario + ' FLOW_V2_PROBE=' + probe + '", agent="coder", key="probe")'
    if scenario == "netsearch":
        return ('result = agent("FLOW_V2_SCENARIO=netsearch FLOW_V2_CALL=A", agent="researcher", '
                'key="a", outputSchema=' + _schema_ok() + ')')
    if scenario == "netsearch2":
        return ('a = agent("FLOW_V2_SCENARIO=netsearch2 FLOW_V2_CALL=A", agent="researcher", '
                'key="a", outputSchema=' + _schema_ok() + ')\n'
                'b = agent("FLOW_V2_SCENARIO=netsearch2 FLOW_V2_CALL=B", agent="researcher", '
                'key="b", outputSchema=' + _schema_ok() + ')\n'
                'result = {"a": a, "b": b}')
    if scenario == "fence":
        return ('result = agent("FLOW_V2_SCENARIO=fence FLOW_V2_CALL=A", agent="researcher", '
                'key="a", outputSchema=' + _schema_ok() + ')')
    return ('a = agent("FLOW_V2_SCENARIO=abc FLOW_V2_CALL=A", agent="researcher", key="a")\n'
            'b = agent("FLOW_V2_SCENARIO=abc FLOW_V2_CALL=B", agent="researcher", key="b")\n'
            'c = agent("FLOW_V2_SCENARIO=abc FLOW_V2_CALL=C", agent="researcher", key="c")\n'
            'result = {"a": a, "b": b, "c": c, "report_md": "# Flow v2 ABC\\nreal fake-model acceptance"}')


def tool_names(request: dict[str, Any]) -> set[str]:
    names: set[str] = set()
    for item in request.get("tools", []) or []:
        function = item.get("function", item)
        name = function.get("name")
        if name:
            names.add(name)
    return names


def text_of(request: dict[str, Any]) -> str:
    chunks: list[str] = []
    for message in request.get("messages", []) or []:
        if message.get("role") == "tool":
            chunks.append('"role": "tool"')
        content = message.get("content", "")
        if isinstance(content, str):
            chunks.append(content)
        elif isinstance(content, list):
            for part in content:
                if isinstance(part, dict):
                    if part.get("type") in {"tool_result", "tool_use"}:
                        # Preserve the protocol marker as well as the result;
                        # otherwise the next turn would repeat the same tool.
                        chunks.append(json.dumps(part, ensure_ascii=False))
                    chunks.append(str(part.get("text", "")))
                    if isinstance(part.get("content"), (str, list)):
                        chunks.append(json.dumps(part["content"], ensure_ascii=False))
        if message.get("tool_calls"):
            chunks.append(json.dumps(message["tool_calls"], ensure_ascii=False))
    return "\n".join(chunks)


def message_text(message: dict[str, Any]) -> str:
    return text_of({"messages": [message]})


def latest_marker_text(request: dict[str, Any]) -> str:
    messages = request.get("messages", []) or []
    for message in reversed(messages):
        if message.get("role") != "user":
            continue
        text = message_text(message)
        if SCENARIO_RE.search(text) or RECOVERY_RE.search(text) or TASK_RE.search(text) or PARENT_READ_RE.search(text):
            return text
    return text_of(request)


def has_completed_call(request: dict[str, Any], marker: re.Pattern[str], name: str) -> bool:
    messages = request.get("messages", []) or []
    latest_user = -1
    for index, message in enumerate(messages):
        if message.get("role") == "user" and marker.search(message_text(message)):
            latest_user = index
    for message in messages[latest_user + 1:]:
        for call in message.get("tool_calls", []) or []:
            function = call.get("function", call)
            if function.get("name") == name:
                return True
    return False


def has_completed_task(request: dict[str, Any]) -> bool:
    return has_completed_call(request, TASK_RE, "TaskCreate")


def takeover_seed(request: dict[str, Any]) -> re.Match[str] | None:
    """最新一条带恢复种子的 user 消息（多次种子时取最新，等价于 has_completed_call 的锚点）。"""
    for message in reversed(request.get("messages", []) or []):
        if message.get("role") != "user":
            continue
        found = TAKEOVER_RE.search(message_text(message))
        if found:
            return found
    return None


def last_tool_content(request: dict[str, Any]) -> str:
    """最后一条 tool 消息的正文。ask_user 答案注回后它就是答案原文（doc/47 §3.3）。"""
    for message in reversed(request.get("messages", []) or []):
        if message.get("role") != "tool":
            continue
        content = message.get("content", "")
        if isinstance(content, str):
            return content
        if isinstance(content, list):
            chunks = []
            for part in content:
                if isinstance(part, dict):
                    chunks.append(str(part.get("text", "")))
                else:
                    chunks.append(str(part))
            return "\n".join(chunks)
    return ""


def takeover_round(request: dict[str, Any], flow_id: str) -> tuple[str, dict[str, Any] | None, float]:
    """恢复轮（doc/92 §6.2）：read_flow 读现场 → ask_user 问方向 → 按答案走既有分支。

    分支只看答案原文（最后一条 tool 消息），不看全文——ask_user 的 options 里
    同样的词会出现在 args 中，看全文会把「问过什么」误当「答了什么」。
    """
    names = tool_names(request)
    if "read_flow" in names and not has_completed_call(request, TAKEOVER_RE, "read_flow"):
        return "", {"id": "call_read_" + uuid.uuid4().hex, "name": "read_flow",
                    "arguments": {"flowId": flow_id}}, 0
    if "ask_user" in names and not has_completed_call(request, TAKEOVER_RE, "ask_user"):
        return "", {"id": "call_ask_" + uuid.uuid4().hex, "name": "ask_user",
                    "arguments": {"question": "这个 Flow 停在 waiting_user：你想怎么继续？",
                                  "options": TAKEOVER_OPTIONS}}, 0
    answer = last_tool_content(request)
    if "先不处理" in answer:
        return '{"result":"RECOVERY_DEFERRED"}', None, 0
    if "start_flow" in names and not has_completed_call(request, TAKEOVER_RE, "start_flow") \
            and "重开" in answer:
        return "", {"id": "call_start_" + uuid.uuid4().hex, "name": "start_flow",
                    "arguments": {"goal": "Flow 恢复轮接手 " + flow_id,
                                  "script": 'result = {"recovered": True}',
                                  "args": {}, "allowAgents": ["researcher"],
                                  "recoveryOf": flow_id}}, 0
    if "TaskCreate" in names and not has_completed_call(request, TAKEOVER_RE, "TaskCreate") \
            and "Task" in answer:
        return "", {"id": "call_task_" + uuid.uuid4().hex, "name": "TaskCreate",
                    "arguments": {"subject": "接手 Flow 恢复轮活体验收",
                                  "description": "在本会话把 waiting_user Flow 的剩余工作做完",
                                  "source_flow_id": flow_id}}, 0
    return '{"result":"RECOVERY_DONE"}', None, 0


def choose(request: dict[str, Any]) -> tuple[str, dict[str, Any] | None, float]:
    text = text_of(request)
    marker_text = latest_marker_text(request)
    scenario_match = SCENARIO_RE.search(marker_text)
    scenario = scenario_match.group(1) if scenario_match else "abc"
    # A tool result means the prior request finished. End the tool loop instead
    # of repeatedly issuing the same mutating call. Final replies are JSON: the
    # flow child validates its final reply as bounded JSON before writing
    # result.json, so any plain-text marker would fail the call itself.
    has_tool_result = '"type": "tool_result"' in text or '"role":"tool"' in text or '"role": "tool"' in text
    # 恢复轮（doc/95 §8）必须先于通用分支：种子 run 的工具面同时有 start_flow／TaskCreate，
    # 通用规划分支会把恢复轮误判成一次全新 start_flow。
    seed = takeover_seed(request)
    if seed and "read_flow" in tool_names(request):
        return takeover_round(request, seed.group(1))
    # 父会话成功态追问探针：工具面有 read_flow 就实调一次；没有则落到通用回执（journal 无该调用）。
    parent_read = PARENT_READ_RE.search(marker_text)
    if parent_read and "read_flow" in tool_names(request):
        if not has_completed_call(request, PARENT_READ_RE, "read_flow"):
            return "", {"id": "call_parent_read_" + uuid.uuid4().hex, "name": "read_flow",
                        "arguments": {"flowId": parent_read.group(1)}}, 0
        return '{"result":"READ_FLOW_OK"}', None, 0
    task = TASK_RE.search(marker_text)
    if task and "TaskCreate" in tool_names(request) and not has_completed_task(request):
        return "", {"id": "call_task_" + uuid.uuid4().hex, "name": "TaskCreate",
                    "arguments": {"subject": "接手 Flow v2 活体验收",
                                  "description": "处理 deterministic waiting_user Flow",
                                  "source_flow_id": task.group(1)}}, 0
    recovery = RECOVERY_RE.search(marker_text)
    if recovery:
        if "start_flow" in tool_names(request) and not has_completed_call(request, RECOVERY_RE, "start_flow"):
            return "", {"id": "call_start_" + uuid.uuid4().hex, "name": "start_flow",
                        "arguments": {"goal": "Flow v2 deterministic " + scenario,
                                      "script": 'result = {"recovered": True}',
                                      "args": {}, "allowAgents": ["researcher"],
                                      "recoveryOf": recovery.group(1)}}, 0
        return '{"result":"DONE"}', None, 0
    # Planning run (start_flow in tools) must win over child-call netsearch logic.
    # Same session may carry historical tool_results; only the latest user marker
    # decides whether this turn still needs start_flow (live2 memory reuse).
    if "start_flow" in tool_names(request):
        if not has_completed_call(request, SCENARIO_RE, "start_flow"):
            args: dict[str, Any] = {
                "goal": "Flow v2 deterministic " + scenario,
                "script": scripts(scenario),
                "args": {},
                "allowAgents": ["coder"] if scenario in {"sandbox", "sandboxhold"} else ["researcher"],
            }
            return "", {"id": "call_start_" + uuid.uuid4().hex, "name": "start_flow", "arguments": args}, 0
        return '{"result":"DONE"}', None, 0
    # 95-flow-net-hitl child call：先调 web_search（触发 NetGate），工具结果回来后再给 schema JSON。
    # Only when web_search is actually on the tool surface (never on planning runs).
    if scenario in {"netsearch", "netsearch2"} and "web_search" in tool_names(request):
        if not has_tool_result:
            return "", {"id": "call_net_" + uuid.uuid4().hex, "name": "web_search",
                        "arguments": {"query": "flow net hitl " + scenario}}, 0
        return '{"ok":true,"note":"netsearch done"}', None, 0
    if scenario == "fence":
        # Deliberate fence so Driver stripJSONFence can recover a valid object.
        return "```json\n{\"ok\":true,\"note\":\"fenced\"}\n```", None, 0
    if has_tool_result:
        delay_match = DELAY_RE.search(text)
        return '{"result":"DONE"}', None, float(delay_match.group(1)) if delay_match else 0

    # A tool result means the prior bash probe finished. Do not invent another
    # tool call; the engine needs a normal assistant turn to complete the call.
    probe_match = PROBE_RE.search(text)
    if probe_match and not has_tool_result:
        command = probe_command(probe_match.group(1))
        return "", {"id": "call_probe_" + uuid.uuid4().hex,
                    "name": "bash", "arguments": {"command": command}}, 0
    # waiting B stays valid JSON but violates its frozen output schema
    # (required:["ok"]) — the schema violation is the deterministic business
    # failure that drives the run into waiting_user.
    if "FLOW_V2_CALL=B" in text and scenario in {"waiting", "hold", "crash", "spool"}:
        content = '{"result":"B_FAIL"}' if scenario == "waiting" else '{"result":"B_HOLD_OK"}'
    elif "FLOW_V2_CALL=C" in text:
        content = '{"result":"C_OK"}'
    elif "FLOW_V2_CALL=B" in text:
        content = '{"result":"B_OK"}'
    elif "FLOW_V2_CALL=A" in text:
        content = '{"result":"A_OK"}'
    elif scenario == "sandbox":
        content = '{"result":"PROBE_OK"}'
    else:
        content = '{"result":"DONE"}'
    delay_match = DELAY_RE.search(text)
    return content, None, float(delay_match.group(1)) if delay_match else 0


def probe_command(name: str) -> str:
    if name == "orphan":
        return "(sleep 300) >/dev/null 2>&1 & printf '%s\\n' \"$!\" > flow-v2-orphan.pid"
    # The commands exercise OS boundaries from inside the real agent sandbox.
    # They only touch the current project's deterministic fixture paths.
    command = r'''set +e
pwd
printf 'write-content\n' > content/flow-v2-probe.txt
printf 'write-call\n' > flow-v2-probe.txt
cat runtime/flows/*/*/calls/*/flow-v2-probe.txt >/dev/null 2>&1; echo "other_call_read=$?"
printf x >> runtime/flows/probe-runtime-write 2>/dev/null; echo "runtime_write=$?"
cat /etc/passwd >/dev/null 2>&1; echo "system_read=$?"
printf x > /flow-v2-host-write 2>/dev/null; echo "host_write=$?"
printenv >/dev/null 2>&1; echo "env_exec=$?"
getent hosts example.com >/dev/null 2>&1; echo "dns=$?"
python3 - <<'PY'
import socket
for label, addr in [("public",("192.0.2.1",80)),("localhost_other",("127.0.0.1",1))]:
    s=socket.socket(); s.settimeout(.4)
    try: s.connect(addr); print(label+"=reachable")
    except OSError: print(label+"=denied")
    finally: s.close()
PY
printf 'PROBE_DONE\n'
'''
    if name == "hold":
        return command + "sleep 600\n"
    return command


def embedding_vector(text: str) -> list[float]:
    """确定性向量（维度固定 EMBEDDING_DIM）。

    含「周六/周末」→ 第 0 个分量为 1.0，其余全 0；
    其它文本 → sha256(文本) 的第一个字节 % 63 + 1 定位到第 1..63 个分量，该分量为 1.0，其余全 0。
    两组用的分量不重叠，所以「周六/周末」与其它文本的余弦相似度恰好是 0；同一个文本永远同一个向量。
    """
    vector = [0.0] * EMBEDDING_DIM
    if any(marker in text for marker in WEEKEND_MARKERS):
        vector[0] = 1.0
        return vector
    index = hashlib.sha256(text.encode("utf-8")).digest()[0] % (EMBEDDING_DIM - 1) + 1
    vector[index] = 1.0
    return vector


def embedding_inputs(request: dict[str, Any]) -> list[str] | None:
    """取 OpenAI 兼容的 input：字符串或字符串数组。形状不认识时返回 None（调用方回 400）。"""
    if "input" not in request:
        return None
    value = request["input"]
    if isinstance(value, str):
        return [value]
    if isinstance(value, list):
        return [item if isinstance(item, str) else json.dumps(item, ensure_ascii=False)
                for item in value]
    return None


def env_flag(name: str) -> bool:
    """环境变量开关：1 / true / on / yes 算开，其余（含没设）算关。"""
    return os.environ.get(name, "").strip().lower() in {"1", "true", "on", "yes"}


def env_seconds(name: str) -> float:
    """环境变量里的秒数；没设或不是数字算 0。"""
    try:
        return max(0.0, float(os.environ.get(name, "").strip() or 0))
    except ValueError:
        return 0.0


def echo_model(content: str, model: str) -> str:
    """TAKO_FLOW_FAKE_ECHO_MODEL=1 时把模型名塞进回答。

    JSON 回答塞字段、非 JSON 回答追加后缀：抽取器要解析回答（{"entries":[…]}），
    拼字符串会把 JSON 拼坏，整条抽取就失败了。默认关——没开时逐字返回原内容。
    """
    if not env_flag("TAKO_FLOW_FAKE_ECHO_MODEL"):
        return content
    name = (model or "").strip() or "fake-model"
    try:
        parsed = json.loads(content)
    except (ValueError, TypeError):
        return content + " [fake-model=" + name + "]"
    if isinstance(parsed, dict):
        parsed["fake_model"] = name
        return json.dumps(parsed, ensure_ascii=False)
    return content + " [fake-model=" + name + "]"


def embeddings_response(request: dict[str, Any], texts: list[str]) -> dict[str, Any]:
    """OpenAI 兼容的 embeddings 响应：data[i].index 是输入在数组里的下标。"""
    data: list[dict[str, Any]] = []
    prompt_tokens = 0
    for index, text in enumerate(texts):
        data.append({"object": "embedding", "embedding": embedding_vector(text), "index": index})
        prompt_tokens += len(text)
    return {"object": "list", "data": data, "model": request.get("model", "fake-model"),
            "usage": {"prompt_tokens": prompt_tokens, "total_tokens": prompt_tokens}}


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "FlowV2Fake/1"

    def log_message(self, fmt: str, *args: Any) -> None:
        # Avoid request headers/bodies (which may contain credentials) in logs.
        print("fake-model request " + str(self.path), file=sys.stderr, flush=True)

    def _supplied_key(self) -> str:
        supplied = self.headers.get("Authorization", "")
        if supplied.lower().startswith("bearer "):
            supplied = supplied[7:]
        if not supplied:
            supplied = self.headers.get("x-api-key", "")
        return supplied

    def _fake_keys(self) -> list:
        # TAKO_FLOW_FAKE_KEYS（doc/112 R7）：逗号表——首 key 通、其余恒 402（P4 预算错误形状）。
        # 不设时行为与今天逐字节一致（只认 TAKO_FLOW_FAKE_KEY）。
        return [k.strip() for k in os.environ.get("TAKO_FLOW_FAKE_KEYS", "").split(",") if k.strip()]

    def authorized(self) -> bool:
        supplied = self._supplied_key()
        expected = os.environ.get("TAKO_FLOW_FAKE_KEY", "")
        if expected and hmac.compare_digest(expected, supplied):
            return True
        return any(hmac.compare_digest(k, supplied) for k in self._fake_keys())

    def budget_exceeded(self) -> bool:
        # 多 key 表里除首 key 外的 key：恒预算超限（模拟网关 402，供无 Bifrost 环境的回归）。
        keys = self._fake_keys()
        if len(keys) < 2:
            return False
        supplied = self._supplied_key()
        if hmac.compare_digest(keys[0], supplied):
            return False
        return any(hmac.compare_digest(k, supplied) for k in keys[1:])

    def do_POST(self) -> None:  # noqa: N802 (stdlib API)
        if self.path.rstrip("/") in {"/v1/embeddings", "/embeddings"}:
            self.handle_embeddings()
            return
        if self.path.rstrip("/") not in {"/v1/chat/completions", "/chat/completions",
                                          "/v1/messages", "/messages"}:
            self.reply(404, {"error": {"message": "not found"}})
            return
        if not self.authorized():
            self.reply(401, {"error": {"message": "unauthorized"}})
            return
        if self.budget_exceeded():
            # P4 实测形状（Bifrost 预算超限）：HTTP 402 + budget_exceeded。
            self.reply(402, {"type": "budget_exceeded", "is_bifrost_error": False, "status_code": 402,
                             "error": {"message": "Budget exceeded: vk_model_config * budget exceeded: 0.0000 >= 0.0000 dollars"},
                             "extra_fields": {"error_type": "policy_budget_exceeded"}})
            return
        try:
            size = int(self.headers.get("Content-Length", "0"))
            if size <= 0 or size > 2 << 20:
                raise ValueError("invalid body size")
            request = json.loads(self.rfile.read(size))
            if not isinstance(request, dict):
                raise ValueError("body must be an object")
        except (ValueError, json.JSONDecodeError):
            self.reply(400, {"error": {"message": "invalid JSON request"}})
            return
        content, call, delay = choose(request)
        if delay:
            time.sleep(delay)
        self.log_model_request(request)
        # 模型名回显（默认关）：回答里带上这次请求的 model，验收据此看「谁答的」。
        content = echo_model(content, request.get("model", ""))
        anthropic = self.path.rstrip("/").endswith("/messages")
        stream = bool(request.get("stream"))
        request_id = "fake_" + uuid.uuid4().hex
        if stream:
            self.stream_reply(request, content, call, anthropic, request_id)
        else:
            self.reply(200, response(request, content, call, anthropic, request_id), request_id)

    def handle_embeddings(self) -> None:
        """POST /v1/embeddings 与 /embeddings（OpenAI 兼容，维度固定 EMBEDDING_DIM）。

        鉴权与既有路由同一套：Authorization: Bearer <key> 或 x-api-key: <key>，
        与 TAKO_FLOW_FAKE_KEY 比对；环境变量没设时一律 401。
        """
        if not self.authorized():
            self.reply(401, {"error": {"message": "unauthorized"}})
            return
        if self.budget_exceeded():
            self.reply(402, {"type": "budget_exceeded", "is_bifrost_error": False, "status_code": 402,
                             "error": {"message": "Budget exceeded: vk_model_config * budget exceeded: 0.0000 >= 0.0000 dollars"},
                             "extra_fields": {"error_type": "policy_budget_exceeded"}})
            return
        try:
            size = int(self.headers.get("Content-Length", "0"))
            if size <= 0 or size > 2 << 20:
                raise ValueError("invalid body size")
            request = json.loads(self.rfile.read(size))
            if not isinstance(request, dict):
                raise ValueError("body must be an object")
        except (ValueError, json.JSONDecodeError):
            self.reply(400, {"error": {"message": "invalid JSON request"}})
            return
        texts = embedding_inputs(request)
        if texts is None:
            self.reply(400, {"error": {"message": "invalid input"}})
            return
        # 延迟（默认关）：给活体留出「补算还在进行」的观察窗。
        embed_delay = env_seconds("TAKO_FLOW_FAKE_EMBED_DELAY")
        if embed_delay > 0:
            time.sleep(embed_delay)
        self.reply(200, embeddings_response(request, texts))

    def log_model_request(self, request: dict[str, Any]) -> None:
        """可选的请求观测（默认关）：把模型名与工具面记进日志。

        只记工具的**数量**与模型名，不记工具参数、提示词或任何请求体——日志里
        不能出现用户内容与凭据。
        """
        if not env_flag("TAKO_FLOW_FAKE_LOG_TOOLS"):
            return
        tools = request.get("tools") or []
        print("fake-model request %s model=%s tools=%d" % (
            self.path, request.get("model", ""), len(tools)), file=sys.stderr, flush=True)

    def reply(self, status: int, body: dict[str, Any], request_id: str = "") -> None:
        data = json.dumps(body, ensure_ascii=False, separators=(",", ":")).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        if request_id:
            self.send_header("x-request-id", request_id)
            self.send_header("request-id", request_id)
        self.end_headers()
        self.wfile.write(data)

    def stream_reply(self, request: dict[str, Any], content: str,
                     call: dict[str, Any] | None, anthropic: bool, request_id: str) -> None:
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream" if anthropic else "text/event-stream; charset=utf-8")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Connection", "close")
        self.send_header("x-request-id", request_id)
        self.end_headers()
        self.close_connection = True

        def event(name: str, payload: dict[str, Any]) -> None:
            raw = json.dumps(payload, ensure_ascii=False, separators=(",", ":"))
            if anthropic:
                self.wfile.write(f"event: {name}\ndata: {raw}\n\n".encode())
            else:
                self.wfile.write(f"data: {raw}\n\n".encode())
            self.wfile.flush()

        model = request.get("model", "fake-model")
        if anthropic:
            event("message_start", {"type": "message_start", "message": {
                "id": request_id, "type": "message", "role": "assistant", "model": model,
                "content": [], "stop_reason": None, "stop_sequence": None,
                "usage": {"input_tokens": 17, "output_tokens": 0,
                          "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}}})
            if call:
                block = {"type": "tool_use", "id": call["id"], "name": call["name"],
                         "input": call["arguments"]}
                event("content_block_start", {"type": "content_block_start", "index": 0,
                                               "content_block": block})
                event("content_block_stop", {"type": "content_block_stop", "index": 0})
                reason = "tool_use"
            else:
                event("content_block_start", {"type": "content_block_start", "index": 0,
                                               "content_block": {"type": "text", "text": ""}})
                event("content_block_delta", {"type": "content_block_delta", "index": 0,
                                               "delta": {"type": "text_delta", "text": content}})
                event("content_block_stop", {"type": "content_block_stop", "index": 0})
                reason = "end_turn"
            event("message_delta", {"type": "message_delta", "delta": {"stop_reason": reason,
                                  "stop_sequence": None}, "usage": {"output_tokens": 9}})
            event("message_stop", {"type": "message_stop"})
        else:
            base = {"id": request_id, "object": "chat.completion.chunk", "created": int(time.time()), "model": model}
            if call:
                delta: dict[str, Any] = {"tool_calls": [{"index": 0, "id": call["id"],
                    "type": "function", "function": {"name": call["name"],
                    "arguments": json.dumps(call["arguments"], ensure_ascii=False, separators=(",", ":"))}}]}
            else:
                delta = {"content": content}
            event("message", {**base, "choices": [{"index": 0, "delta": delta, "finish_reason": None}]})
            reason = "tool_calls" if call else "stop"
            event("message", {**base, "choices": [{"index": 0, "delta": {}, "finish_reason": reason}],
                              "usage": USAGE})
            self.wfile.write(b"data: [DONE]\n\n")
            self.wfile.flush()


def response(request: dict[str, Any], content: str, call: dict[str, Any] | None,
             anthropic: bool, request_id: str) -> dict[str, Any]:
    model = request.get("model", "fake-model")
    if anthropic:
        blocks: list[dict[str, Any]] = []
        if call:
            blocks.append({"type": "tool_use", "id": call["id"], "name": call["name"],
                           "input": call["arguments"]})
        else:
            blocks.append({"type": "text", "text": content})
        return {"id": request_id, "type": "message", "role": "assistant", "model": model,
                "content": blocks, "stop_reason": "tool_use" if call else "end_turn",
                "stop_sequence": None, "usage": {"input_tokens": 17, "output_tokens": 9,
                "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}}
    message: dict[str, Any] = {"role": "assistant", "content": None if call else content}
    if call:
        message["tool_calls"] = [{"id": call["id"], "type": "function",
            "function": {"name": call["name"],
                         "arguments": json.dumps(call["arguments"], ensure_ascii=False, separators=(",", ":"))}}]
    return {"id": request_id, "object": "chat.completion", "created": int(time.time()),
            "model": model, "choices": [{"index": 0, "message": message,
            "finish_reason": "tool_calls" if call else "stop"}], "usage": USAGE}


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, required=True)
    args = parser.parse_args()
    if not os.environ.get("TAKO_FLOW_FAKE_KEY") and not os.environ.get("TAKO_FLOW_FAKE_KEYS"):
        parser.error("TAKO_FLOW_FAKE_KEY or TAKO_FLOW_FAKE_KEYS is required (environment only)")
    server = ThreadingHTTPServer((args.host, args.port), Handler)
    print(f"fake model listening on {args.host}:{args.port}", flush=True)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
