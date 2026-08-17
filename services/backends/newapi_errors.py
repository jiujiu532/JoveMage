"""new-api 控制面 / 推理面统一错误分类（ELSS / ToksHub 等 DevToks 系站点共享）。

对照 vivify_errors 与参考项目 grok-fireworks-reg 的 BizError 语义：
- 控制面信封 {success, message, data}：success=false 即业务失败
- 推理面信封 OpenAI 风格 {error: {message, type, ...}}：HTTP 4xx/5xx 触发
- 429 / insufficient quota → NewApiCreditsExhausted（可换号）
- 401/403 / 登录失败 → NewApiAuthError（鉴权失效，可换号）
- 5xx / 网络 / rate_limit → NewApiUpstreamTemporary（可重试换号）
- 其余 4xx / 业务失败（验证码错、敏感词等）→ NewApiRequestError（换号无用）

不要在渠道模块里直接抛裸 Exception；统一走这里，编排层用
is_rotatable_error() 决定是否换号。
"""

from __future__ import annotations


class NewApiError(Exception):
    """new-api 渠道异常基类。"""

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


class NewApiCreditsExhausted(NewApiError):
    """账号 quota/credits 不足 → 对外 429（可换号）。"""


class NewApiAuthError(NewApiError):
    """控制面登录/会话失效、sk 无效 → 401/403（可换号）。"""


class NewApiUpstreamTemporary(NewApiError):
    """上游临时错误（5xx / 网络 / rate_limit），可重试换号。"""


class NewApiRequestError(NewApiError):
    """其它 4xx / 业务失败（验证码错误、敏感词、参数错），换号通常无用。"""


class NewApiNeedTurnstile(NewApiError):
    """上游要求 Turnstile 但本配置无可用求解器/令牌。"""


RETRYABLE_STATUS_CODES = {429, 500, 502, 503, 504}


def is_retryable_status(status: int) -> bool:
    code = int(status or 0)
    return code in RETRYABLE_STATUS_CODES or code >= 500


def is_rotatable_error(e: Exception) -> bool:
    """这个异常是否值得换号重试。"""
    return isinstance(
        e,
        (
            NewApiCreditsExhausted,
            NewApiAuthError,
            NewApiUpstreamTemporary,
        ),
    )


def classify_biz_message(message: str, *, code: int | None = None) -> NewApiError:
    """按上游 message / code 分类业务错误（控制面信封 + 推理面 error 共用）。"""
    text = str(message or "").strip()
    low = text.lower()

    # —— quota / credits 不足 ——
    if (
        "insufficient" in low and ("quota" in low or "credit" in low)
    ) or "not enough quota" in low or "no enough quota" in low:
        return NewApiCreditsExhausted(
            text or "insufficient quota",
            status_code=429,
            error_type="insufficient_quota",
            code=code,
        )

    # —— 验证码 / 参数类业务错误 ——
    if (
        "verification code" in low
        or "verify code" in low
        or "code error" in low
        or "code is wrong" in low
        or "invalid verification" in low
        or "验证码" in low
        or "invalid parameter" in low
        or "invalid input" in low
        or "sensitive" in low
        or "敏感" in low
    ):
        return NewApiRequestError(
            text or "invalid request",
            status_code=400,
            error_type="invalid_request_error",
            code=code,
        )

    # —— 登录 / 鉴权 ——
    if (
        "username or password" in low
        or "wrong password" in low
        or "password is wrong" in low
        or "banned" in low
        or "not logged" in low
        or "unauthorized" in low
        or "authentication" in low
        or "invalid token" in low
        or "no auth" in low
    ):
        return NewApiAuthError(
            text or "authentication failed",
            status_code=401,
            error_type="authentication_error",
            code=code,
        )

    # —— 限流 / 临时 ——
    if (
        "rate limit" in low
        or "too many requests" in low
        or "busy" in low
        or "try again later" in low
    ):
        return NewApiUpstreamTemporary(
            text or "rate limited",
            status_code=429,
            error_type="rate_limit_error",
            code=code,
        )

    return NewApiRequestError(
        text or "upstream error",
        status_code=400,
        error_type="invalid_request_error",
        code=code,
    )
