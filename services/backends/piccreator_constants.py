"""piccreator.ai 共享常量与 headers/proxy 工具。

better-auth 会话 cookie（``__Secure-better-auth.session_token``），与 vivify 同
生态；Turnstile 为自适应/managed 模式，token 经 **header** ``X-Turnstile-Token``
传递（非 body）。余额从 ``/api/auth/get-session`` 的 ``user.credits`` 读取。

参考：vivify_constants.py / igly_constants.py；实测见
.trellis/tasks/08-17-piccreator-channel/research/{registration-flow,turnstile-config,credits-and-api}.md
"""

from __future__ import annotations

from typing import Any

DEFAULT_BASE_URL = "https://piccreator.ai"
# better-auth 登录/注册成功后设置的会话 cookie（JWT 策略，30 天）
SESSION_COOKIE_NAME = "__Secure-better-auth.session_token"

DEFAULT_USER_AGENT = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
    "(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)
DEFAULT_SEC_CH_UA = (
    '"Google Chrome";v="131", "Chromium";v="131", "Not_A Brand";v="24"'
)
IMPERSONATE = "chrome131"

# Cloudflare Turnstile：sitekey/action 见 research/turnstile-config.md（双源确认）
# 模式：自适应/managed——真实浏览器 signup-policy=true 强制，curl/curl_cffi 当前放行。
TURNSTILE_SITEKEY = "0x4AAAAAADzSCIP_MZPfySr2"
TURNSTILE_ACTION_SIGNUP = "signup"
TURNSTILE_PAGE_URL = "https://piccreator.ai/auth/signup"
# token 注入位置：请求 header（不是 body 字段，与 vivify 的 cf-turnstile-response 不同）
TURNSTILE_TOKEN_HEADER = "X-Turnstile-Token"

# 新号实测 credits: 0（前端营销默认 20 只是未登录时的展示值）
INITIAL_CREDITS = 0
DEFAULT_CALLBACK_URL = "/"

CHANNEL_ID = "piccreator"
CHANNEL_PREFIX = "piccreator-"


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
        "referer": f"{origin}/auth/signup",
        "accept": "application/json",
        "accept-language": "en-US,en;q=0.9",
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
