"""gptimage2.ai 共享常量与 headers/proxy 工具。

参考 vivify_constants.py，但凭证从 session cookie 换成 Bearer API key。
"""

from __future__ import annotations

from typing import Any

DEFAULT_BASE_URL = "https://gptimage2.ai"
# 实测：GPT Image 2 的 better-auth 实例 cookie 前缀是 lumen，不是 better-auth。
SESSION_COOKIE_NAME = "__Secure-lumen.session_token"
SESSION_DATA_COOKIE_NAME = "__Secure-lumen.session_data"

DEFAULT_USER_AGENT = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
    "(KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"
)
DEFAULT_SEC_CH_UA = (
    '"Not:A-Brand";v="99", "Google Chrome";v="145", "Chromium";v="145"'
)
IMPERSONATE = "chrome124"

# 新号赠送 10 积分 = 1 张图（text-to-image）
INITIAL_CREDITS = 10
CREDIT_COST = 10  # 恒定 10/张，不分分辨率档

DEFAULT_MODEL = "gpt-image-2"
CHANNEL_PREFIX = "gptimage2-"
DEFAULT_CHANNEL_MODEL = "gptimage2-gpt-image-2"

# 对外模型 id → 上游 mode/参数（待 e2e 确认）
MODEL_GPT_IMAGE_2 = "gptimage2-gpt-image-2"
MODEL_GPT_IMAGE_2_THINKING = "gptimage2-gpt-image-2-thinking"
MODEL_GPT_IMAGE_2_4K = "gptimage2-gpt-image-2-4k"

CHANNEL_ID = "gptimage2"

# 默认比例
DEFAULT_RATIO = "1:1"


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
        "referer": f"{origin}/docs/api",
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
    """Session-cookie 认证头（注册/建 key 阶段用）。"""
    headers = browser_headers(base_url)
    cookie = session_cookie_header(session_token)
    if cookie:
        headers["cookie"] = cookie
    if content_type is not None:
        headers["content-type"] = content_type
    if extra:
        headers.update(extra)
    return headers


def api_key_headers(
    api_key: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    content_type: str | None = "application/json",
) -> dict[str, str]:
    """Bearer API key 认证头（生成阶段用）。"""
    headers = browser_headers(base_url)
    key = str(api_key or "").strip()
    if key:
        headers["authorization"] = f"Bearer {key}"
    if content_type is not None:
        headers["content-type"] = content_type
    return headers


def proxy_kwargs(proxy: str | None) -> dict[str, Any]:
    mapping = proxy_mapping(proxy)
    return {"proxies": mapping} if mapping else {}
