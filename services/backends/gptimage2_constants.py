"""gptimage2.im 共享常量与 headers/proxy 工具。"""

from __future__ import annotations

from typing import Any

DEFAULT_BASE_URL = "https://gptimage2.im"
SESSION_COOKIE_NAME = "__Secure-better-auth.session_token"

DEFAULT_USER_AGENT = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
    "(KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"
)
DEFAULT_SEC_CH_UA = (
    '"Not:A-Brand";v="99", "Google Chrome";v="145", "Chromium";v="145"'
)
IMPERSONATE = "chrome124"

# gpt-image-2 积分：base * n * (high?2:1) * (4K?2:1)；2K medium = 5
DEFAULT_CREDITS_BASE = 5
DEFAULT_RESOLUTION = "2K"
DEFAULT_QUALITY = "medium"
DEFAULT_SIZE = "1:1"
DEFAULT_UPSTREAM_MODEL = "gpt-image-2"
DEFAULT_CHANNEL_MODEL = "gptimage2-gpt-image-2"

CHANNEL_ID = "gptimage2"
PROVIDER = "evolink"
MEDIA_TYPE = "image"
SCENE_TEXT = "text-to-image"
SCENE_IMAGE = "image-to-image"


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
        "referer": f"{origin}/zh/ai-image-generator",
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
