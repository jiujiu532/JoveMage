"""piccreator.ai better-auth 链路：sign-up / get-session / signup-policy 辅助。

实测链路（research/registration-flow.md）：
  GET  /api/auth/signup-policy → {turnstileRequired, turnstileSiteKey}
  POST /api/auth/sign-up/email（body {email,password,name,callbackURL}）
      → 无 OTP，注册即返回 ``{"token": <session>, "user": {...}}``；
        Turnstile token 经 header ``X-Turnstile-Token`` 传递（可选，当前可绕过）。
  GET  /api/auth/get-session?disableCookieCache=true → {session, user:{credits}}

与 vivify 同为 better-auth；token 位置为 header（非 body 字段）。
"""

from __future__ import annotations

import re
from typing import Any
from urllib.parse import unquote

from curl_cffi import requests as curl_requests

from services.backends.piccreator_constants import (
    DEFAULT_BASE_URL,
    DEFAULT_CALLBACK_URL,
    IMPERSONATE,
    SESSION_COOKIE_NAME,
    TURNSTILE_TOKEN_HEADER,
    auth_headers,
    browser_headers,
    proxy_kwargs,
)
from services.backends.piccreator_errors import (
    PicCreatorAuthError,
    PicCreatorRequestError,
    PicCreatorUpstreamTemporary,
)
from utils.diagnostics import redact_auth_diagnostic
from utils.log import logger


def _base(url: str | None) -> str:
    return str(url or DEFAULT_BASE_URL).rstrip("/")


def extract_session_token_from_headers(headers: Any) -> str:
    """从 Set-Cookie 头抽出 better-auth session_token。"""
    if headers is None:
        return ""
    candidates: list[str] = []
    try:
        get_all = getattr(headers, "get_list", None) or getattr(headers, "getlist", None)
        if callable(get_all):
            for name in ("set-cookie", "Set-Cookie"):
                try:
                    values = get_all(name)
                except Exception:
                    values = None
                if values:
                    candidates.extend(str(v) for v in values)
        raw = headers.get("set-cookie") or headers.get("Set-Cookie")
        if raw:
            if isinstance(raw, (list, tuple)):
                candidates.extend(str(v) for v in raw)
            else:
                candidates.append(str(raw))
    except Exception:
        pass

    pattern = re.compile(
        rf"(?:^|,\s*){re.escape(SESSION_COOKIE_NAME)}=([^;,\s]+)",
        re.IGNORECASE,
    )
    for item in candidates:
        match = pattern.search(item)
        if match:
            return unquote(match.group(1).strip())
    return ""


def extract_session_token_from_cookie_jar(
    jar: Any, base_url: str = DEFAULT_BASE_URL
) -> str:
    """从 cookie jar 抽出 better-auth session_token。"""
    del base_url  # 接口兼容（与 vivify_auth 保持一致）
    if jar is None:
        return ""
    try:
        for cookie in jar:
            name = str(getattr(cookie, "name", "") or "")
            if name == SESSION_COOKIE_NAME or name.endswith("better-auth.session_token"):
                value = str(getattr(cookie, "value", "") or "").strip()
                if value:
                    return unquote(value)
    except Exception:
        pass
    try:
        if isinstance(jar, dict):
            for key, value in jar.items():
                if str(key) == SESSION_COOKIE_NAME or "session_token" in str(key):
                    return unquote(str(value or "").strip())
        get_dict = getattr(jar, "get_dict", None)
        if callable(get_dict):
            for key, value in get_dict().items():
                if str(key) == SESSION_COOKIE_NAME or "session_token" in str(key):
                    return unquote(str(value or "").strip())
    except Exception:
        pass
    return ""


def _raise_biz_error(status: int, body: str, context: str) -> None:
    """解析 piccreator 业务响应错误（better-auth ``{code,message}`` 或裸文本）。"""
    text = redact_auth_diagnostic((body or "")[:300])
    low = text.lower()
    code = ""
    try:
        import json as _json

        data = _json.loads(body or "")
        if isinstance(data, dict):
            code = str(data.get("code") or "").strip()
    except Exception:
        pass
    if (
        status in {401, 403}
        or "turnstile" in low
        or "human verification" in low
        or code in {"TURNSTILE_REQUIRED", "TURNSTILE_FAILED"}
    ):
        raise PicCreatorAuthError(
            f"{context} status {status}: {text}", status_code=status, code=code
        )
    if (
        status == 409
        or code in {"EMAIL_EXISTS", "USER_ALREADY_EXISTS"}
        or "already" in low
        or "exists" in low
        or "registered" in low
        or "taken" in low
    ):
        raise PicCreatorRequestError(
            f"{context}: {text}", status_code=status or 409, code=code
        )
    if status == 429 or status >= 500:
        raise PicCreatorUpstreamTemporary(
            f"{context} status {status}: {text}", status_code=status, code=code
        )
    raise PicCreatorRequestError(
        f"{context} status {status}: {text}", status_code=status, code=code
    )


