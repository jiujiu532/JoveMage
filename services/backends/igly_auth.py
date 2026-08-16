"""igly.ai Auth.js v5 链路：email-auth 注册 + verify 激活 + credentials 登录。

注册链路（research/auth.md 已实测）：
  POST /api/email-auth/register {email, password(>=8), locale, turnstileToken}
      → 自动发验证邮件（不返回 token）；缺/伪 turnstileToken → 403 challenge_failed
  GET  /api/email-auth/verify?token=<TOKEN>（仅 GET）→ 307 /home?emailVerified=true|invalid
  GET  /api/auth/csrf → csrfToken + __Host-authjs.csrf-token cookie
  POST /api/auth/callback/credentials（form）→ __Secure-authjs.session-token
"""

from __future__ import annotations

import re
from typing import Any
from urllib.parse import parse_qs, unquote, urlparse

from curl_cffi import requests as curl_requests

from services.backends.igly_constants import (
    DEFAULT_BASE_URL,
    DEFAULT_CALLBACK_URL,
    DEFAULT_LOCALE,
    IMPERSONATE,
    SESSION_COOKIE_NAME,
    browser_headers,
    proxy_kwargs,
)
from services.backends.igly_errors import (
    IglyAuthError,
    IglyRequestError,
    IglyUpstreamTemporary,
)
from utils.diagnostics import redact_auth_diagnostic


def _base(url: str | None) -> str:
    return str(url or DEFAULT_BASE_URL).rstrip("/")


def extract_session_token_from_headers(headers: Any) -> str:
    """从 Set-Cookie 头抽出 Auth.js v5 会话 cookie 值。"""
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
    # 兜底：任意 authjs 会话 cookie 前缀（实例前缀可能变化）
    fallback = re.compile(r"(?:^|,\s*)__[^,;]*-authjs\.session-token=([^;,\s]+)", re.IGNORECASE)
    for item in candidates:
        match = fallback.search(item)
        if match:
            return unquote(match.group(1).strip())
    return ""


def extract_session_token_from_cookie_jar(jar: Any) -> str:
    if jar is None:
        return ""
    try:
        for cookie in jar:
            name = str(getattr(cookie, "name", "") or "")
            if name == SESSION_COOKIE_NAME or name.endswith(".session-token"):
                value = str(getattr(cookie, "value", "") or "").strip()
                if value:
                    return unquote(value)
    except Exception:
        pass
    try:
        get_dict = getattr(jar, "get_dict", None)
        if callable(get_dict):
            for key, value in get_dict().items():
                if str(key) == SESSION_COOKIE_NAME or str(key).endswith(".session-token"):
                    return unquote(str(value or "").strip())
    except Exception:
        pass
    try:
        if isinstance(jar, dict):
            for key, value in jar.items():
                if str(key) == SESSION_COOKIE_NAME or str(key).endswith(".session-token"):
                    return unquote(str(value or "").strip())
    except Exception:
        pass
    return ""


def serialize_cookie_jar(jar: Any) -> dict[str, str]:
    """把 cookie jar 序列化为 {name: value}，供落库。"""
    result: dict[str, str] = {}
    if jar is None:
        return result
    try:
        get_dict = getattr(jar, "get_dict", None)
        if callable(get_dict):
            for key, value in get_dict().items():
                if str(key or "").strip():
                    result[str(key)] = unquote(str(value or "").strip())
            if result:
                return result
    except Exception:
        pass
    try:
        if isinstance(jar, dict):
            for key, value in jar.items():
                if str(key or "").strip():
                    result[str(key)] = unquote(str(value or "").strip())
            return result
    except Exception:
        pass
    try:
        for cookie in jar:
            name = str(getattr(cookie, "name", "") or "")
            value = str(getattr(cookie, "value", "") or "").strip()
            if name:
                result[name] = unquote(value)
    except Exception:
        pass
    return result


