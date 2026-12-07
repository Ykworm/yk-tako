#!/usr/bin/env python3
"""One LongMemEval question through tako, then the official judge prompt.

运行阶段（main 里按同名注释分段）：
  0 解析参数 / 读题 / 读配置
  1 dry-run 短路（可选）：只打印终问文案 + Judge 提示，不打引擎、不打 Judge
  2 登录 tako（Tako.__init__：有 token 用 token，否则 login）
  3 clear：清空该 workspace 的记忆
  4 ingest 灌历史：有夹具且未 --refresh-fixture → batch（HTTP 未施工）；否则 remember
  5 终问：POST /api/runs，等 frames 得到 hypothesis
  6 Judge（可选，--skip-judge 跳过）：官方 anscheck 提示 → 调 Judge LLM → yes/no
  7 落盘：tmp/longmemeval-results/by_question/<qid>.json

Usage:
  python3 scripts/eval/promptfoo/longmemeval/run_eval.py --qid gpt4_2655b836
  python3 scripts/eval/promptfoo/longmemeval/run_eval.py --qid gpt4_2655b836 --dry-run
"""

from __future__ import annotations

import argparse
import json
import re
import sys
import time
import urllib.error
import urllib.request
import uuid
from datetime import datetime, timezone
from pathlib import Path

HERE = Path(__file__).resolve().parent
if str(HERE) not in sys.path:
    sys.path.insert(0, str(HERE))

from judge import call_judge, get_anscheck_prompt, label_yes
from summary import write_summary

REPO = HERE.parents[3]
DEFAULT_DATA = HERE / "data" / "longmemeval_oracle.json"
DEFAULT_SETTINGS = HERE / "eval.settings.json"
DEFAULT_RESULTS_ROOT = REPO / "tmp" / "longmemeval-results"
DEFAULT_RESULTS = DEFAULT_RESULTS_ROOT / "by_question"
DEFAULT_FIXTURES = HERE / "fixtures"
DEFAULT_GOLDEN = HERE / "golden_set.json"

# 可重试的业务码／HTTP：鉴权失效、租户闸、模型暂不可用、配额超额
RETRY_HTTP = {408, 425, 429, 500, 502, 503, 504}
RETRY_CODES = {111102, 111105, 111408, 113001}
QUOTA_HINTS = ("超额", "配额", "余额", "quota", "rate limit", "too many requests", "429")


def load_json(path: Path):
    return json.loads(path.read_text(encoding="utf-8"))


