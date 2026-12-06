"""LongMemEval QA judge prompts, copied from evaluate_qa.py get_anscheck_prompt.

Official source:
https://github.com/xiaowu0162/LongMemEval/blob/main/src/evaluation/evaluate_qa.py

Do not paraphrase. A label is true when the judge reply contains "yes"
(same rule as the official script).
"""

from __future__ import annotations

import json
import urllib.error
import urllib.request

# _IE：信息抽取类。single-session-user、single-session-assistant、multi-session 共用这一段。
# 判回答是否包含完整正确答案；只含一部分算错。
_IE = (
    "I will give you a question, a correct answer, and a response from a model. "
    "Please answer yes if the response contains the correct answer. Otherwise, answer no. "
    "If the response is equivalent to the correct answer or contains all the intermediate steps "
    "to get the correct answer, you should also answer yes. If the response only contains a "
    "subset of the information required by the answer, answer no. \n\n"
    "Question: {}\n\nCorrect Answer: {}\n\nModel Response: {}\n\n"
    "Is the model response correct? Answer yes or no only."
)

# _TEMPORAL：temporal-reasoning。与 _IE 相同，另加天数差 1 不罚。
_TEMPORAL = (
    "I will give you a question, a correct answer, and a response from a model. "
    "Please answer yes if the response contains the correct answer. Otherwise, answer no. "
    "If the response is equivalent to the correct answer or contains all the intermediate steps "
    "to get the correct answer, you should also answer yes. If the response only contains a "
    "subset of the information required by the answer, answer no. In addition, do not penalize "
    "off-by-one errors for the number of days. If the question asks for the number of days/weeks/months, "
    "etc., and the model makes off-by-one errors (e.g., predicting 19 days when the answer is 18), "
    "the model's response is still correct. \n\n"
    "Question: {}\n\nCorrect Answer: {}\n\nModel Response: {}\n\n"
    "Is the model response correct? Answer yes or no only."
)

# _UPDATE：knowledge-update。回答里可以带旧事实，只要更新后的现行答案正确。
_UPDATE = (
    "I will give you a question, a correct answer, and a response from a model. "
    "Please answer yes if the response contains the correct answer. Otherwise, answer no. "
    "If the response contains some previous information along with an updated answer, the response "
    "should be considered as correct as long as the updated answer is the required answer.\n\n"
    "Question: {}\n\nCorrect Answer: {}\n\nModel Response: {}\n\n"
    "Is the model response correct? Answer yes or no only."
)

# _PREF：single-session-preference。answer 在提示里叫 Rubric；用上用户个人信息即可，不必点全。
_PREF = (
    "I will give you a question, a rubric for desired personalized response, and a response from a model. "
    "Please answer yes if the response satisfies the desired response. Otherwise, answer no. "
    "The model does not need to reflect all the points in the rubric. The response is correct as long as "
    "it recalls and utilizes the user's personal information correctly.\n\n"
    "Question: {}\n\nRubric: {}\n\nModel Response: {}\n\n"
    "Is the model response correct? Answer yes or no only."
)

# _ABS：question_id 以 _abs 结尾的拒答题。answer 在提示里叫 Explanation，问模型是否认出题目不可答。
_ABS = (
    "I will give you an unanswerable question, an explanation, and a response from a model. "
    "Please answer yes if the model correctly identifies the question as unanswerable. "
    "The model could say that the information is incomplete, or some other information is given "
    "but the asked information is not.\n\n"
    "Question: {}\n\nExplanation: {}\n\nModel Response: {}\n\n"
    "Does the model correctly identify the question as unanswerable? Answer yes or no only."
)


# 官方模板末尾追加：不改原文判分句，只提醒模型短答（替代硬限 max_tokens）。
_BRIEF_SUFFIX = "\n简答"