def build_cookie_header(cookies: dict[str, str] | None) -> str:
    """由落库的 {name: value} 重建 Cookie 请求头。"""
    if not isinstance(cookies, dict):
        return ""
    parts = [f"{k}={v}" for k, v in cookies.items() if str(k or "").strip() and str(v or "").strip()]
    return "; ".join(parts)


def _raise_biz_error(status: int, body: str, context: str) -> None:
    """解析 igly 业务响应错误（body 可能携带 ``code`` 字段）。"""
    text = redact_auth_diagnostic((body or "")[:300])
    code = ""
    try:
        import json as _json

        data = _json.loads(body or "")
        if isinstance(data, dict):
            code = str(data.get("code") or "").strip()
    except Exception:
        pass
    low = text.lower()
    if status == 403 or code == "challenge_failed" or "verification failed" in low:
        raise IglyAuthError(
            f"{context} status {status}: {text}", status_code=status, code=code
        )
    if status in {401, 402} or "unauthorized" in low or "insufficient credit" in low:
        raise IglyAuthError(
            f"{context} status {status}: {text}", status_code=status, code=code
        )
    if status == 409 or code == "email_exists" or "already" in low or "exists" in low:
        raise IglyRequestError(
            f"{context}: {text}", status_code=status or 409, code=code
        )
    raise IglyRequestError(
        f"{context} status {status}: {text}", status_code=status, code=code
    )