def save_settings(path: Path | None, settings: dict) -> None:
    """把刷新后的 token／refreshToken 写回 settings，方便停了再续跑。"""
    if path is None or not settings:
        return
    try:
        path.write_text(json.dumps(settings, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    except OSError as exc:
        print(f"warn: 无法写回 settings {path}: {exc}", file=sys.stderr)


def result_is_done(path: Path) -> bool:
    """已有完整结果则续跑时可跳过：有 hypothesis，且未标 incomplete。"""
    if not path.is_file():
        return False
    try:
        row = load_json(path)
    except (json.JSONDecodeError, OSError):
        return False
    if row.get("incomplete"):
        return False
    hyp = str(row.get("hypothesis") or "").strip()
    if not hyp:
        return False
    # Judge 失败留了 JUDGE_ERROR 也算「这题已跑过答句」；要重判另加 --rerun-judge
    return True


def looks_like_quota(exc: BaseException) -> bool:
    msg = str(exc).lower()
    return any(h.lower() in msg for h in QUOTA_HINTS) or "113001" in msg


def retry_sleep(attempt: int, *, quota: bool = False) -> None:
    # 配额多等一会；普通瞬时错误指数退避，封顶 120s
    if quota:
        delay = min(300, 30 * (attempt + 1))
    else:
        delay = min(120, 2 ** attempt)
    print(f"  retry sleep {delay}s (attempt {attempt + 1})", flush=True)
    time.sleep(delay)


def parse_lme_date(raw: str) -> datetime:
    """'2023/04/10 (Mon) 17:50' → aware UTC datetime."""
    m = re.match(r"(\d{4}/\d{2}/\d{2}).*?(\d{2}:\d{2})", raw or "")
    if not m:
        raise ValueError(f"bad date: {raw!r}")
    return datetime.strptime(m.group(1) + " " + m.group(2), "%Y/%m/%d %H:%M").replace(tzinfo=timezone.utc)


def pair_turns(session: list[dict]) -> list[list[dict]]:
    """阶段 4 remember：一场会话切成 [user, assistant] 对，供 /api/memory/remember。"""
    cleaned = [
        {"role": t.get("role") or "user", "content": t.get("content") or ""}
        for t in session
        if str(t.get("content") or "").strip()
    ]
    return [cleaned[i : i + 2] for i in range(0, len(cleaned), 2)]


class Tako:
    """tako HTTP 客户端。阶段 2 登录；阶段 3–5 用 clear / remember / ask。"""

    def __init__(self, settings: dict, settings_path: Path | None = None, max_retries: int = 8):
        # 阶段 2：连接配置 + 鉴权（token / refreshToken / login 三选一）
        self.base = str(settings["baseUrl"]).rstrip("/")
        self.workspace = str(settings.get("workspaceId") or "")
        self.token = str(settings.get("token") or "")
        self.refresh_token = str(settings.get("refreshToken") or "")
        self._settings = settings
        self._settings_path = settings_path
        self._max_retries = max_retries
        login = settings.get("login") or {}
        self._email = str(login.get("email") or "")
        self._password = str(login.get("password") or "")
        if not self.token:
            if self.refresh_token:
                self.ensure_token()
            else:
                self.token = self.login(self._email, self._password)

    def _persist(self) -> None:
        self._settings["token"] = self.token
        if self.refresh_token:
            self._settings["refreshToken"] = self.refresh_token
        save_settings(self._settings_path, self._settings)

    def login(self, email: str, password: str) -> str:
        if not email or not password:
            raise RuntimeError("eval.settings.json 里填 token／refreshToken，或填 login.email / login.password")
        # 登录契约：identifier（邮箱或用户名）+ password；旧字段 email 已废。
        data = self._request_once(
            "POST",
            "/api/auth/login",
            {"identifier": email, "password": password},
            auth=False,
        )
        token = (data or {}).get("accessToken") or ""
        if not token:
            raise RuntimeError("登录成功但没有 accessToken")
        self.token = token
        if data.get("refreshToken"):
            self.refresh_token = str(data["refreshToken"])
        self._persist()
        return token

    def ensure_token(self) -> None:
        if self.refresh_token:
            try:
                data = self._request_once(
                    "POST", "/api/auth/refresh", {"refreshToken": self.refresh_token}, auth=False
                )
                token = (data or {}).get("accessToken") or ""
                if not token:
                    raise RuntimeError("refresh 成功但没有 accessToken")
                self.token = token
                if data.get("refreshToken"):
                    self.refresh_token = str(data["refreshToken"])
                self._persist()
                return
            except Exception as exc:
                print(f"  refresh failed: {exc}; try login…", flush=True)
        if self._email and self._password:
            self.login(self._email, self._password)
            return
        raise RuntimeError("access token 失效，且 refresh／login 都不可用——更新 eval.settings.json 后再 --resume")

    def _request_once(self, method: str, path: str, body: dict | None = None, auth: bool = True) -> dict:
        raw = None if body is None else json.dumps(body).encode()
        headers = {}
        if raw is not None:
            headers["Content-Type"] = "application/json"
        if auth:
            headers["Authorization"] = f"Bearer {self.token}"
        req = urllib.request.Request(self.base + path, data=raw, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=180) as resp:
                payload = json.loads(resp.read().decode() or "null")
        except urllib.error.HTTPError as exc:
            detail = exc.read().decode(errors="replace")[:500]
            err = RuntimeError(f"{method} {path} HTTP {exc.code}: {detail}")
            err.http_code = exc.code  # type: ignore[attr-defined]
            err.detail = detail  # type: ignore[attr-defined]
            # 信封业务码在 body 里（例 111408）；不解析则重试表接不住
            try:
                body = json.loads(detail) if detail else {}
            except json.JSONDecodeError:
                body = {}
            if isinstance(body, dict) and body.get("code") not in (0, None):
                err.biz_code = body.get("code")  # type: ignore[attr-defined]
            raise err from exc
        if isinstance(payload, dict) and "code" in payload and payload.get("code") not in (0, None):
            err = RuntimeError(f"{method} {path} code={payload.get('code')} {payload.get('message')}")
            err.biz_code = payload.get("code")  # type: ignore[attr-defined]
            raise err
        if isinstance(payload, dict) and "data" in payload:
            return payload.get("data") or {}
        return payload if isinstance(payload, dict) else {}

    def request(self, method: str, path: str, body: dict | None = None, auth: bool = True) -> dict:
        """带鉴权刷新与配额／瞬时错误重试。"""
        auth_retried = False
        for attempt in range(self._max_retries + 1):
            try:
                return self._request_once(method, path, body, auth=auth)
            except RuntimeError as exc:
                http_code = getattr(exc, "http_code", None)
                biz_code = getattr(exc, "biz_code", None)
                # 鉴权：刷票后重试一次（每轮请求最多刷一次，避免死循环）
                if (
                    auth
                    and not auth_retried
                    and path not in ("/api/auth/refresh", "/api/auth/login")
                    and (
                        http_code == 401
                        or biz_code in (111102, 111105, 111101)
                        or "111102" in str(exc)
                        or "111105" in str(exc)
                    )
                ):
                    auth_retried = True
                    self.ensure_token()
                    continue
                quota = looks_like_quota(exc) or biz_code == 113001 or http_code == 429
                retriable = (
                    quota
                    or http_code in RETRY_HTTP
                    or biz_code in RETRY_CODES
                    or "timed out" in str(exc).lower()
                    or "temporarily" in str(exc).lower()
                )
                if attempt >= self._max_retries or not retriable:
                    raise
                retry_sleep(attempt, quota=quota)
        raise RuntimeError(f"{method} {path} 重试耗尽")

    def clear(self) -> dict:
        # 阶段 3
        return self.request("POST", "/api/memory/clear", {"workspaceId": self.workspace})

    def remember(self, messages: list[dict], observed_at: datetime) -> dict:
        # 阶段 4 remember 分支：一次写入一对消息 + 证据时间
        # 字段名 observedAt → evidenceAt（引擎侧改名，旧名仍传会回 400 111002）。
        return self.request(
            "POST",
            "/api/memory/remember",
            {
                "workspaceId": self.workspace,
                "evidenceAt": observed_at.strftime("%Y-%m-%dT%H:%M:%SZ"),
                "messages": messages,
            },
        )

    def batch(self, items: list[dict]) -> dict:
        # 阶段 4 batch：夹具直写，不抽
        return self.request(
            "POST",
            "/api/memory/batch",
            {"workspaceId": self.workspace, "items": items},
        )

    def list_items(self, limit: int = 200) -> list[dict]:
        # dump 夹具：观测口拉当前可见 active 记忆
        data = self.request("GET", f"/api/memory/items?limit={limit}", None)
        items = data.get("items") if isinstance(data, dict) else None
        return items if isinstance(items, list) else []

    def ask(self, text: str) -> str:
        # 阶段 5：建 run，再等定稿
        message_id = "m_" + uuid.uuid4().hex[:12]
        created = self.request(
            "POST",
            "/api/runs",
            {"messageId": message_id, "text": text, "workspaceId": self.workspace},
        )
        run_id = created.get("runId")
        session_id = created.get("sessionId")
        if not run_id or not session_id:
            raise RuntimeError(f"runs 没回 runId/sessionId: {created}")
        return self.wait_answer(session_id, run_id)

    def stop_run(self, run_id: str) -> None:
        # 等人帧挂起时主动停掉，避免 running 僵尸占会话
        try:
            self.request("POST", f"/api/runs/{run_id}/stop", {})
        except Exception as exc:
            print(f"  stop {run_id} failed: {exc}", flush=True)

    def wait_answer(self, session_id: str, run_id: str, timeout: float = 300.0) -> str:
        # 阶段 5：拉 frames（单批有界 W，必须按 nextOffset 翻页）；主助手 delta 拼 hypothesis
        # status：generating 继续；done／gone 收口（gone=runlive 过期，转 log）
        # kind=question／plan = ask_user／submit_plan 挂起等人——评测里当定稿收口（把追问正文当 hypothesis）
        deadline = time.time() + timeout
        offset = 0
        chunks: list[str] = []
        while time.time() < deadline:
            frames = self.request("GET", f"/api/runs/{run_id}/frames?eventOffset={offset}")
            batch = frames.get("frames") if isinstance(frames, dict) else None
            status = str((frames or {}).get("status") or "")
            if not isinstance(batch, list):
                time.sleep(0.8)
                continue
            done = status in ("done", "gone")
            paused_for_human = False
            for frame in batch:
                evt = int(frame.get("eventOffset") or 0)
                if evt > offset:
                    offset = evt
                kind = frame.get("kind")
                if kind in ("delta", "message") and not frame.get("agent"):
                    chunks.append(str(frame.get("text") or ""))
                if kind in ("question", "plan"):
                    # 追问／方案审批正文本身可当 hypothesis（Judge 会判错，这是能力缺口的信号）
                    qtext = str(frame.get("text") or frame.get("question") or "").strip()
                    if qtext:
                        chunks.append(qtext)
                    paused_for_human = True
                    done = True
                if kind == "terminal":
                    done = True
            nxt = frames.get("nextOffset")
            if isinstance(nxt, int) and nxt > offset:
                offset = nxt
            if done:
                if paused_for_human:
                    self.stop_run(run_id)
                text = "".join(chunks).strip()
                if text:
                    return text
                return self.answer_from_log(session_id)
            # 本批装满（还有下一页）立刻翻，不睡
            if batch and isinstance(nxt, int) and len(batch) >= 50 and nxt == offset:
                continue
            time.sleep(0.6)
        try:
            self.stop_run(run_id)
            return self.answer_from_log(session_id)
        except Exception as exc:
            raise TimeoutError(f"run {run_id} 未在 {timeout}s 内结束") from exc

    def answer_from_log(self, session_id: str) -> str:
        # 阶段 5 兜底：frames 无 delta 文本时，从 session log 取最后一条助手定稿
        data = self.request("GET", f"/api/sessions/{session_id}/log?after=0&limit=200", None)
        entries = data.get("entries") or data.get("log") or []
        texts = [
            str(e.get("text") or "")
            for e in entries
            if e.get("role") == "assistant" and str(e.get("text") or "").strip()
        ]
        if not texts:
            raise RuntimeError("终问没有助手定稿")
        return texts[-1].strip()


def load_question(data_path: Path, qid: str) -> dict:
    # 阶段 0：按 question_id 从 oracle 数据集取一题
    items = load_json(data_path)
    for item in items:
        if item.get("question_id") == qid:
            return item
    raise SystemExit(f"question_id 不在数据集里: {qid}")


def ingest_remember(tako: Tako, question: dict) -> int:
    # 阶段 4 remember：haystack_dates 升序 → 每场成对 remember（observedAt = 该场日期）
    n = len(question["haystack_sessions"])
    order = sorted(range(n), key=lambda i: parse_lme_date(question["haystack_dates"][i]))
    calls = 0
    for i in order:
        observed = parse_lme_date(question["haystack_dates"][i])
        for pair in pair_turns(question["haystack_sessions"][i]):
            tako.remember(pair, observed)
            calls += 1
            print(f"  remember {question['haystack_session_ids'][i]} pair#{calls} @ {observed.isoformat()}", flush=True)
    return calls


def fixture_items_from_api(raw_items: list[dict]) -> list[dict]:
    """把 GET /api/memory/items 的行收成夹具条目（batch 可回放）。"""
    out = []
    for it in raw_items:
        created = it.get("createdAt")
        if isinstance(created, str) and created.endswith("+00:00"):
            created = created.replace("+00:00", "Z")
        # 证据时间（原话被说出的时刻）：夹具要原样带回，否则 batch 回放出来的行没有证据时间，
        # 召回前缀又退回到写入时刻。空则不带这个键。
        evidence = it.get("evidenceAt")
        if isinstance(evidence, str) and evidence.endswith("+00:00"):
            evidence = evidence.replace("+00:00", "Z")
        row = {
            "content": it.get("content") or "",
            "layer": it.get("layer") or "recall",
            "scope": it.get("scope") or "user",
            "quote": it.get("quote") or "",
            "source": it.get("source") or "extracted",
            "state": it.get("state") or "active",
        }
        if created:
            row["createdAt"] = created
        if evidence:
            row["evidenceAt"] = evidence
        out.append(row)
    return out


def dump_fixture(path: Path, qid: str, items: list[dict], meta: dict | None = None) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    payload = {"schemaVersion": 1, "question_id": qid, "items": items}
    path.write_text(json.dumps(payload, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    if meta is not None:
        meta_path = path.parent / "meta.json"
        meta_path.write_text(json.dumps(meta, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def load_fixture_items(path: Path) -> list[dict]:
    data = load_json(path)
    if isinstance(data, list):
        return data
    items = data.get("items")
    if not isinstance(items, list):
        raise RuntimeError(f"夹具格式不对: {path}")
    return items


def question_text(question: dict) -> str:
    # 阶段 5 输入：question_date 前缀 + 原题；供模型做时间相关推理
    stamp = parse_lme_date(question["question_date"]).strftime("%Y-%m-%dT%H:%M:%SZ")
    return f"【提问时间（UTC）】{stamp}\n{question['question']}"


def write_result(path: Path, row: dict) -> None:
    # 阶段 7
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(row, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def main() -> int:
    # -------------------------------------------------------------------------
    # 阶段 0：解析参数；--qid 单题，或 --golden 跑 golden_set.json
    # -------------------------------------------------------------------------
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--qid", help="单题 question_id；与 --golden 二选一")
    ap.add_argument("--golden", action="store_true", help="跑 golden_set.json")
    ap.add_argument("--tier", default="core", choices=("core", "conditional", "all"))
    ap.add_argument("--limit", type=int, default=0, help="最多跑 N 题（0=不限制）；便于分批对照")
    ap.add_argument(
        "--resume",
        action=argparse.BooleanOptionalAction,
        default=True,
        help="跳过 by_question 里已有完整结果的题（默认开；--no-resume 全量重跑）",
    )
    ap.add_argument(
        "--rerun-failed",
        action="store_true",
        help="续跑时连 autoeval_label=false 的题也重跑（默认只跳过已完成）",
    )
    ap.add_argument("--list-golden", action="store_true", help="只打印 golden set")
    ap.add_argument("--data", type=Path, default=DEFAULT_DATA)
    ap.add_argument("--settings", type=Path, default=DEFAULT_SETTINGS)
    ap.add_argument("--results", type=Path, default=DEFAULT_RESULTS)
    ap.add_argument("--fixtures", type=Path, default=DEFAULT_FIXTURES)
    ap.add_argument("--golden-set", type=Path, default=DEFAULT_GOLDEN)
    ap.add_argument("--refresh-fixture", action="store_true")
    ap.add_argument("--dry-run", action="store_true", help="只打印分支与 Judge 提示，不打引擎、不打 Judge")
    ap.add_argument("--skip-judge", action="store_true")
    ap.add_argument("--max-retries", type=int, default=8, help="单次 HTTP 遇配额／瞬时错误的最大重试次数")
    args = ap.parse_args()

    if not args.data.is_file():
        print(f"缺数据: {args.data}", file=sys.stderr)
        return 1

    golden_meta: dict = {}
    if args.golden_set.is_file():
        gfile = load_json(args.golden_set)
        golden_meta = {q["question_id"]: q for q in (gfile.get("questions") or [])}

    if args.list_golden or args.golden:
        qs = list(golden_meta.values()) if golden_meta else (load_json(args.golden_set).get("questions") or [])
        if args.tier != "all":
            qs = [q for q in qs if q.get("tier") == args.tier]
        if args.list_golden:
            for q in qs:
                print(
                    f"{q['question_id']}\t{q['question_type']}\t"
                    f"tier={q.get('tier')}\tsuit={q.get('suitability')}\t{q.get('note', '')}"
                )
            print(f"n={len(qs)} tier={args.tier}")
            return 0
        qids = [q["question_id"] for q in qs]
        if args.limit and args.limit > 0:
            qids = qids[: args.limit]
    elif args.qid:
        qids = [args.qid]
    else:
        print("要 --qid 或 --golden（或 --list-golden）", file=sys.stderr)
        return 1

    if not args.dry_run and not args.settings.is_file():
        print(f"缺配置: {args.settings}", file=sys.stderr)
        return 1
    settings = {} if args.dry_run else load_json(args.settings)

    # 续跑：跳过已完成；可选重跑 FAIL
    if args.resume and not args.dry_run:
        kept: list[str] = []
        skipped = 0
        for qid in qids:
            out = args.results / f"{qid}.json"
            if not result_is_done(out):
                kept.append(qid)
                continue
            if args.rerun_failed:
                try:
                    row = load_json(out)
                except (json.JSONDecodeError, OSError):
                    kept.append(qid)
                    continue
                if row.get("autoeval_label") is False:
                    kept.append(qid)
                    continue
            skipped += 1
            print(f"skip {qid} (resume: already done)")
        print(f"resume: skip={skipped} todo={len(kept)} total={len(qids)}")
        qids = kept

    if not qids:
        print("没有待跑的题（续跑已全部完成，或 --limit 筛空）")
        if not args.dry_run:
            results_root = args.results.parent if args.results.name == "by_question" else args.results
            write_summary(results_root, golden_path=args.golden_set)
        return 0

    tako = None if args.dry_run else Tako(settings, settings_path=args.settings, max_retries=args.max_retries)

    rc = 0
    for i, qid in enumerate(qids, 1):
        print(f"\n==== [{i}/{len(qids)}] {qid} ====", flush=True)
        try:
            code = run_one(qid, args, settings, golden_meta.get(qid), tako=tako)
        except Exception as exc:
            code = 1
            print(f"ERROR {qid}: {exc}", file=sys.stderr, flush=True)
            # 未完成也落盘，续跑时会重来（incomplete=true）
            try:
                write_result(
                    args.results / f"{qid}.json",
                    {
                        "question_id": qid,
                        "incomplete": True,
                        "error": str(exc),
                        "updated_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
                    },
                )
            except OSError:
                pass
            # 配额类：多歇一会再继续后面的题（票／额度可能恢复）
            if looks_like_quota(exc):
                print("检测到配额／超额类错误，歇 60s 再继续…", flush=True)
                time.sleep(60)
                if tako is not None:
                    try:
                        tako.ensure_token()
                    except Exception as refresh_exc:
                        print(f"ensure_token after quota: {refresh_exc}", file=sys.stderr)
        if code != 0:
            rc = code
        # 每题后写回 token，中途停掉也能续
        if not args.dry_run:
            save_settings(args.settings, settings)

    # 整次跑完刷新 summary（HTML 左侧各维度）
    if not args.dry_run:
        results_root = args.results.parent if args.results.name == "by_question" else args.results
        summary = write_summary(results_root, golden_path=args.golden_set)
        ov = summary.get("overall") or {}
        print(
            f"summary overall n={ov.get('n')} "
            f"PASS={ov.get('pass')} FAIL={ov.get('fail')} 未知={ov.get('unknown')} "
            f"→ {results_root / 'summary.json'}"
        )
    return rc


def run_one(
    qid: str,
    args: argparse.Namespace,
    settings: dict,
    golden_row: dict | None = None,
    tako: Tako | None = None,
) -> int:
    # -------------------------------------------------------------------------
    # 单题：读题 / 决定 ingest 分支
    # -------------------------------------------------------------------------
    question = load_question(args.data, qid)
    fixture = args.fixtures / qid / "items.json"
    # 有夹具且未强制刷新 → 阶段 4 走 batch；否则走 remember
    use_batch = fixture.is_file() and not args.refresh_fixture
    if golden_row and "abstention" in golden_row:
        abstention = bool(golden_row["abstention"])
    else:
        abstention = qid.endswith("_abs")
    tier = (golden_row or {}).get("tier") or "unset"
    ask = question_text(question)

    print(f"qid={qid} type={question['question_type']} abs={abstention}")
    print(f"ingest={'batch ' + str(fixture) if use_batch else 'remember'}")
    print("--- ask text ---")
    print(ask)

    # -------------------------------------------------------------------------
    # 阶段 1：dry-run 短路（可选）——不登录、不 clear、不 ingest、不终问、不 Judge
    # -------------------------------------------------------------------------
    if args.dry_run:
        sample = get_anscheck_prompt(
            question["question_type"], question["question"], str(question["answer"]), "<hypothesis>", abstention
        )
        print("--- judge prompt (hypothesis placeholder) ---")
        print(sample)
        return 0

    # -------------------------------------------------------------------------
    # 阶段 2：登录 tako（整批共用客户端；401／111102 时再 refresh 并写回 settings）
    # -------------------------------------------------------------------------
    if tako is None:
        tako = Tako(settings, settings_path=args.settings, max_retries=args.max_retries)

    # -------------------------------------------------------------------------
    # 阶段 3：clear —— 题间清空该 workspace 记忆，避免上一题污染
    # -------------------------------------------------------------------------
    cleared = tako.clear()
    print(f"clear {cleared}")

    # -------------------------------------------------------------------------
    # 阶段 4：ingest 灌历史
    #   batch：读 fixtures/<qid>/items.json → POST /api/memory/batch（不抽）
    #   remember：按 haystack_dates 升序成对 remember → dump 夹具供下次 batch
    # -------------------------------------------------------------------------
    if use_batch:
        ingest = "batch"
        items = load_fixture_items(fixture)
        br = tako.batch(items)
        print(f"batch written={br.get('written')} rejected={br.get('rejected')} n={len(items)}")
    else:
        ingest = "remember"
        n = ingest_remember(tako, question)
        print(f"remember calls={n}")
        dumped = fixture_items_from_api(tako.list_items(limit=200))
        dump_fixture(
            fixture,
            qid,
            dumped,
            meta={
                "question_id": qid,
                "question_type": question["question_type"],
                "remember_calls": n,
                "dumped_items": len(dumped),
                "dumped_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
            },
        )
        print(f"dumped fixture {fixture} items={len(dumped)}")

    # -------------------------------------------------------------------------
    # 阶段 5：终问 —— POST /api/runs，等 frames → hypothesis（模型答句）
    # -------------------------------------------------------------------------
    hypothesis = tako.ask(ask)
    print("--- hypothesis ---")
    print(hypothesis)

    # -------------------------------------------------------------------------
    # 阶段 6：Judge（可选）
    #   拼官方 get_anscheck_prompt → call_judge 打 Judge LLM → label_yes
    # -------------------------------------------------------------------------
    judge_raw = ""
    label = None
    judge_usage: dict = {}
    if not args.skip_judge:
        prompt = get_anscheck_prompt(
            question["question_type"], question["question"], str(question["answer"]), hypothesis, abstention
        )
        try:
            judge_raw, judge_usage = call_judge(settings.get("judge") or {}, prompt)
            label = label_yes(judge_raw)
            print(
                f"judge={judge_raw!r} label={label} "
                f"tokens={judge_usage.get('total_tokens')} "
                f"(in={judge_usage.get('prompt_tokens')} out={judge_usage.get('completion_tokens')})"
            )
        except Exception as exc:
            judge_raw = f"JUDGE_ERROR: {exc}"
            label = None
            print(f"judge failed: {exc}")

    # -------------------------------------------------------------------------
    # 阶段 7：落盘 —— 覆盖写 by_question/<qid>.json
    # -------------------------------------------------------------------------
    row = {
        "question_id": qid,
        "question_type": question["question_type"],
        "abstention": abstention,
        "tier": tier,
        "question": question["question"],
        "answer": question["answer"],
        "hypothesis": hypothesis,
        "ingest": ingest,
        "autoeval_label": label,
        "judge_raw": judge_raw,
        "judge_usage": judge_usage,
        "incomplete": False,
        "updated_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
    }
    out = args.results / f"{qid}.json"
    write_result(out, row)
    print(f"wrote {out}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
