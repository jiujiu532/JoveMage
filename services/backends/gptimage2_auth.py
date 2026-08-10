"""gptimage2.im better-auth：sign-up / sign-in / get-session。"""

from __future__ import annotations

import re
from typing import Any
from urllib.parse import unquote

from curl_cffi import requests as curl_requests

from services.backends.gptimage2_constants import (
    DEFAULT_BASE_URL,
    IMPERSONATE,
    SESSION_COOKIE_NAME,
    auth_headers,
    browser_headers,
    proxy_kwargs,
)
from services.backends.gptimage2_errors import (
    GptImage2AuthError,
    GptImage2UpstreamTemporary,
)
from utils.diagnostics import redact_auth_diagnostic
from utils.log import logger


def _base(url: str | None) -> str:
    return str(url or DEFAULT_BASE_URL).rstrip("/")


def extract_session_token_from_headers(headers: Any) -> str:
    """从 Set-Cookie 头抽出 better-auth session_token。"""
    if headers is None:
        return ""
    # curl_cffi headers 可能是 case-insensitive multi-dict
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


def extract_session_token_from_cookie_jar(jar: Any, base_url: str = DEFAULT_BASE_URL) -> str:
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
    # dict-like
    try:
        if isinstance(jar, dict):
            for key, value in jar.items():
                if str(key) == SESSION_COOKIE_NAME:
                    return unquote(str(value or "").strip())
    except Exception:
        pass
    return ""


def get_session(
    session_token: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> dict[str, Any] | None:
    """GET /api/auth/get-session；无效返回 None。"""
    token = str(session_token or "").strip()
    if not token:
        return None
    url = f"{_base(base_url)}/api/auth/get-session"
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
            "gptimage2 get-session network error: %s",
            redact_auth_diagnostic(str(exc))[:300],
        )
        raise GptImage2UpstreamTemporary(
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
    return data if isinstance(data, dict) and data else None


def session_ok(
    session_token: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
) -> bool:
    try:
        return get_session(session_token, base_url=base_url, proxy=proxy) is not None
    except GptImage2UpstreamTemporary:
        raise
    except Exception:
        return False


def sign_in(
    email: str,
    password: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> str:
    """POST /api/auth/sign-in/email → session_token。"""
    email_text = str(email or "").strip()
    password_text = str(password or "")
    if not email_text or not password_text:
        raise GptImage2AuthError("email and password are required", status_code=401)
    url = f"{_base(base_url)}/api/auth/sign-in/email"
    headers = browser_headers(base_url)
    headers["content-type"] = "application/json"
    try:
        resp = curl_requests.post(
            url,
            headers=headers,
            json={"email": email_text, "password": password_text},
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise GptImage2UpstreamTemporary(
            f"sign-in network error: {exc}",
            error_type="network",
        ) from exc
    if resp.status_code >= 400:
        body = redact_auth_diagnostic((resp.text or "")[:300])
        raise GptImage2AuthError(
            f"sign-in failed: {resp.status_code} {body}",
            status_code=resp.status_code,
        )
    token = extract_session_token_from_headers(resp.headers)
    if not token:
        token = extract_session_token_from_cookie_jar(getattr(resp, "cookies", None), base_url)
    if not token:
        # 部分实现把 token 放 body
        try:
            data = resp.json()
            if isinstance(data, dict):
                token = str(
                    data.get("token")
                    or data.get("sessionToken")
                    or (data.get("session") or {}).get("token")
                    or ""
                ).strip()
        except Exception:
            token = ""
    if not token:
        raise GptImage2AuthError("sign-in succeeded but no session token", status_code=401)
    return token


def sign_up(
    email: str,
    password: str,
    *,
    name: str | None = None,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> str:
    """POST /api/auth/sign-up/email → session_token（可能需再 sign-in）。"""
    email_text = str(email or "").strip()
    password_text = str(password or "")
    if not email_text or not password_text:
        raise GptImage2AuthError("email and password are required", status_code=401)
    display = str(name or "").strip() or email_text.split("@", 1)[0]
    url = f"{_base(base_url)}/api/auth/sign-up/email"
    headers = browser_headers(base_url)
    headers["content-type"] = "application/json"
    try:
        resp = curl_requests.post(
            url,
            headers=headers,
            json={"email": email_text, "password": password_text, "name": display},
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise GptImage2UpstreamTemporary(
            f"sign-up network error: {exc}",
            error_type="network",
        ) from exc
    if resp.status_code >= 400:
        body = redact_auth_diagnostic((resp.text or "")[:300])
        raise GptImage2AuthError(
            f"sign-up failed: {resp.status_code} {body}",
            status_code=resp.status_code,
        )
    token = extract_session_token_from_headers(resp.headers)
    if not token:
        token = extract_session_token_from_cookie_jar(getattr(resp, "cookies", None), base_url)
    if token:
        return token
    # 注册成功但未落 cookie 时再 sign-in
    return sign_in(email_text, password_text, base_url=base_url, proxy=proxy, timeout=timeout)


def ensure_session_token(
    *,
    session_token: str | None = None,
    email: str | None = None,
    password: str | None = None,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
) -> str:
    """优先校验已有 session；失效则 email/password 重登。"""
    token = str(session_token or "").strip()
    if token:
        try:
            if session_ok(token, base_url=base_url, proxy=proxy):
                return token
        except GptImage2UpstreamTemporary:
            raise
    email_text = str(email or "").strip()
    password_text = str(password or "")
    if not email_text or not password_text:
        raise GptImage2AuthError(
            "not authenticated: need session_token or email/password",
            status_code=401,
        )
    try:
        return sign_in(email_text, password_text, base_url=base_url, proxy=proxy)
    except GptImage2AuthError:
        # 尝试 sign-up 再 sign-in（注册机场景）
        try:
            return sign_up(email_text, password_text, base_url=base_url, proxy=proxy)
        except Exception as signup_exc:
            raise GptImage2AuthError(
                f"sign-in failed and sign-up failed: {signup_exc}",
                status_code=401,
            ) from signup_exc
