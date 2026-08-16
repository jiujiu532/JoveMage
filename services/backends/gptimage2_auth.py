"""gptimage2.ai better-auth：sign-up/email + email-otp + 建 API key。

注册链路（已实测）：
  POST /api/auth/sign-up/email {name,email,password}
  POST /api/auth/email-otp/send-verification-otp {email,type:"email-verification"}
  POST /api/auth/email-otp/verify-email {email,otp} → session cookie
  POST /api/keys {name}（需 session）→ {key: "gptim_..."}（明文一次性）
"""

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
    Gptimage2AuthError,
    Gptimage2UpstreamTemporary,
)
from utils.diagnostics import redact_auth_diagnostic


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
    # 兜底：cookie 名以 .session_token 结尾即认（better-auth 实例前缀可能变化）
    fallback = re.compile(r"(?:^|,\s*)[^\s,;]+\.session_token=([^;,\s]+)", re.IGNORECASE)
    for item in candidates:
        match = fallback.search(item)
        if match:
            return unquote(match.group(1).strip())
    return ""


def extract_session_token_from_cookie_jar(jar: Any, base_url: str = DEFAULT_BASE_URL) -> str:
    del base_url
    if jar is None:
        return ""
    try:
        for cookie in jar:
            name = str(getattr(cookie, "name", "") or "")
            if name == SESSION_COOKIE_NAME or name.endswith(".session_token"):
                value = str(getattr(cookie, "value", "") or "").strip()
                if value:
                    return unquote(value)
    except Exception:
        pass
    try:
        if isinstance(jar, dict):
            for key, value in jar.items():
                if str(key) == SESSION_COOKIE_NAME or str(key).endswith(".session_token"):
                    return unquote(str(value or "").strip())
        get_dict = getattr(jar, "get_dict", None)
        if callable(get_dict):
            for key, value in get_dict().items():
                if str(key) == SESSION_COOKIE_NAME or str(key).endswith(".session_token"):
                    return unquote(str(value or "").strip())
    except Exception:
        pass
    return ""


def serialize_cookie_jar(jar: Any) -> dict[str, str]:
    """把 cookie jar 序列化为 {name: value}，供落库。"""
    result: dict[str, str] = {}
    if jar is None:
        return result
    # curl_cffi Cookies：get_dict() 是最稳的取法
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


def sign_up_email(
    email: str,
    password: str,
    *,
    name: str | None = None,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 40.0,
    session: Any | None = None,
) -> Any:
    """POST /api/auth/sign-up/email。"""
    email_text = str(email or "").strip()
    password_text = str(password or "")
    if not email_text or not password_text:
        raise Gptimage2AuthError("email and password are required", status_code=401)
    display = str(name or "").strip() or email_text.split("@", 1)[0]
    headers = browser_headers(base_url)
    headers["content-type"] = "application/json"
    headers["referer"] = f"{_base(base_url)}/sign-up"
    client = session or curl_requests
    try:
        resp = client.post(
            f"{_base(base_url)}/api/auth/sign-up/email",
            headers=headers,
            json={"name": display, "email": email_text, "password": password_text},
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise Gptimage2UpstreamTemporary(
            f"sign-up/email network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        body = redact_auth_diagnostic((resp.text or "")[:300])
        raise Gptimage2AuthError(
            f"sign-up/email failed: {resp.status_code} {body}",
            status_code=resp.status_code,
        )
    return resp


def send_verification_otp(
    email: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
    session: Any | None = None,
) -> Any:
    """POST /api/auth/email-otp/send-verification-otp。"""
    email_text = str(email or "").strip()
    if not email_text:
        raise Gptimage2AuthError("email is required", status_code=401)
    headers = browser_headers(base_url)
    headers["content-type"] = "application/json"
    client = session or curl_requests
    try:
        resp = client.post(
            f"{_base(base_url)}/api/auth/email-otp/send-verification-otp",
            headers=headers,
            json={"email": email_text, "type": "email-verification"},
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise Gptimage2UpstreamTemporary(
            f"send-verification-otp network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        body = redact_auth_diagnostic((resp.text or "")[:300])
        raise Gptimage2AuthError(
            f"send-verification-otp failed: {resp.status_code} {body}",
            status_code=resp.status_code,
        )
    return resp


def verify_email_otp(
    email: str,
    otp: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
    session: Any | None = None,
) -> str:
    """POST /api/auth/email-otp/verify-email → session_token。"""
    email_text = str(email or "").strip()
    otp_text = str(otp or "").strip()
    if not email_text or not otp_text:
        raise Gptimage2AuthError("email and otp are required", status_code=401)
    headers = browser_headers(base_url)
    headers["content-type"] = "application/json"
    client = session or curl_requests
    try:
        resp = client.post(
            f"{_base(base_url)}/api/auth/email-otp/verify-email",
            headers=headers,
            json={"email": email_text, "otp": otp_text},
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise Gptimage2UpstreamTemporary(
            f"verify-email network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        body = redact_auth_diagnostic((resp.text or "")[:300])
        raise Gptimage2AuthError(
            f"verify-email failed: {resp.status_code} {body}",
            status_code=resp.status_code,
        )
    token = extract_session_token_from_headers(resp.headers)
    if not token:
        token = extract_session_token_from_cookie_jar(getattr(resp, "cookies", None), base_url)
    if not token and session is not None:
        token = extract_session_token_from_cookie_jar(getattr(session, "cookies", None), base_url)
    return token or ""


def create_api_key(
    session_token: str,
    *,
    name: str = "jovemage",
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
    session: Any | None = None,
) -> str:
    """POST /api/keys {name}（需 session）→ 明文 key（一次性）。"""
    token = str(session_token or "").strip()
    if not token:
        raise Gptimage2AuthError("session_token is required to create api key", status_code=401)
    headers = auth_headers(token, base_url=base_url)
    client = session or curl_requests
    try:
        resp = client.post(
            f"{_base(base_url)}/api/keys",
            headers=headers,
            json={"name": str(name or "jovemage").strip() or "jovemage"},
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise Gptimage2UpstreamTemporary(
            f"create api key network error: {exc}", error_type="network"
        ) from exc
    if resp.status_code >= 400:
        body = redact_auth_diagnostic((resp.text or "")[:300])
        raise Gptimage2AuthError(
            f"create api key failed: {resp.status_code} {body}",
            status_code=resp.status_code,
        )
    try:
        data = resp.json()
    except Exception as exc:
        raise Gptimage2AuthError(
            f"create api key: invalid json {redact_auth_diagnostic((resp.text or '')[:200])}",
            status_code=resp.status_code,
        ) from exc
    # 实测：{"key": {"secret": "gpi2_o_..."}}；明文只在创建时返回一次
    key = ""
    if isinstance(data, dict):
        node = data.get("key")
        if isinstance(node, dict):
            key = str(node.get("secret") or node.get("key") or "").strip()
        if not key:
            key = str(
                data.get("secret") or data.get("api_key") or data.get("apiKey")
                or (data.get("data") or {}).get("secret") or ""
            ).strip()
        if not key and isinstance(node, str):
            key = node.strip()
    if not key:
        raise Gptimage2AuthError(
            f"create api key: no key in response {redact_auth_diagnostic(str(data)[:200])}",
            status_code=resp.status_code,
        )
    return key
