"""vivify.video better-auth：sign-in / get-session / OTP 注册辅助。"""

from __future__ import annotations

import re
from typing import Any
from urllib.parse import unquote

from curl_cffi import requests as curl_requests

from services.backends.vivify_constants import (
    DEFAULT_BASE_URL,
    IMPERSONATE,
    SESSION_COOKIE_NAME,
    auth_headers,
    browser_headers,
    proxy_kwargs,
)
from services.backends.vivify_errors import (
    VivifyAuthError,
    VivifyUpstreamTemporary,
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


def extract_session_token_from_cookie_jar(jar: Any, base_url: str = DEFAULT_BASE_URL) -> str:
    del base_url  # 接口兼容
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
            "vivify get-session network error: %s",
            redact_auth_diagnostic(str(exc))[:300],
        )
        raise VivifyUpstreamTemporary(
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
    except VivifyUpstreamTemporary:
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
    session: Any | None = None,
) -> str:
    """POST /api/auth/sign-in/email → session_token。"""
    email_text = str(email or "").strip()
    password_text = str(password or "")
    if not email_text or not password_text:
        raise VivifyAuthError("email and password are required", status_code=401)
    url = f"{_base(base_url)}/api/auth/sign-in/email"
    headers = browser_headers(base_url)
    headers["content-type"] = "application/json"
    client = session or curl_requests
    try:
        resp = client.post(
            url,
            headers=headers,
            json={"email": email_text, "password": password_text},
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise VivifyUpstreamTemporary(
            f"sign-in network error: {exc}",
            error_type="network",
        ) from exc
    if resp.status_code >= 400:
        body = redact_auth_diagnostic((resp.text or "")[:300])
        raise VivifyAuthError(
            f"sign-in failed: {resp.status_code} {body}",
            status_code=resp.status_code,
        )
    token = extract_session_token_from_headers(resp.headers)
    if not token:
        token = extract_session_token_from_cookie_jar(getattr(resp, "cookies", None), base_url)
    if not token and session is not None:
        token = extract_session_token_from_cookie_jar(getattr(session, "cookies", None), base_url)
    if not token:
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
        raise VivifyAuthError("sign-in succeeded but no session token", status_code=401)
    return token


def sign_up_with_email_otp(
    email: str,
    password: str,
    *,
    name: str | None = None,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 40.0,
    session: Any | None = None,
    turnstile_token: str | None = None,
) -> Any:
    """POST /api/auth/sign-up-with-email-otp；失败回退 sign-up + send-verification-otp。

    vivify 服务端用 Cloudflare Turnstile 校验，``turnstile_token`` 通过
    ``cf-turnstile-response`` body 字段传给 API。
    """
    email_text = str(email or "").strip()
    password_text = str(password or "")
    if not email_text or not password_text:
        raise VivifyAuthError("email and password are required", status_code=401)
    display = str(name or "").strip() or email_text.split("@", 1)[0]
    headers = browser_headers(base_url)
    headers["content-type"] = "application/json"
    headers["referer"] = f"{_base(base_url)}/en/sign-up"
    body: dict[str, Any] = {"email": email_text, "password": password_text, "name": display}
    if turnstile_token:
        body["cf-turnstile-response"] = turnstile_token
    client = session or curl_requests
    try:
        resp = client.post(
            f"{_base(base_url)}/api/auth/sign-up-with-email-otp",
            headers=headers,
            json=body,
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise VivifyUpstreamTemporary(
            f"sign-up-with-email-otp network error: {exc}",
            error_type="network",
        ) from exc
    if resp.status_code < 400:
        return resp
    # fallback
    try:
        client.post(
            f"{_base(base_url)}/api/auth/sign-up/email",
            headers=headers,
            json=body,
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
        r2 = client.post(
            f"{_base(base_url)}/api/auth/email-otp/send-verification-otp",
            headers=headers,
            json={"email": email_text, "type": "email-verification"},
            timeout=30,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
        if r2.status_code < 400:
            return r2
    except Exception:
        pass
    body = redact_auth_diagnostic((resp.text or "")[:300])
    raise VivifyAuthError(
        f"sign-up-with-email-otp failed: {resp.status_code} {body}",
        status_code=resp.status_code,
    )


def verify_email_otp(
    email: str,
    otp: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
    session: Any | None = None,
) -> str:
    """POST /api/auth/email-otp/verify-email → session_token（可能为空，需再 sign-in）。"""
    email_text = str(email or "").strip()
    otp_text = str(otp or "").strip()
    if not email_text or not otp_text:
        raise VivifyAuthError("email and otp are required", status_code=401)
    headers = browser_headers(base_url)
    headers["content-type"] = "application/json"
    client = session or curl_requests
    candidates = [
        ("/api/auth/email-otp/verify-email", {"email": email_text, "otp": otp_text}),
        (
            "/api/auth/email-otp/verify-email",
            {"email": email_text, "otp": otp_text, "type": "email-verification"},
        ),
    ]
    last_body = ""
    last_status = 0
    for path, body in candidates:
        try:
            resp = client.post(
                f"{_base(base_url)}{path}",
                headers=headers,
                json=body,
                timeout=timeout,
                impersonate=IMPERSONATE,
                **proxy_kwargs(proxy),
            )
        except Exception as exc:
            raise VivifyUpstreamTemporary(
                f"verify-email network error: {exc}",
                error_type="network",
            ) from exc
        last_status = resp.status_code
        last_body = resp.text or ""
        if resp.status_code >= 400:
            continue
        token = extract_session_token_from_headers(resp.headers)
        if not token:
            token = extract_session_token_from_cookie_jar(getattr(resp, "cookies", None), base_url)
        if not token and session is not None:
            token = extract_session_token_from_cookie_jar(getattr(session, "cookies", None), base_url)
        return token or ""
    raise VivifyAuthError(
        f"verify-email failed: {last_status} {redact_auth_diagnostic(last_body[:300])}",
        status_code=last_status or 401,
    )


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
        except VivifyUpstreamTemporary:
            raise
    email_text = str(email or "").strip()
    password_text = str(password or "")
    if not email_text or not password_text:
        raise VivifyAuthError(
            "not authenticated: need session_token or email/password",
            status_code=401,
        )
    return sign_in(email_text, password_text, base_url=base_url, proxy=proxy)