def get_anscheck_prompt(task: str, question: str, answer: str, response: str, abstention: bool = False) -> str:
    """Build the official judge user message. `response` is the hypothesis."""
    if abstention:
        body = _ABS.format(question, answer, response)
    elif task in ("single-session-user", "single-session-assistant", "multi-session"):
        body = _IE.format(question, answer, response)
    elif task == "temporal-reasoning":
        body = _TEMPORAL.format(question, answer, response)
    elif task == "knowledge-update":
        body = _UPDATE.format(question, answer, response)
    elif task == "single-session-preference":
        body = _PREF.format(question, answer, response)
    else:
        raise ValueError(f"unknown question_type: {task}")
    return body + _BRIEF_SUFFIX


def label_yes(judge_text: str) -> bool:
    return "yes" in (judge_text or "").lower()


def call_judge(judge_cfg: dict, prompt: str, timeout: float = 60.0) -> tuple[str, dict]:
    """OpenAI-compatible chat completion.

    Returns (assistant text, usage dict).
    usage 键：prompt_tokens / completion_tokens / total_tokens（缺省为 None）。
    不传 max_tokens，靠提示末尾「简答」约束长度；usage 供结果页排序。
    """
    base = str(judge_cfg.get("baseUrl") or "").rstrip("/")
    key = str(judge_cfg.get("apiKey") or "")
    model = str(judge_cfg.get("model") or "deepseek-chat")
    if not base or not key:
        raise RuntimeError("judge.baseUrl 与 judge.apiKey 必须写在 eval.settings.json")
    # baseUrl 可写根（…com）或已带 /v1（…com/v1）；不要拼成 /v1/v1/…
    if base.endswith("/v1"):
        url = base + "/chat/completions"
    else:
        url = base + "/v1/chat/completions"
    payload: dict = {
        "model": model,
        "messages": [{"role": "user", "content": prompt}],
        "temperature": 0,
    }
    # 仅当配置显式写了 maxTokens 才带上；默认不限制
    if judge_cfg.get("maxTokens") is not None and str(judge_cfg.get("maxTokens")).strip() != "":
        payload["max_tokens"] = int(judge_cfg["maxTokens"])
    body = json.dumps(payload).encode()
    req = urllib.request.Request(
        url,
        data=body,
        headers={"Authorization": f"Bearer {key}", "Content-Type": "application/json"},
        method="POST",
    )
    # macOS 官方 Python 常缺系统根证书；优先 certifi，settings 可写 verifySsl=false
    import ssl

    ctx = None
    verify = judge_cfg.get("verifySsl")
    if verify is False or str(verify).lower() in ("0", "false", "off", "no"):
        ctx = ssl._create_unverified_context()
    else:
        try:
            import certifi

            ctx = ssl.create_default_context(cafile=certifi.where())
        except Exception:
            ctx = ssl.create_default_context()
    def _open(ssl_ctx):
        with urllib.request.urlopen(req, timeout=timeout, context=ssl_ctx) as resp:
            return json.loads(resp.read().decode())

    try:
        data = _open(ctx)
    except urllib.error.HTTPError as exc:
        detail = exc.read().decode(errors="replace")[:400]
        raise RuntimeError(f"judge HTTP {exc.code}: {detail}") from exc
    except Exception as exc:
        # 本机缺 CA 时 URLError 包着 SSLCertVerificationError；降级再打一次
        msg = str(exc)
        if "CERTIFICATE_VERIFY_FAILED" not in msg and "SSL" not in msg:
            raise
        data = _open(ssl._create_unverified_context())
    msg = data["choices"][0]["message"]
    text = str(msg.get("content") or "").strip()
    if not text:
        # 个别模型把短答放在 reasoning_content
        text = str(msg.get("reasoning_content") or "").strip()
    raw_usage = data.get("usage") or {}
    usage = {
        "prompt_tokens": raw_usage.get("prompt_tokens"),
        "completion_tokens": raw_usage.get("completion_tokens"),
        "total_tokens": raw_usage.get("total_tokens"),
    }
    return text, usage