def register_email(
    email: str,
    password: str,
    turnstile_token: str,
    *,
    locale: str = DEFAULT_LOCALE,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 40.0,
    session: Any | None = None,
) -> dict[str, Any]:
    """POST /api/email-auth/register → 自动发验证邮件（不返回 token）。

    缺/伪 turnstileToken → 403 challenge_failed；密码<8 → 400 invalid_input；
    邮箱已存在 → code=email_exists（HTTP 200/409）。
    """
    email_text = str(email or "").strip()
    password_text = str(password or "")
    token = str(turnstile_token or "").strip()
    if not email_text or not password_text or not token:
        raise IglyAuthError("email/password/turnstileToken are required", status_code=401)
    headers = browser_headers(base_url)
    headers["content-type"] = "application/json"
    client = session or curl_requests
    try:
        resp = client.post(
            f"{_base(base_url)}/api/email-auth/register",
            headers=headers,
            json={
                "email": email_text,
                "password": password_text,
                "locale": str(locale or DEFAULT_LOCALE),
                "turnstileToken": token,
            },
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise IglyUpstreamTemporary(
            f"register network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        _raise_biz_error(resp.status_code, resp.text or "", "register")
    try:
        data = resp.json()
    except Exception:
        data = {}
    if isinstance(data, dict) and str(data.get("code") or "") == "email_exists":
        raise IglyRequestError(
            f"register: email_exists {redact_auth_diagnostic(str(data)[:200])}",
            status_code=409,
            code="email_exists",
        )
    return data if isinstance(data, dict) else {}


def verify_email_link(
    token: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
    session: Any | None = None,
) -> str:
    """GET /api/email-auth/verify?token=<TOKEN>（仅 GET，不跟随 307）。

    返回响应 Location 头（如 ``https://igly.ai/home?emailVerified=true``）；
    网络错误抛 IglyUpstreamTemporary；非 3xx 抛 IglyRequestError。
    """
    token_text = str(token or "").strip()
    if not token_text:
        raise IglyAuthError("verify token required", status_code=401)
    # token 来自邮件里的激活链接，本身已是 URL 编码态；unquote 后再裸拼会把 %2B→+（query 里 + = 空格）弄坏
    url = f"{_base(base_url)}/api/email-auth/verify?token={token_text}"
    headers = browser_headers(base_url)
    headers["referer"] = f"{_base(base_url)}/zh-CN"
    client = session or curl_requests
    try:
        resp = client.get(
            url,
            headers=headers,
            timeout=timeout,
            impersonate=IMPERSONATE,
            allow_redirects=False,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise IglyUpstreamTemporary(
            f"verify-email network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        _raise_biz_error(resp.status_code, resp.text or "", "verify-email")
    location = str(resp.headers.get("location") or resp.headers.get("Location") or "").strip()
    if not location and resp.status_code in {301, 302, 303, 307, 308}:
        # 成功/失败都是 307，区别在 location 的 emailVerified 取值；
        # 3xx 却丢 location 头时无法判定激活结果，一律按失败处理，绝不当作成功。
        raise IglyAuthError(
            f"verify-email: redirect {resp.status_code} without location header",
            status_code=resp.status_code,
        )
    return location


def email_verified_from_location(location: str) -> bool:
    """从 verify 的 Location 判定激活是否成功。"""
    text = str(location or "").strip()
    if not text:
        return False
    try:
        query = parse_qs(urlparse(text).query)
    except Exception:
        query = {}
    value = (query.get("emailVerified") or [""])[0]
    if not value:
        return False
    return str(value).strip().lower() not in {"invalid", "false", "0", "failed"}


def get_csrf(
    session: Any,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> str:
    """GET /api/auth/csrf → csrfToken；cookie 由 session 自动持有。"""
    if session is None:
        raise IglyAuthError("session required", status_code=401)
    headers = browser_headers(base_url)
    headers["referer"] = f"{_base(base_url)}/zh-CN"
    try:
        resp = session.get(
            f"{_base(base_url)}/api/auth/csrf",
            headers=headers,
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise IglyUpstreamTemporary(
            f"get-csrf network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        _raise_biz_error(resp.status_code, resp.text or "", "get-csrf")
    try:
        data = resp.json()
    except Exception as exc:
        raise IglyRequestError(
            f"get-csrf decode: {redact_auth_diagnostic((resp.text or '')[:200])}"
        ) from exc
    token = ""
    if isinstance(data, dict):
        token = str(data.get("csrfToken") or "").strip()
    if not token:
        raise IglyAuthError(
            f"get-csrf: no csrfToken {redact_auth_diagnostic(str(data)[:200])}",
            status_code=401,
        )
    return token


def login_credentials(
    email: str,
    password: str,
    turnstile_token: str,
    csrf_token: str,
    *,
    callback_url: str = DEFAULT_CALLBACK_URL,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 40.0,
    session: Any | None = None,
) -> str:
    """POST /api/auth/callback/credentials（form）→ session_token。

    成功 → 302 到 callbackUrl 并设置 ``__Secure-authjs.session-token``；
    失败 → 302 /api/auth/signin?error=CredentialsSignin。
    返回从 cookie jar 抽出的会话 token；空串表示登录失败。
    """
    email_text = str(email or "").strip()
    password_text = str(password or "")
    token = str(turnstile_token or "").strip()
    csrf = str(csrf_token or "").strip()
    if not email_text or not password_text or not token or not csrf:
        raise IglyAuthError("email/password/turnstileToken/csrfToken required", status_code=401)
    headers = browser_headers(base_url)
    headers["content-type"] = "application/x-www-form-urlencoded"
    headers["referer"] = f"{_base(base_url)}/zh-CN"
    form = {
        "email": email_text,
        "password": password_text,
        "turnstileToken": token,
        "csrfToken": csrf,
        "redirect": "true",
        "callbackUrl": str(callback_url or DEFAULT_CALLBACK_URL),
    }
    client = session or curl_requests
    try:
        resp = client.post(
            f"{_base(base_url)}/api/auth/callback/credentials",
            headers=headers,
            data=form,
            timeout=timeout,
            impersonate=IMPERSONATE,
            allow_redirects=False,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise IglyUpstreamTemporary(
            f"login network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        _raise_biz_error(resp.status_code, resp.text or "", "login")
    location = str(resp.headers.get("location") or resp.headers.get("Location") or "").strip()
    if location and "error=" in location:
        raise IglyAuthError(f"login failed: {location}", status_code=401)
    session_token = extract_session_token_from_headers(resp.headers)
    if not session_token:
        session_token = extract_session_token_from_cookie_jar(getattr(resp, "cookies", None))
    if not session_token and session is not None:
        session_token = extract_session_token_from_cookie_jar(getattr(session, "cookies", None))
    return session_token or ""
