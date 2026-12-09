"""scripts/acceptance 的共享底座：HTTP 调用、.env 取密钥、psql 补丁、断言计数。

三个脚本（matrix.py / assert_contract.py / spotcheck.sh）共用这一份，
免得「三处各写一遍取密钥与拼 URL」——那种重复正是脚本烂掉的开始。

环境变量（全走变量，不再写死本机路径与端口）：
  TAKO_BASE    引擎地址，默认 http://127.0.0.1:8943
  TAKO_ENV    取模型密钥的 .env，默认 <仓库根>/yk-tako-eino/.env
  TAKO_MODEL  租户里配的模型 ref，默认 deepseek/deepseek-flash
  TAKO_PG_DSN 直连 PG 的 DSN（造「忙」闸要用；没给就跳过需要它的用例并明说）
  TAKO_PSQL   psql 可执行文件，默认 psql
  TAKO_WS_ROOT 引擎的 workspace 根（造项目目录里的文件要用），默认 <仓库根>/tmp/workspace-acc
"""
import json
import os
import re
import shutil
import subprocess
import sys
import urllib.error
import urllib.request
import uuid
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[2]
BASE = os.environ.get("TAKO_BASE", "http://127.0.0.1:8943").rstrip("/")
ENV_PATH = Path(os.environ.get("TAKO_ENV", REPO_ROOT / "yk-tako-eino" / ".env"))
MODEL = os.environ.get("TAKO_MODEL", "deepseek/deepseek-flash")
PG_DSN = os.environ.get("TAKO_PG_DSN", "")
PSQL = os.environ.get("TAKO_PSQL", "psql")
# 引擎的 workspace 根：项目目录在 <root>/tenants/<tid>/workspaces/<wid>/（scope.go）。
# 「往项目目录里造文件」这类步骤要用它——产出文件在文件系统上，SQL 造不出来。
WS_ROOT = Path(os.environ.get("TAKO_WS_ROOT", REPO_ROOT / "tmp" / "workspace-acc"))


def key_env_name(model=None):
    """TAKO_MODEL 厂商前缀 → key 变量名（doc/111 M6；与目录 apiKeyEnv 同步）。

    缺省 deepseek/deepseek-flash → DEEPSEEK_API_KEY（与参数化之前逐字节一致）。
    """
    vendor = (model or MODEL).split("/", 1)[0].strip().lower()
    if vendor == "deepseek":
        return "DEEPSEEK_API_KEY"
    if vendor.startswith("mimo"):
        return "MIMO_API_KEY"
    for prefix, name in (("zhipu-", "ZHIPU_API_KEY"),
                         ("opencode-", "OPENCODE_API_KEY"),
                         ("volcengine-", "VOLCES_API_KEY")):
        if vendor.startswith(prefix):
            return name
    return "DEEPSEEK_API_KEY"


def api_key():
    """从 .env 取模型密钥（按 TAKO_MODEL 厂商前缀取对应变量）。取不到就早点退出——跑一半才炸最浪费时间。"""
    try:
        text = ENV_PATH.read_text()
    except OSError:
        print(f"读不到 .env：{ENV_PATH}（用 TAKO_ENV 指定）", file=sys.stderr)
        sys.exit(2)
    name = key_env_name()
    m = re.search(rf'^{re.escape(name)}="?([^"\n]+)"?', text, re.M)
    if not m or not m.group(1).strip():
        print(f"{ENV_PATH} 里没有 {name}（TAKO_MODEL={MODEL} 需要它）", file=sys.stderr)
        sys.exit(2)
    return m.group(1).strip()


def env_file_value(key):
    """从 TAKO_ENV 指的 .env 读一个值（与引擎 godotenv 自读同源）；读不到返回 ""。"""
    try:
        text = ENV_PATH.read_text()
    except OSError:
        return ""
    m = re.search(rf'^{re.escape(key)}="?([^"\n]+)"?', text, re.M)
    return m.group(1).strip() if m else ""


