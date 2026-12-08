#!/usr/bin/env python3
"""M1 实采：对真 mem0（127.0.0.1:8930，mem0ai 2.2.1 self-hosted）打完整 battery，
把真实返回字节抄进 expected_mem0.json。易变值（uuid/时间戳/hash/浮点分）换成占位符，
raw 字节原样保留。"""
import json, re, sys, urllib.request, urllib.error, uuid

BASE = "http://127.0.0.1:8930"
UUID_RE = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
ISO_RE = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})?$")
HEX_RE = re.compile(r"^[0-9a-f]{32}$")

def placeholder(v, key=""):
    if isinstance(v, str):
        if UUID_RE.match(v): return "$uuid"
        if ISO_RE.match(v): return "$iso8601"
        if key == "hash" and HEX_RE.match(v): return "$hash"
        return v
    if isinstance(v, float): return "$float"
    if isinstance(v, list): return [placeholder(x, key) for x in v]
    if isinstance(v, dict): return {k: placeholder(x, k) for k, x in v.items()}
    return v

cases = []
def call(name, method, path, body=None):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(BASE + path, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    try:
        with urllib.request.urlopen(req) as r:
            status, raw = r.status, r.read().decode()
    except urllib.error.HTTPError as e:
        status, raw = e.code, e.read().decode()
    try:
        parsed = json.loads(raw)
    except Exception:
        parsed = None
    cases.append({
        "id": name, "method": method, "path": path,
        "request": body,
        "status": status,
        "body_raw": raw,
        "body_template": placeholder(parsed) if parsed is not None else raw,
    })
    print(f"{name}: {status}")
    return parsed

# 1 configure（含自动脱敏证据）
call("get-configure", "GET", "/configure")
call("get-configure-providers", "GET", "/configure/providers")

# 2 增：infer=false（确定性，不走 LLM）
add1 = call("post-memories-infer-false", "POST", "/memories", {
    "messages": [
        {"role": "user", "content": "I like hiking on weekends."},
        {"role": "assistant", "content": "Got it — noted."},
    ],
    "user_id": "u_cap", "infer": False,
})
mem_id = add1["results"][0]["id"] if add1 and add1.get("results") else None

# 3 增：infer=true（假 LLM 的确定性输出）
call("post-memories-infer-true", "POST", "/memories", {
    "messages": [{"role": "user", "content": "I play tennis on Sundays."}],
    "user_id": "u_cap", "infer": True,
})

# 4 错误：缺标识 / 缺 messages
call("post-memories-no-identifier", "POST", "/memories", {"messages": [{"role": "user", "content": "x"}]})
call("post-memories-no-messages", "POST", "/memories", {"user_id": "u_cap"})

# 5 列
call("get-memories-by-user", "GET", "/memories?user_id=u_cap")
call("get-memories-all", "GET", "/memories")
call("get-memories-topk", "GET", "/memories?user_id=u_cap&top_k=1")

# 6 单条 / 404
if mem_id:
    call("get-memory-by-id", "GET", f"/memories/{mem_id}")
call("get-memory-404", "GET", "/memories/00000000-0000-0000-0000-000000000000")

# 7 搜
call("post-search-filters", "POST", "/search", {"query": "hiking", "filters": {"user_id": "u_cap"}})
call("post-search-toplevel-userid", "POST", "/search", {"query": "hiking", "user_id": "u_cap"})
call("post-search-no-filters", "POST", "/search", {"query": "hiking"})

# 8 改（in-place 证据：同 id 再 GET）
if mem_id:
    call("put-memory", "PUT", f"/memories/{mem_id}", {"text": "I love hiking on Saturday mornings."})
    call("get-memory-after-put-same-id", "GET", f"/memories/{mem_id}")
    call("get-memory-history", "GET", f"/memories/{mem_id}/history")

# 9 删单条 + 删后再取
if mem_id:
    call("delete-memory", "DELETE", f"/memories/{mem_id}")
    call("get-memory-after-delete", "GET", f"/memories/{mem_id}")
    call("delete-memory-again", "DELETE", f"/memories/{mem_id}")

# 10 批量删（先给 u_cap2 播两条）
call("post-memories-seed-u2", "POST", "/memories", {
    "messages": [{"role": "user", "content": "Temp memory one."}], "user_id": "u_cap2", "infer": False,
})
call("delete-memories-by-user", "DELETE", "/memories?user_id=u_cap2")
call("delete-memories-no-filter", "DELETE", "/memories")

# 11 configure 写（真 mem0 接受密钥字段——这是我们偏差 3 的对照证据）
call("post-configure", "POST", "/configure", {"llm": {"provider": "openai", "config": {"model": "gpt-5-mini"}}})

# 12 reset
call("post-reset", "POST", "/reset")

out = {
    "provenance": {
        "captured_from": "mem0ai 2.2.1 self-hosted (ref-agent/mem0 server/, uvicorn)",
        "captured_at": "$date-of-capture",
        "auth": "AUTH_DISABLED=true（采集模式；tm 用平台 token，见施工包 §6.2 权限矩阵）",
        "llm_embedder": "flow_v2_fake_model.py（64 维确定性向量；infer=true 的 content 依赖假 LLM 输出，形状为准）",
        "placeholder_rules": {"$uuid": "UUID4", "$iso8601": "ISO 时间戳", "$hash": "32 位十六进制", "$float": "浮点分"},
    },
    "deviations_registered": [
        {"id": 7, "name": "PUT 之后的 id 语义",
         "mem0": "原地改：同 id 内容变新",
         "tm": "插新行（新 id）+ 旧行 superseded：旧 id 保留旧内容、新 id 是新内容；PUT 响应两边都是 {\"message\":\"Memory updated successfully!\"}（mem0 响应本就不含 id，字节可逐字一致）"},
    ],
    "cases": cases,
}
with open("/Users/yuweikang/dev/ykcode/learn/yk-tako-tm2/tmp/mem0cap/expected_mem0.json", "w") as f:
    json.dump(out, f, ensure_ascii=False, indent=2)
print(f"\n共 {len(cases)} 条采进 expected_mem0.json")