def signup_policy(
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
    session: Any | None = None,
) -> dict[str, Any]:
    """GET /api/auth/signup-policy → Turnstile 策略。

    当前对 curl_cffi 返回 ``{"turnstileRequired":false,"turnstileSiteKey":null}``；
    真实浏览器 / IP 被标记时可能返回 required=true。调用方据此决定是否走
    execute 兜底（带 ``X-Turnstile-Token`` 求解后注册）。
    """
    headers = browser_headers(base_url)
    client = session or curl_requests
    try:
        resp = client.get(
            f"{_base(base_url)}/api/auth/signup-policy",
            headers=headers,
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise PicCreatorUpstreamTemporary(
            f"signup-policy network error: {exc}",
            error_type="network",
        ) from exc
    if resp.status_code >= 400:
        _raise_biz_error(resp.status_code, resp.text or "", "signup-policy")
    try:
        data = resp.json()
    except Exception:
        data = {}
    return data if isinstance(data, dict) else {}


def sign_up_with_email(
    email: str,
    password: str,
    *,
    name: str | None = None,
    callback_url: str = DEFAULT_CALLBACK_URL,
    turnstile_token: str | None = None,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 40.0,
    session: Any | None = None,
) -> str:
    """POST /api/auth/sign-up/email → session_token。

    无 OTP，注册即返回 ``token``（响应 JSON 与 Set-Cookie 双通道）。
    Turnstile 为自适应强制：curl_cffi 当前可绕过（不带 token 也能成功）；
    IP 被标记时需传入真实 ``turnstile_token``，经 header
    ``X-Turnstile-Token`` 透传给上游。
    """
    email_text = str(email or "").strip()
    password_text = str(password or "")
    if not email_text or not password_text:
        raise PicCreatorAuthError("email and password are required", status_code=401)
    display = str(name or "").strip() or email_text.split("@", 1)[0]
    headers = browser_headers(base_url)
    headers["content-type"] = "application/json"
    # 前端总带上 X-Turnstile-Token（可为空串）；显式传 None 才省略
    if turnstile_token is not None:
        headers[TURNSTILE_TOKEN_HEADER] = str(turnstile_token or "").strip()
    body = {
        "email": email_text,
        "password": password_text,
        "name": display,
        "callbackURL": str(callback_url or DEFAULT_CALLBACK_URL),
    }
    client = session or curl_requests
    try:
        resp = client.post(
            f"{_base(base_url)}/api/auth/sign-up/email",
            headers=headers,
            json=body,
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise PicCreatorUpstreamTemporary(
            f"sign-up network error: {exc}",
            error_type="network",
        ) from exc
    if resp.status_code >= 400:
        _raise_biz_error(resp.status_code, resp.text or "", "sign-up")
    # 优先取响应 JSON 的 token；其次 Set-Cookie / cookie jar
    data: Any = {}
    try:
        data = resp.json()
    except Exception:
        pass
    token = ""
    if isinstance(data, dict):
        token = str(data.get("token") or "").strip()
    if not token:
        token = extract_session_token_from_headers(resp.headers)
    if not token:
        token = extract_session_token_from_cookie_jar(getattr(resp, "cookies", None), base_url)
    if not token and session is not None:
        token = extract_session_token_from_cookie_jar(getattr(session, "cookies", None), base_url)
    if not token:
        # 200 但无 token：可能业务错误包在 body（如邮箱已存在）
        if isinstance(data, dict) and (data.get("message") or data.get("code")):
            _raise_biz_error(
                resp.status_code or 400,
                str(data)[:300],
                "sign-up",
            )
        raise PicCreatorAuthError(
            "sign-up succeeded but no session token",
            status_code=401,
        )
    return token


def get_session(
    session_token: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> dict[str, Any] | None:
    """GET /api/auth/get-session；无效返回 None。

    响应 ``{session:{...}, user:{..., credits:N, ...}}``，取额度最直接。
    """
    token = str(session_token or "").strip()
    if not token:
        return None
    url = f"{_base(base_url)}/api/auth/get-session?disableCookieCache=true"
    headers = auth_headers(token, base_url=base_url, content_type=None)
    try:
        resp = curl_requests.get(
            url,
            headers=headers,
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        logger.warning(
            "piccreator get-session network error: %s",
            redact_auth_diagnostic(str(exc))[:300],
        )
        raise PicCreatorUpstreamTemporary(
            f"get-session network error: {exc}",
            error_type="network",
        ) from exc
    if resp.status_code != 200:
        return None
    text = (resp.text or "").strip()
    if not text or text == "null":
        return None
    try:
        data = resp.json()
    except Exception:
        return None
    if not isinstance(data, dict) or not data:
        return None
    return data