def call(method, path, body=None, token=None, raw=False, headers=None, resp_headers=None):
    """打一次引擎。返回 (http 码, 解析后的 json | 原始字符串 | 原始 bytes)。

    headers：额外请求头（cookie 路径用例带 Cookie、Origin 校验用例带 Origin）。
    resp_headers：传 dict 时回填本次响应的全部头——Cookie 会话的 Set-Cookie 捕获用。
    """
    req = urllib.request.Request(BASE + path, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    for k, v in (headers or {}).items():
        req.add_header(k, v)
    data = json.dumps(body).encode() if body is not None else None
    try:
        with urllib.request.urlopen(req, data) as r:
            code, payload, hdrs = r.status, r.read(), r.headers
    except urllib.error.HTTPError as e:
        code, payload, hdrs = e.code, e.read(), e.headers
    if resp_headers is not None:
        resp_headers.clear()
        for k, v in hdrs.items():
            resp_headers[k] = v
    if raw:
        return code, payload
    try:
        return code, json.loads(payload)
    except Exception:
        return code, payload.decode("utf-8", "replace")


def call_upload(path, filename, content, token=None, field="file", fields=None):
    """打一次 multipart 上传（doc/52 C1 的技能包安装、D36 的工具上传）。

    与 call 的差别只在请求体：包体是**二进制**，不能走 json.dumps。
    手写 multipart 的边界串：标准库没有 client 侧的便捷封装，且这里只要一个文件字段，
    引第三方库不值当（验收脚本要能在裸机 python3 上跑）。
    fields 是额外的普通表单字段（工具上传要带 name，且 name 是用户给的而不是文件名）。
    """
    boundary = "----takoacc" + uuid.uuid4().hex
    parts = []
    for k, v in (fields or {}).items():
        parts.append(
            f"--{boundary}\r\n"
            f'Content-Disposition: form-data; name="{k}"\r\n\r\n'
            f"{v}\r\n"
        )
    parts.append(
        f"--{boundary}\r\n"
        f'Content-Disposition: form-data; name="{field}"; filename="{filename}"\r\n'
        f"Content-Type: application/octet-stream\r\n\r\n"
    )
    body = "".join(parts).encode() + content + f"\r\n--{boundary}--\r\n".encode()
    req = urllib.request.Request(BASE + path, method="POST", data=body)
    req.add_header("Content-Type", f"multipart/form-data; boundary={boundary}")
    if token:
        req.add_header("Authorization", "Bearer " + token)
    try:
        with urllib.request.urlopen(req) as r:
            code, payload = r.status, r.read()
    except urllib.error.HTTPError as e:
        code, payload = e.code, e.read()
    try:
        return code, json.loads(payload)
    except Exception:
        return code, payload.decode("utf-8", "replace")


def psql(sql):
    """直连 PG 跑一句 SQL。返回 (True, stdout) 或 (False, 原因)。

    psql 或 DSN 缺失时**不静默跳过**：调用方要把「为什么没跑」说清楚。
    """
    if not PG_DSN:
        return False, "没给 TAKO_PG_DSN（直连 PG 的 DSN）"
    try:
        r = subprocess.run([PSQL, PG_DSN, "-tAc", sql], capture_output=True, text=True, timeout=20)
    except FileNotFoundError:
        return False, f"找不到 {PSQL}（用 TAKO_PSQL 指定 psql 路径）"
    except subprocess.TimeoutExpired:
        return False, "psql 超时"
    if r.returncode != 0:
        return False, f"psql 失败：{(r.stderr or '').strip()[:200]}"
    return True, r.stdout.strip()


def sandbox_available():
    """这台机器能不能跑 bash（有能 apply 的 macOS sandbox-exec）。

    bash 的围栏只有 macOS 的 sandbox-exec；Linux 上引擎对 bash fail closed
    （doc/35 的 Linux 缺口）。要 bash 的用例在那种机器上**跳过并说明原因**，
    不假装跑过——判据与引擎侧同款：找得到 sandbox-exec 且它能 apply 一条 allow default 的 profile。
    """
    if not sys.platform.startswith("darwin"):
        return False
    path = shutil.which("sandbox-exec")
    if not path:
        return False
    try:
        r = subprocess.run([path, "-p", "(version 1)(allow default)", "/bin/echo", "ok"],
                           capture_output=True, text=True, timeout=10)
    except (OSError, subprocess.TimeoutExpired):
        return False
    return r.returncode == 0 and "ok" in (r.stdout or "")


def pick(obj, path):
    """按 'data.tenant.id' 取值；取不到返回 None。"""
    cur = obj
    for part in path.split("."):
        if isinstance(cur, dict):
            cur = cur.get(part)
        else:
            return None
        if cur is None:
            return None
    return cur


def match(expected, actual):
    """按期望比对实际。

    - '$any' 是通配：**单独当一个值**用（值会变但存在即可），也可放在 dict 里当整对象通配。
    - '$in' 是有限枚举：实际值必须等于列表中的一项，用于响应后被并发推进的合法状态。
    - dict：**子集**语义（只断期望里点名的键）；要连键集与键序一起断，用 expect.data_keys。
    - list：逐位比对，长度必须相同。
    """
    if expected == "$any":
        return True
    if isinstance(expected, dict) and "$any" in expected:
        return True
    if isinstance(expected, dict) and set(expected) == {"$in"}:
        choices = expected["$in"]
        return isinstance(choices, list) and any(match(choice, actual) for choice in choices)
    if isinstance(expected, dict):
        if not isinstance(actual, dict):
            return False
        return all(k in actual and match(v, actual[k]) for k, v in expected.items())
    if isinstance(expected, list):
        if not isinstance(actual, list) or len(expected) != len(actual):
            return False
        return all(match(e, a) for e, a in zip(expected, actual))
    return expected == actual


class Tally:
    """红绿计数。收尾用：FAIL > 0 → 退出码非零。"""

    def __init__(self):
        self.passed = 0
        self.failed = 0
        self.skipped = 0
        self.failures = []

    def ok(self, label):
        self.passed += 1
        print(f"  ✅ {label}")

    def no(self, label, detail=""):
        self.failed += 1
        self.failures.append(label)
        print(f"  ❌ {label}" + (f" —— {detail}" if detail else ""))

    def skip(self, label, why):
        self.skipped += 1
        print(f"  ⏭️  {label} —— 跳过：{why}")

    def summary(self):
        print()
        print(f"═══ PASS {self.passed} / FAIL {self.failed} / SKIP {self.skipped} ═══")
        for f in self.failures:
            print(f"  失败：{f}")
        return self.failed
