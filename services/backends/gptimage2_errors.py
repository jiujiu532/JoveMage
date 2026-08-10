"""gptimage2.im 上游错误分类，供 client 与编排层映射。

对应 Go 客户端 BizError / 网络错误：
- insufficient credits → 积分耗尽（可换号）
- no auth / 401 → 鉴权失效（可换号）
- 5xx / 网络 → 上游临时错误（可换号）
- 其它 4xx / 业务失败 → 请求错误（换号无用）
"""

from __future__ import annotations


class GptImage2Error(Exception):
    """gptimage2 渠道异常基类。"""

    def __init__(
        self,
        message: str,
        *,
        status_code: int | None = None,
        error_type: str = "",
        user_message: str = "",
        upstream_id: str | None = None,
        code: int | None = None,
    ) -> None:
        super().__init__(message)
        self.status_code = status_code
        self.error_type = str(error_type or "").strip().lower()
        self.user_message = (
            str(user_message or "").strip() or str(message or "").strip()
        )
        self.upstream_id = str(upstream_id or "").strip() or None
        self.code = code


class GptImage2CreditsExhausted(GptImage2Error):
    """账号积分不足 → 对外 429。"""


class GptImage2AuthError(GptImage2Error):
    """session 失效 / 未登录。"""


class GptImage2UpstreamTemporary(GptImage2Error):
    """上游临时错误（5xx / 网络），可重试。"""


class GptImage2RequestError(GptImage2Error):
    """其它 4xx / 业务失败，换号通常无用。"""


RETRYABLE_STATUS_CODES = {429, 500, 502, 503, 504}


def is_retryable_status(status: int) -> bool:
    code = int(status or 0)
    return code in RETRYABLE_STATUS_CODES or code >= 500


def is_rotatable_error(e: Exception) -> bool:
    return isinstance(
        e,
        (
            GptImage2CreditsExhausted,
            GptImage2AuthError,
            GptImage2UpstreamTemporary,
        ),
    )


def classify_biz_message(message: str, *, code: int | None = None) -> GptImage2Error:
    """按上游 message / code 分类业务错误。"""
    text = str(message or "").strip()
    low = text.lower()
    if "insufficient credit" in low or "not enough credit" in low or "credits" in low and "insufficient" in low:
        return GptImage2CreditsExhausted(
            text or "insufficient credits",
            status_code=429,
            error_type="insufficient_quota",
            code=code,
        )
    if "no auth" in low or "unauthorized" in low or "not authenticated" in low or "session" in low and "invalid" in low:
        return GptImage2AuthError(
            text or "no auth",
            status_code=401,
            error_type="authentication_error",
            code=code,
        )
    return GptImage2RequestError(
        text or "upstream error",
        status_code=400,
        error_type="invalid_request_error",
        code=code,
    )
