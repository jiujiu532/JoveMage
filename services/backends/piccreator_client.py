"""piccreator.ai 客户端：余额查询。

余额内嵌于 better-auth 会话的 ``user.credits``（research/credits-and-api.md）：
  GET /api/auth/get-session?disableCookieCache=true
  → {session:{...}, user:{..., credits:N, ...}}

无需单独余额端点；复用 piccreator_auth.get_session 即可。
"""

from __future__ import annotations

from services.backends.piccreator_auth import get_session
from services.backends.piccreator_constants import DEFAULT_BASE_URL
from services.backends.piccreator_errors import PicCreatorAuthError


def get_credits(
    session_token: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> int:
    """GET /api/auth/get-session → ``user.credits``（总可用积分）。

    session 无效/过期时抛 ``PicCreatorAuthError``（区别于"0 积分"的合法值）；
    网络错误由 ``get_session`` 抛 ``PicCreatorUpstreamTemporary`` 透传。
    """
    token = str(session_token or "").strip()
    if not token:
        raise PicCreatorAuthError("session token required", status_code=401)
    data = get_session(
        token,
        base_url=base_url,
        proxy=proxy,
        timeout=timeout,
    )
    if not isinstance(data, dict) or not data.get("session"):
        raise PicCreatorAuthError("invalid session", status_code=401)
    user = data.get("user")
    if isinstance(user, dict):
        try:
            return max(0, int(user.get("credits") or 0))
        except (TypeError, ValueError):
            pass
    return 0
