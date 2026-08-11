"""ChatGPT 探活适配器：复用 get_user_info 远程确认口径，只返回四态。

内核对齐 AccountService.fetch_remote_info：
- access_token 快过期时机会性 refresh；
- OpenAIBackendAPI.get_user_info 探活；
- InvalidAccessTokenError → force refresh 重试一次，仍 invalid → INVALID；
- 拿到 user_info 后按图片额度判 ok/exhausted（quota==0 且非 unknown → exhausted）；
- 网络/TLS/5xx 等其它异常 → UNREACHABLE。

红线：不调用 handle_invalid_token / delete_accounts / update_account——
删除与打标交给系统侧策略。
"""

from __future__ import annotations

from typing import Any, Callable

from services.channels.probe import BaseProbe, ProbeOutcome


class ChatGPTProbe(BaseProbe):
    """ChatGPT 特化探活。"""

    def __init__(
        self,
        *,
        account_service: Any | None = None,
        backend_factory: Callable[[str], Any] | None = None,
    ) -> None:
        # 可注入，便于单测 mock；生产走全局单例
        self._account_service = account_service
        self._backend_factory = backend_factory

    def _svc(self) -> Any:
        if self._account_service is not None:
            return self._account_service
        from services.account_service import account_service

        return account_service

    def _open_backend(self, access_token: str) -> Any:
        if self._backend_factory is not None:
            return self._backend_factory(access_token)
        from services.openai_backend_api import OpenAIBackendAPI

        return OpenAIBackendAPI(access_token)

    def probe(self, account: dict) -> str:
        if not isinstance(account, dict):
            return ProbeOutcome.INVALID

        access_token = str(account.get("access_token") or "").strip()
        if not access_token:
            return ProbeOutcome.INVALID

        from services.openai_backend_api import InvalidAccessTokenError

        svc = self._svc()
        active_token = access_token

        # preflight：JWT 可解析且临近过期时机会性续期（与 fetch_remote_info 一致）
        try:
            remaining = svc._token_expires_in(access_token)
            skew = getattr(svc, "_ACCESS_TOKEN_REFRESH_SKEW_SECONDS", 0)
            if remaining is not None and remaining <= skew:
                refreshed = svc.refresh_access_token(
                    access_token, event="chatgpt_probe:preflight"
                )
                if refreshed:
                    active_token = refreshed
        except Exception:
            active_token = access_token

        try:
            with self._open_backend(active_token) as backend:
                result = backend.get_user_info()
        except InvalidAccessTokenError:
            # force refresh 后重试一次
            try:
                refreshed_token = svc.refresh_access_token(
                    active_token,
                    force=True,
                    event="chatgpt_probe:invalid_access_token",
                )
            except Exception:
                refreshed_token = ""
            if not refreshed_token or refreshed_token == active_token:
                return ProbeOutcome.INVALID
            try:
                with self._open_backend(refreshed_token) as backend:
                    result = backend.get_user_info()
            except InvalidAccessTokenError:
                return ProbeOutcome.INVALID
            except Exception:
                return ProbeOutcome.UNREACHABLE
        except Exception:
            # 网络/TLS/5xx 等：连不上，不判废
            return ProbeOutcome.UNREACHABLE

        return self._outcome_from_user_info(result)

    @staticmethod
    def _outcome_from_user_info(result: dict | None) -> str:
        """沿用 get_user_info 的图片额度口径：unknown 不判 exhausted。"""
        if not isinstance(result, dict):
            return ProbeOutcome.UNREACHABLE
        # 上游已给 status 时优先信任
        status = str(result.get("status") or "").strip()
        if status == "限流":
            return ProbeOutcome.EXHAUSTED
        if status == "异常":
            return ProbeOutcome.INVALID
        if result.get("image_quota_unknown"):
            return ProbeOutcome.OK
        try:
            quota = int(float(result.get("quota")))
        except (OverflowError, TypeError, ValueError):
            # 额度不可解析：当 ok（有鉴权成功的 user_info），避免误 exhausted
            return ProbeOutcome.OK
        if quota == 0:
            return ProbeOutcome.EXHAUSTED
        return ProbeOutcome.OK


chatgpt_probe = ChatGPTProbe()

# 模块加载即向注册表登记（惰性：仅当 get_probe("chatgpt") 引导到本模块时执行）
from services.channels.registry import register_probe  # noqa: E402

register_probe("chatgpt", chatgpt_probe)
