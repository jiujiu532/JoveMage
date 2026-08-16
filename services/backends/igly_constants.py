"""igly.ai 共享常量与 headers/proxy 工具。

Auth.js v5 会话 cookie（``__Secure-authjs.session-token``）+ Cloudflare Turnstile 强校验；
余额走 tRPC ``credits.getBalance``。参考 gptimage2_constants.py / vivify_constants.py。
"""

from __future__ import annotations

from typing import Any

DEFAULT_BASE_URL = "https://igly.ai"
# 登录成功后 Auth.js v5 设置的会话 cookie（JWT 策略）
SESSION_COOKIE_NAME = "__Secure-authjs.session-token"
# Auth.js v5 的 CSRF cookie（登录前置 /api/auth/csrf 时设置）
CSRF_COOKIE_NAME = "__Host-authjs.csrf-token"

DEFAULT_USER_AGENT = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
    "(KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"
)
DEFAULT_SEC_CH_UA = (
    '"Not:A-Brand";v="99", "Google Chrome";v="145", "Chromium";v="145"'
)
IMPERSONATE = "chrome124"

# Cloudflare Turnstile：sitekey/action 见 research/auth.md（已实测）
TURNSTILE_SITEKEY = "0x4AAAAAAD9joh5IYgpZtFVH"
TURNSTILE_ACTION_SIGNUP = "auth-signup"
TURNSTILE_ACTION_SIGNIN = "auth-signin"
TURNSTILE_PAGE_URL = "https://igly.ai/zh-CN"

# 注册页文案实测：邮箱验证后每天 20 点数（research/credits.md）
INITIAL_CREDITS = 20

DEFAULT_LOCALE = "zh-CN"
DEFAULT_CALLBACK_URL = "https://igly.ai/home"

CHANNEL_ID = "igly"
CHANNEL_PREFIX = "igly-"


def proxy_mapping(proxy: str | None) -> dict[str, str] | None:
    text = str(proxy or "").strip()
    if not text:
        return None
    return {"http": text, "https": text}


def browser_headers(base_url: str = DEFAULT_BASE_URL) -> dict[str, str]:
    origin = str(base_url or DEFAULT_BASE_URL).rstrip("/")
    return {
        "user-agent": DEFAULT_USER_AGENT,
        "origin": origin,
        "referer": f"{origin}/zh-CN",
        "accept": "application/json",
        "accept-language": "zh-CN,zh;q=0.9,en;q=0.8",
        "sec-ch-ua": DEFAULT_SEC_CH_UA,
        "sec-ch-ua-mobile": "?0",
        "sec-ch-ua-platform": '"Windows"',
        "sec-fetch-site": "same-origin",
        "sec-fetch-mode": "cors",
        "sec-fetch-dest": "empty",
    }


def session_cookie_header(session_token: str) -> str:
    token = str(session_token or "").strip()
    if not token:
        return ""
    return f"{SESSION_COOKIE_NAME}={token}"


def auth_headers(
    session_token: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    content_type: str | None = "application/json",
    extra: dict[str, str] | None = None,
) -> dict[str, str]:
    """会话 cookie 认证头（登录后阶段用）。"""
    headers = browser_headers(base_url)
    cookie = session_cookie_header(session_token)
    if cookie:
        headers["cookie"] = cookie
    if content_type is not None:
        headers["content-type"] = content_type
    if extra:
        headers.update(extra)
    return headers


def proxy_kwargs(proxy: str | None) -> dict[str, Any]:
    mapping = proxy_mapping(proxy)
    return {"proxies": mapping} if mapping else {}
