"""newapi 共享渠道（elss / tokshub）图像编排：选号占槽 → generate/edit → 下载重托管 → finalize/账本/熔断。

- 上游为 OpenAI 兼容 new-api：/v1/images/generations + /v1/images/edits，响应 ``data[].url``（CDN）。
  **关键红线：绝不透传 CDN URL**——必须下载为 bytes → base64 → ``format_image_result`` 重托管成本站。
- 仅 image / edit；text / video 不接（文本走 ChatGPT 主航道，视频走 firefly）。
- 本模块所有函数运行在线程池 worker 内（curl_cffi 同步阻塞）。
- 账户选号返回 access_token（即 sk key），直接作为推理 Bearer；session_token/JWT 不参与推理。
- ``services.backends.newapi_catalog`` 假设由旁路提供（延迟 import，缺模块报明确错误，不阻塞启动）。
"""

from __future__ import annotations

import base64
import re
import time
from concurrent.futures import ThreadPoolExecutor, as_completed
from datetime import datetime, timezone
from typing import Any, Callable, Iterator

from services.account_service import ImageAccountSelectionError, account_service
from services.backends.newapi_errors import (
    NewApiAuthError,
    NewApiCreditsExhausted,
    NewApiRequestError,
    NewApiUpstreamTemporary,
)
from services.channel_usage_service import channel_usage_service
from services.channels.runtime import (
    is_channel_open,
    record_channel_failure,
    record_channel_success,
)
from services.image_failure import ImageFailure, classify_image_exception, image_failure
from services.protocol.conversation import (
    _monitor_image_stage,
    _raise_if_request_cancelled,
    format_image_result,
    image_stream_error_message,
)
from services.protocol.conversation_types import (
    ConversationRequest,
    ImageGenerationError,
    ImageOutput,
)
from services.request_cancel_service import RequestCancelledError
from utils.diagnostics import diagnostic_excerpt
from utils.log import logger

# 共享编排的两条 newapi 渠道
NEWAPI_CHANNELS: tuple[str, ...] = ("elss", "tokshub")

# 对外默认上游模型（catalog resolve 出 upstream_model 之前兜底）
DEFAULT_UPSTREAM_MODEL = "gpt-image-2"

# 参考图上限（与其它旁路渠道对齐）
_MAX_NEWAPI_REFERENCE_IMAGES = 4
_BASE64_CHARSET_RE = re.compile(r"^[A-Za-z0-9+/=\s]+$")

FinalizeImageSlot = Callable[..., None]
SelectToken = Callable[[set[str]], str]
ExecuteAttempt = Callable[..., list[ImageOutput]]


# ---------------------------------------------------------------------------
# 惰性加载 backends 模块（newapi_catalog 由旁路独立落地，缺模块不阻塞启动）
# ---------------------------------------------------------------------------


def _load_newapi_client():
    """返回 newapi_client 模块；缺模块时抛明确 ImageGenerationError。"""
    try:
        from services.backends import newapi_client
    except Exception as exc:
        raise ImageGenerationError(
            "newapi channel backend is not installed (services.backends.newapi_client missing)",
            status_code=503,
            error_type="server_error",
            code="upstream_unavailable",
        ) from exc
    return newapi_client


def _load_newapi_catalog():
    """返回 newapi_catalog 模块；缺模块时抛明确 ImageGenerationError。"""
    try:
        from services.backends import newapi_catalog
    except Exception as exc:
        raise ImageGenerationError(
            "newapi channel catalog is not installed (services.backends.newapi_catalog missing)",
            status_code=503,
            error_type="server_error",
            code="upstream_unavailable",
        ) from exc
    return newapi_catalog


def _channel_cfg_value(channel: str, key: str, default: Any = None) -> Any:
    """读渠道私有配置 channels.<id>.<key>；读失败安全回落默认。"""
    try:
        from services.config import config

        return config.channel_config_value(channel, key, default)
    except Exception:
        return default


def _newapi_channel_enabled(channel: str) -> bool:
    """渠道开关：channels.<id>.enabled 现读；无配置或非真值视为关闭。"""
    value = _channel_cfg_value(channel, "enabled", None)
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return bool(value)
    if isinstance(value, str):
        return value.strip().lower() in {"1", "true", "yes", "on"}
    return False


def _channel_for(request_or_model: object) -> str:
    """模型前缀 → 渠道 id（elss/tokshub）。注册表未登记时也按前缀命中。"""
    model = getattr(request_or_model, "model", request_or_model)
    low = str(model or "").strip().lower()
    for cid in NEWAPI_CHANNELS:
        if low.startswith(f"{cid}-"):
            return cid
    return ""


def is_newapi_channel_model(model: object) -> bool:
    """是否 newapi 共享渠道模型（elss-* / tokshub-* 前缀）。"""
    return bool(_channel_for(model))


# ---------------------------------------------------------------------------
# 账号骨架：选号占槽 → execute → 错误分类/换号/放槽（newapi 版）
# ---------------------------------------------------------------------------


def _local_select_token(channel: str, attempted_tokens: set[str], required_credits: int | None) -> str:
    """本地选号：仅按 source_type 过滤 + RR + 占槽，不做 OpenAI 远程预检。

    newapi 账号的 access_token 即 sk key；不走 fetch_remote_info（那是 ChatGPT 上游专用）。
    """
    return account_service._acquire_next_candidate_token(
        excluded_tokens=attempted_tokens,
        source_type=channel,
        required_credits=required_credits,
    )


def _run_newapi_account_attempts(
    request: ConversationRequest,
    *,
    channel: str,
    index: int,
    total: int,
    execute: ExecuteAttempt,
    max_attempts: int,
    select_token: SelectToken | None = None,
    required_credits: int | None = None,
) -> list[ImageOutput]:
    """newapi 共享骨架：选号占槽 → execute → 错误分类/换号/放槽。

    execute(token, account, finalize) 只保留 generate/download 等差异。
    遵守 image-result-accounting.md 契约：
    - auth 路径 finalize(False) 不带 failure（避免 OpenAI verify）
    - 余额耗尽 report_exhausted + 429，不 finalize（report 内部放槽）
    - 上游临时错误可换号
    - 每次 attempt 记 ledger，失败按 count_circuit 记熔断
    """
    ledger_channel = channel
    ledger_action = "edit" if bool(request.images) else "image"
    evt_result_update = f"{channel}_image_account_result_update_failed"
    evt_slot_release = f"{channel}_image_account_slot_release_failed"
    evt_report_exhausted = f"{channel}_report_exhausted_failed"
    evt_auth_mark = f"{channel}_auth_mark_abnormal_failed"
    evt_quota = f"{channel}_quota_exhausted"
    evt_rotatable = f"{channel}_rotatable_error"
    evt_stream_fail = f"{channel}_image_stream_fail"
    evt_orphan = f"{channel}_image_slot_orphan_release_failed"

    account_email = ""
    attempted_tokens: set[str] = set()
    last_error: Exception | None = None
    attempts = max(1, int(max_attempts or 1))

    if select_token is None:
        select_token = lambda attempted: _local_select_token(  # noqa: E731
            channel, attempted, required_credits
        )

    def _record_ledger(
        *,
        token: str,
        account: dict[str, Any],
        success: bool,
        failure: ImageFailure | None = None,
        quota_consumed: bool | None = None,
        attempt_seq: int | None = None,
        attempt_started: float | None = None,
        upstream_id: str | None = None,
    ) -> None:
        try:
            elapsed_ms = None
            if attempt_started is not None:
                elapsed_ms = int((time.perf_counter() - attempt_started) * 1000)
            uid = str(upstream_id or "").strip() or None
            if not uid and failure is not None:
                uid = str(getattr(failure, "upstream_id", "") or "").strip() or None
            channel_usage_service.record_image_result(
                trace_id=str(request.trace_id or request.call_id or ""),
                channel=ledger_channel,
                account=account if isinstance(account, dict) else {},
                access_token=token,
                action=ledger_action,
                model=str(request.model or ""),
                success=success,
                quota_consumed=quota_consumed,
                failure=failure,
                upstream_id=uid,
                attempt_seq=attempt_seq,
                elapsed_ms=elapsed_ms,
            )
        except Exception as ledger_exc:
            logger.warning({
                "event": "channel_usage_record_failed",
                "channel": ledger_channel,
                "error": diagnostic_excerpt(ledger_exc, 500),
            })

    for attempt in range(1, attempts + 1):
        _raise_if_request_cancelled(request)
        if is_channel_open(ledger_channel):
            raise ImageGenerationError(
                f"{channel} channel temporarily unavailable (circuit open)",
                status_code=503,
                error_type="server_error",
                code="upstream_unavailable",
                account_email=account_email,
            )

        account_wait_started = time.perf_counter()
        image_slot_finalized = False
        token = ""
        try:
            if request.progress_callback:
                request.progress_callback("getting_account")
            _monitor_image_stage(
                request,
                "image_getting_account",
                index=index,
                total=total,
                channel=channel,
                attempt=attempt,
            )
            token = select_token(attempted_tokens)
        except ImageAccountSelectionError as exc:
            _monitor_image_stage(
                request,
                "image_local_rejected",
                local_reason="account_pool",
                status="failed",
                index=index,
                total=total,
                channel=channel,
            )
            raise ImageGenerationError(
                str(exc) or "image generation failed",
                status_code=exc.status_code,
                error_type=exc.error_type,
                code=exc.code,
                account_email=account_email,
            ) from exc
        except RuntimeError as exc:
            raise ImageGenerationError(
                str(exc) or "image generation failed",
                account_email=account_email,
            ) from exc

        if token in attempted_tokens:
            try:
                account_service.release_image_slot(token)
            except Exception:
                pass
            if last_error is None:
                last_error = ImageGenerationError(
                    f"{channel} account pool exhausted after retries",
                    status_code=503,
                    error_type="server_error",
                    code="no_available_account",
                )
            break
        attempted_tokens.add(token)

        account_wait_ms = int((time.perf_counter() - account_wait_started) * 1000)
        account = account_service.get_account(token) or {}
        account_email = str(account.get("email") or "").strip()
        attempt_access_token = token
        attempt_refresh_token = str(account.get("refresh_token") or "").strip()
        attempt_started = time.perf_counter()

        def finalize_image_slot(
            success: bool,
            *,
            failure: ImageFailure | None = None,
            quota_consumed: bool | None = None,
            upstream_id: str | None = None,
            count_circuit: bool = True,
            _token: str = token,
            _account: dict[str, Any] = account if isinstance(account, dict) else {},
            _attempt: int = attempt,
            _attempt_started: float = attempt_started,
        ) -> None:
            nonlocal image_slot_finalized
            if image_slot_finalized:
                return
            image_slot_finalized = True
            try:
                account_service.mark_image_result(
                    _token,
                    success,
                    failure=failure,
                    quota_consumed=quota_consumed,
                    expected_access_token=attempt_access_token,
                    expected_refresh_token=attempt_refresh_token or None,
                )
            except Exception as mark_exc:
                logger.warning({
                    "event": evt_result_update,
                    "channel": ledger_channel,
                    "account_email": account_email,
                    "success": success,
                    "failure_code": failure.code if failure is not None else "",
                    "error": diagnostic_excerpt(mark_exc, 500),
                })
                try:
                    account_service.release_image_slot(_token)
                except Exception as release_exc:
                    logger.warning({
                        "event": evt_slot_release,
                        "channel": ledger_channel,
                        "account_email": account_email,
                        "error": diagnostic_excerpt(release_exc, 500),
                    })
            _record_ledger(
                token=_token,
                account=_account,
                success=success,
                failure=failure,
                quota_consumed=quota_consumed,
                attempt_seq=_attempt,
                attempt_started=_attempt_started,
                upstream_id=upstream_id,
            )
            try:
                if success:
                    record_channel_success(ledger_channel)
                elif count_circuit:
                    record_channel_failure(
                        ledger_channel,
                        trace_id=str(request.trace_id or request.call_id or ""),
                        model=str(request.model or ""),
                        account_id=str(
                            (_account.get("account_id") or _account.get("email") or account_email or "system")
                        ),
                    )
            except Exception as circuit_exc:
                logger.warning({
                    "event": "newapi_channel_circuit_record_failed",
                    "channel": ledger_channel,
                    "success": success,
                    "error": diagnostic_excerpt(circuit_exc, 500),
                })

        _monitor_image_stage(
            request,
            "image_account_lookup",
            account_wait_ms=account_wait_ms,
            account_email=account_email,
            account_found=bool(account),
            index=index,
            total=total,
            channel=channel,
            attempt=attempt,
        )

        try:
            return execute(
                token,
                account if isinstance(account, dict) else {},
                finalize_image_slot,
                attempt=attempt,
            )
        except RequestCancelledError as exc:
            finalize_image_slot(False, count_circuit=False)
            raise ImageGenerationError(
                str(exc) or "request cancelled by administrator",
                status_code=499,
                error_type="server_error",
                code="request_cancelled",
                account_email=account_email,
            ) from exc
        except NewApiCreditsExhausted as exc:
            try:
                account_service.report_exhausted(token, reason="insufficient_credits")
                try:
                    account_service.update_account(
                        token,
                        {
                            "remaining_credits": 0,
                            "credits": {"remaining": 0, "available": 0},
                        },
                        quiet=True,
                    )
                except Exception:
                    pass
                image_slot_finalized = True
                _record_ledger(
                    token=token,
                    account=account if isinstance(account, dict) else {},
                    success=False,
                    failure=image_failure("image_quota_exhausted", raw_detail=str(exc)),
                    quota_consumed=False,
                    attempt_seq=attempt,
                    attempt_started=attempt_started,
                    upstream_id=str(getattr(exc, "upstream_id", "") or "").strip() or None,
                )
                try:
                    record_channel_failure(
                        ledger_channel,
                        trace_id=str(request.trace_id or request.call_id or ""),
                        model=str(request.model or ""),
                        account_id=str(
                            (account.get("account_id") if isinstance(account, dict) else None)
                            or account_email
                            or "system"
                        ),
                    )
                except Exception:
                    pass
            except Exception as report_exc:
                logger.warning({
                    "event": evt_report_exhausted,
                    "channel": ledger_channel,
                    "account_email": account_email,
                    "error": diagnostic_excerpt(report_exc, 500),
                })
                finalize_image_slot(
                    False,
                    failure=image_failure("image_quota_exhausted", raw_detail=str(exc)),
                )
            last_error = ImageGenerationError(
                str(exc) or f"{channel} credits exhausted",
                status_code=429,
                error_type="insufficient_quota",
                code="insufficient_quota",
                account_email=account_email,
                raw_error=str(exc),
                upstream_error=str(exc),
            )
            logger.warning({
                "event": evt_quota,
                "channel": ledger_channel,
                "account_email": account_email,
                "index": index,
                "attempt": attempt,
                "error": diagnostic_excerpt(exc, 500),
            })
            continue
        except NewApiAuthError as exc:
            try:
                account_service.update_account(token, {"status": "异常"}, quiet=True)
            except Exception as mark_exc:
                logger.warning({
                    "event": evt_auth_mark,
                    "channel": ledger_channel,
                    "account_email": account_email,
                    "error": diagnostic_excerpt(mark_exc, 500),
                })
            finalize_image_slot(False)  # 不带 failure，避免 verify_account
            last_error = ImageGenerationError(
                str(exc) or f"{channel} authentication failed",
                status_code=401,
                error_type="authentication_error",
                code="auth_invalid",
                account_email=account_email,
                raw_error=str(exc),
                upstream_error=str(exc),
            )
            logger.warning({
                "event": evt_rotatable,
                "channel": ledger_channel,
                "account_email": account_email,
                "index": index,
                "attempt": attempt,
                "error_type": type(exc).__name__,
                "error": diagnostic_excerpt(exc, 500),
            })
            continue
        except NewApiUpstreamTemporary as exc:
            finalize_image_slot(
                False,
                failure=image_failure("upstream_unavailable", raw_detail=str(exc)),
                upstream_id=str(getattr(exc, "upstream_id", "") or "").strip() or None,
            )
            last_error = ImageGenerationError(
                str(exc) or f"{channel} upstream temporary failure",
                status_code=503,
                error_type="server_error",
                code="upstream_unavailable",
                account_email=account_email,
                raw_error=str(exc),
                upstream_error=str(exc),
            )
            logger.warning({
                "event": evt_rotatable,
                "channel": ledger_channel,
                "account_email": account_email,
                "index": index,
                "attempt": attempt,
                "error_type": type(exc).__name__,
                "error": diagnostic_excerpt(exc, 500),
            })
            continue
        except NewApiRequestError as exc:
            finalize_image_slot(
                False,
                failure=image_failure("upstream_error", raw_detail=str(exc)),
                upstream_id=str(getattr(exc, "upstream_id", "") or "").strip() or None,
            )
            raise ImageGenerationError(
                str(exc) or f"{channel} request failed",
                status_code=int(getattr(exc, "status_code", 0) or 400),
                error_type="invalid_request_error",
                code=str(getattr(exc, "code", "") or "upstream_error"),
                account_email=account_email,
                raw_error=str(exc),
                upstream_error=str(exc),
            ) from exc
        except ImageGenerationError as exc:
            if not image_slot_finalized:
                finalize_image_slot(
                    False,
                    failure=image_failure("upstream_error"),
                    upstream_id=str(getattr(exc, "upstream_id", "") or "").strip() or None,
                )
            raise
        except Exception as exc:
            finalize_image_slot(False, failure=classify_image_exception(exc))
            try:
                from services.backends.newapi_errors import is_rotatable_error

                rotatable = bool(is_rotatable_error(exc))
            except Exception:
                rotatable = False
            last_error = ImageGenerationError(
                image_stream_error_message(str(exc)),
                account_email=account_email,
                raw_error=str(exc),
                upstream_error=str(exc),
                code="upstream_error",
            )
            logger.warning({
                "event": evt_stream_fail,
                "channel": ledger_channel,
                "account_email": account_email,
                "index": index,
                "attempt": attempt,
                "error": diagnostic_excerpt(exc, 1000),
            })
            if rotatable and attempt < attempts:
                continue
            raise last_error from exc
        finally:
            if token and not image_slot_finalized:
                try:
                    account_service.release_image_slot(token)
                    image_slot_finalized = True
                except Exception as release_exc:
                    logger.warning({
                        "event": evt_orphan,
                        "channel": ledger_channel,
                        "account_email": account_email,
                        "error": diagnostic_excerpt(release_exc, 500),
                    })

    raise last_error or ImageGenerationError(
        f"{channel} image generation failed after retries",
        status_code=503,
        error_type="server_error",
        code="no_available_account",
    )


# ---------------------------------------------------------------------------
# 结果装配：下载 → base64 → format_image_result 重托管（绝不透传 CDN URL）
# ---------------------------------------------------------------------------


def _extract_newapi_upstream_id(result: object) -> str | None:
    """从 generate/edit 响应或异常上抽取上游任务 id（newapi 直接返回结果，通常没有 id）。"""
    if isinstance(result, dict):
        for key in ("id", "task_id", "taskId", "job_id", "jobId", "request_id"):
            value = str(result.get(key) or "").strip()
            if value:
                return value
    return str(getattr(result, "upstream_id", "") or "").strip() or None


def _fetch_newapi_image_bytes(
    result: object,
    *,
    proxy: str | None = None,
    timeout: float = 60.0,
) -> list[tuple[bytes, str]]:
    """把上游响应转为 (bytes, revised_prompt) 列表。

    优先复用 data[].b64_json（无需下载）；否则下载 data[].url（下载失败抛 NewApiUpstreamTemporary）。
    """
    if not isinstance(result, dict):
        raise ImageGenerationError(
            "newapi upstream returned invalid response",
            status_code=502,
            error_type="server_error",
            code="upstream_error",
        )
    data = result.get("data")
    if not isinstance(data, list):
        raise ImageGenerationError(
            "newapi upstream returned no image data",
            status_code=502,
            error_type="server_error",
            code="upstream_error",
        )
    client = _load_newapi_client()
    items: list[tuple[bytes, str]] = []
    for entry in data:
        if not isinstance(entry, dict):
            continue
        revised = str(entry.get("revised_prompt") or "").strip()
        b64 = str(entry.get("b64_json") or "").strip()
        url = str(entry.get("url") or "").strip()
        if b64:
            try:
                raw = base64.b64decode(b64)
            except Exception:
                continue
            if raw:
                items.append((bytes(raw), revised))
            continue
        if not url:
            continue
        try:
            blob = client.fetch_bytes(url, proxy=proxy, timeout=timeout)
        except Exception as exc:
            raise NewApiUpstreamTemporary(
                f"fetch newapi image failed: {diagnostic_excerpt(exc, 300)}",
                error_type="network",
            ) from exc
        if blob:
            items.append((bytes(blob), revised))
    if not items:
        raise ImageGenerationError(
            "newapi upstream returned empty image bytes",
            status_code=502,
            error_type="server_error",
            code="upstream_error",
        )
    return items


def _newapi_image_result_output(
    request: ConversationRequest,
    image_items_with_prompt: list[tuple[bytes, str]],
    index: int,
    total: int,
) -> ImageOutput:
    """装配 ImageOutput：bytes → b64_json → format_image_result 重托管。

    保留上游 revised_prompt（缺省回退 request.prompt，由 format_image_result 兜底）。
    """
    if not image_items_with_prompt:
        raise ImageGenerationError(
            "newapi upstream returned empty image bytes",
            status_code=400,
            error_type="invalid_request_error",
            code="no_image_generated",
        )
    image_items: list[dict[str, Any]] = []
    for image_bytes, revised_prompt in image_items_with_prompt:
        item: dict[str, Any] = {"b64_json": base64.b64encode(image_bytes).decode("ascii")}
        if revised_prompt:
            item["revised_prompt"] = revised_prompt
        image_items.append(item)
    data = format_image_result(
        image_items,
        request.prompt,
        request.response_format,
        request.base_url,
        int(time.time()),
        requested_size=request.size,
        model=request.model,
    )["data"]
    if not data:
        raise ImageGenerationError(
            "newapi image format produced empty data",
            status_code=400,
            error_type="invalid_request_error",
            code="no_image_generated",
        )
    return ImageOutput(
        kind="result",
        model=request.model,
        index=index,
        total=total,
        data=data,
    )


# ---------------------------------------------------------------------------
# 余额回写（成功路径）：按 price_cents 本地估算（newapi 响应无 get_credits）
# ---------------------------------------------------------------------------


def _refresh_newapi_credits(
    token: str,
    account: dict[str, Any],
    *,
    channel: str,
    estimated_cost: int | None = None,
) -> None:
    """生图成功后回写本地余额：远端刷新不由本编排负责（无 get_credits API），按 price_cents 本地估算。

    成功不扣本地 quota（旁路积分渠道）；仅把 remaining_credits 按预估费用调低并刷新鲜度。
    账号无余额基线（remaining_credits / credits 均缺）时保持未知：不写 0、不标 fresh。
    """
    if estimated_cost is None or estimated_cost <= 0:
        return
    prev = account.get("remaining_credits")
    if prev is None:
        credits = account.get("credits")
        if isinstance(credits, dict):
            prev = credits.get("remaining", credits.get("available"))
    if prev is None:
        # 无余额基线 → 保持未知，禁止写 0 或标记 fresh
        return
    try:
        remaining = max(0, int(prev or 0) - int(estimated_cost))
    except (TypeError, ValueError):
        return
    checked_at = datetime.now(timezone.utc).isoformat()
    try:
        account_service.update_account(
            token,
            {
                "remaining_credits": remaining,
                "credits": {"remaining": remaining, "available": remaining},
                "last_credits_checked_at": checked_at,
            },
            quiet=True,
        )
        account["remaining_credits"] = remaining
        account["credits"] = {"remaining": remaining, "available": remaining}
        account["last_credits_checked_at"] = checked_at
    except Exception as exc:
        logger.warning({
            "event": "newapi_credits_persist_failed",
            "channel": channel,
            "account_email": str(account.get("email") or "").strip(),
            "error": diagnostic_excerpt(exc, 300),
        })


# ---------------------------------------------------------------------------
# 参考图规范化（URL/dict/base64/bytes 均可解码；edit 用）
# ---------------------------------------------------------------------------


def _guess_image_mime(data: bytes) -> str:
    if not data:
        return "image/jpeg"
    if data.startswith(b"\x89PNG\r\n\x1a\n"):
        return "image/png"
    if data[:3] == b"\xff\xd8\xff":
        return "image/jpeg"
    if len(data) >= 12 and data[:4] == b"RIFF" and data[8:12] == b"WEBP":
        return "image/webp"
    if data[:6] in (b"GIF87a", b"GIF89a"):
        return "image/gif"
    return "image/jpeg"


def _looks_like_base64(text: str) -> bool:
    cleaned = "".join(str(text or "").split())
    if len(cleaned) < 16 or len(cleaned) % 4 != 0:
        return False
    return bool(_BASE64_CHARSET_RE.fullmatch(cleaned))


def _decode_ref_entry(entry: object) -> tuple[bytes, str] | None:
    """把 request.images 单项解码为 (bytes, mime)；无法解码返回 None。"""
    if isinstance(entry, (bytes, bytearray)):
        data = bytes(entry)
        return (data, _guess_image_mime(data)) if data else None
    if isinstance(entry, tuple) and entry:
        first = entry[0]
        if isinstance(first, (bytes, bytearray)) and first:
            mime = str(entry[1] if len(entry) > 1 else "") or _guess_image_mime(bytes(first))
            return bytes(first), mime
        if isinstance(first, str):
            entry = first
        else:
            return None
    if isinstance(entry, dict):
        for key in ("url", "image_url", "b64_json", "data"):
            nested = entry.get(key)
            if nested is None:
                continue
            if isinstance(nested, dict):
                nested_url = nested.get("url")
                if nested_url is not None:
                    return _decode_ref_entry(nested_url)
                continue
            return _decode_ref_entry(nested)
        return None
    if not isinstance(entry, str):
        return None
    text = entry.strip()
    if not text:
        return None
    if text.startswith("data:") and "," in text:
        header, payload = text.split(",", 1)
        mime = "image/jpeg"
        if header.startswith("data:") and ";base64" in header:
            mime = header[5:].split(";", 1)[0].strip() or mime
        try:
            data = base64.b64decode(payload)
        except Exception:
            return None
        if not data:
            return None
        if mime == "image/jpg":
            mime = "image/jpeg"
        return data, mime or _guess_image_mime(data)
    if text.lower().startswith(("http://", "https://")):
        try:
            client = _load_newapi_client()
            data = bytes(client.fetch_bytes(text))
        except Exception:
            return None
        if not data:
            return None
        return data, _guess_image_mime(data)
    if not _looks_like_base64(text):
        return None
    try:
        data = base64.b64decode(text, validate=False)
    except Exception:
        return None
    if not data:
        return None
    return data, _guess_image_mime(data)


def _normalize_ref_images(image_inputs: object) -> list[tuple[bytes, str]]:
    raw = list(image_inputs or []) if isinstance(image_inputs, (list, tuple)) else [image_inputs]
    result: list[tuple[bytes, str]] = []
    for item in raw:
        decoded = _decode_ref_entry(item)
        if decoded is None:
            continue
        result.append(decoded)
        if len(result) >= _MAX_NEWAPI_REFERENCE_IMAGES:
            break
    return result


# ---------------------------------------------------------------------------
# 单次编排：generate / edit
# ---------------------------------------------------------------------------


def _generate_single_newapi(
    request: ConversationRequest,
    index: int,
    total: int,
) -> list[ImageOutput]:
    """newapi 渠道单图：选号占槽 → generate/edit → 下载 → finalize。"""
    channel = _channel_for(request)
    if not channel:
        raise ImageGenerationError(
            f"unsupported newapi image model: {request.model}",
            status_code=400,
            error_type="invalid_request_error",
            code="unsupported_model",
        )

    if not _newapi_channel_enabled(channel):
        raise ImageGenerationError(
            f"{channel} channel is disabled",
            status_code=503,
            error_type="server_error",
            code="no_available_account",
        )

    catalog = _load_newapi_catalog()
    resolved = catalog.resolve_newapi_image_model(
        channel,
        request.model,
        size=request.size,
        quality=request.quality,
    )
    if resolved is None:
        raise ImageGenerationError(
            f"unsupported {channel} image model: {request.model}",
            status_code=400,
            error_type="invalid_request_error",
            code="unsupported_model",
        )

    max_attempts = max(1, int(_channel_cfg_value(channel, "retry_max_attempts", 3)))
    gen_timeout = float(_channel_cfg_value(channel, "gen_timeout_sec", 180))
    single_started = time.perf_counter()

    # 本次费用（分）：选号余额预筛（无 meter 时为 no-op）；None 不预筛
    price_cents = resolved.get("price_cents")
    try:
        required_credits = int(price_cents) if price_cents is not None else None
    except (TypeError, ValueError):
        required_credits = None

    upstream_model = str(resolved.get("upstream_model") or DEFAULT_UPSTREAM_MODEL)
    size = str(resolved.get("size") or request.size or "").strip() or None
    quality = str(resolved.get("quality") or request.quality or "auto").strip() or None
    has_refs = bool(request.images)

    def execute(
        token: str,
        account: dict[str, Any],
        finalize_image_slot: FinalizeImageSlot,
        *,
        attempt: int = 1,
    ) -> list[ImageOutput]:
        account_email = str(account.get("email") or "").strip()
        proxy = str(account.get("proxy") or "").strip() or None
        client = _load_newapi_client()

        if request.progress_callback:
            request.progress_callback("preparing_conversation")
        prepare_started = time.perf_counter()
        _monitor_image_stage(
            request,
            "image_preparing_conversation",
            account_email=account_email,
            index=index,
            total=total,
            channel=channel,
            attempt=attempt,
            mode="edit" if has_refs else "text2image",
        )
        prepare_conversation_ms = int((time.perf_counter() - prepare_started) * 1000)
        if request.trace_image_perf:
            _monitor_image_stage(
                request,
                "image_preparing_conversation",
                prepare_conversation_ms=prepare_conversation_ms,
                account_email=account_email,
                index=index,
                total=total,
                channel=channel,
            )

        cfg = None
        try:
            from services.backends.newapi_auth import channel_config

            cfg = channel_config(channel)
        except Exception as exc:
            raise ImageGenerationError(
                f"{channel} channel config unavailable: {diagnostic_excerpt(exc, 200)}",
                status_code=503,
                error_type="server_error",
                code="upstream_unavailable",
            ) from exc

        if request.progress_callback:
            request.progress_callback("starting_generation")
        submit_started = time.perf_counter()
        _monitor_image_stage(
            request,
            "image_starting_generation",
            account_email=account_email,
            index=index,
            total=total,
            channel=channel,
            attempt=attempt,
            mode="edit" if has_refs else "text2image",
            model=upstream_model,
        )

        if has_refs:
            refs = _normalize_ref_images(request.images)
            if not refs:
                raise ImageGenerationError(
                    f"failed to decode reference image(s) for {channel} image edit",
                    status_code=400,
                    error_type="invalid_request_error",
                    code="invalid_image",
                )
            result = client.edit_image(
                token,  # sk key = access_token
                str(request.prompt or ""),
                refs[0][0],
                model=upstream_model,
                channel_cfg=cfg,
                proxy=proxy,
                n=1,
                size=size,
                timeout=gen_timeout,
            )
        else:
            result = client.generate_image(
                token,  # sk key = access_token
                str(request.prompt or ""),
                model=upstream_model,
                channel_cfg=cfg,
                proxy=proxy,
                n=1,
                size=size,
                quality=quality,
                timeout=gen_timeout,
            )
        generation_start_ms = int((time.perf_counter() - submit_started) * 1000)
        if request.trace_image_perf:
            _monitor_image_stage(
                request,
                "image_starting_generation",
                generation_start_ms=generation_start_ms,
                account_email=account_email,
                index=index,
                total=total,
                channel=channel,
            )

        upstream_id = _extract_newapi_upstream_id(result)
        if request.progress_callback:
            request.progress_callback("receiving_image")
        download_started = time.perf_counter()
        image_items_with_prompt = _fetch_newapi_image_bytes(
            result,
            proxy=proxy,
            timeout=gen_timeout,
        )
        download_ms = int((time.perf_counter() - download_started) * 1000)
        if request.trace_image_perf:
            download_bytes = sum(len(b or b"") for b, _ in image_items_with_prompt)
            download_kbps = (
                int((download_bytes / 1024) / (download_ms / 1000)) if download_ms > 0 else 0
            )
            _monitor_image_stage(
                request,
                "image_download_done",
                download_ms=download_ms,
                download_bytes=download_bytes,
                download_kbps=download_kbps,
                status="success",
                account_email=account_email,
                index=index,
                total=total,
                channel=channel,
            )

        output = _newapi_image_result_output(request, image_items_with_prompt, index, total)
        output.account_email = account_email
        # 积分渠道：成功不扣本地 quota，按 price_cents 本地估算回写余额
        _refresh_newapi_credits(token, account, channel=channel, estimated_cost=required_credits)
        finalize_image_slot(True, quota_consumed=False, upstream_id=upstream_id)
        if request.trace_image_perf:
            _monitor_image_stage(
                request,
                "image_single_done",
                total_ms=int((time.perf_counter() - single_started) * 1000),
                prepare_conversation_ms=prepare_conversation_ms,
                generation_start_ms=generation_start_ms,
                download_ms=download_ms,
                status="success",
                account_email=account_email,
                index=index,
                total=total,
                channel=channel,
                mode="edit" if has_refs else "text2image",
            )
        return [output]

    return _run_newapi_account_attempts(
        request,
        channel=channel,
        index=index,
        total=total,
        execute=execute,
        max_attempts=max_attempts,
        required_credits=required_credits,
    )


# ---------------------------------------------------------------------------
# 对外入口：并行/串行编排
# ---------------------------------------------------------------------------


def stream_newapi_image_outputs(request: ConversationRequest) -> Iterator[ImageOutput]:
    """newapi 渠道（elss/tokshub）编排入口，形状对齐 stream_image_outputs_with_pool。

    带参考图（request.images）走 edit，否则走 generate。仅 image/edit，text/video 不接。
    """
    channel = _channel_for(request)
    if not channel:
        raise ImageGenerationError(
            f"unsupported newapi image model: {request.model}",
            status_code=400,
            error_type="invalid_request_error",
            code="unsupported_model",
        )

    has_refs = bool(request.images)
    mode = "edit" if has_refs else "text2image"
    logger.info({
        "event": "newapi_image_generation_start",
        "channel": channel,
        "model": request.model,
        "n": request.n,
        "mode": mode,
    })

    def generate_fn(req: ConversationRequest, idx: int, ttl: int) -> list[ImageOutput]:
        return _generate_single_newapi(req, idx, ttl)

    if request.n <= 1:
        outputs = generate_fn(request, 1, 1)
        for output in outputs:
            yield output
        return

    if not _cfg_image_parallel():
        for index in range(1, request.n + 1):
            outputs = generate_fn(request, index, request.n)
            for output in outputs:
                yield output
        return

    futures = {}
    results: dict[int, list[ImageOutput]] = {}
    errors: dict[int, Exception] = {}
    with ThreadPoolExecutor(max_workers=request.n) as executor:
        for index in range(1, request.n + 1):
            future = executor.submit(generate_fn, request, index, request.n)
            futures[future] = index
        emitted = False
        last_error = ""
        for future in as_completed(futures):
            index = futures[future]
            try:
                outputs = future.result()
                results[index] = outputs
                for output in outputs:
                    emitted = True
                    yield output
            except Exception as exc:
                errors[index] = exc
                last_error = str(exc)
                logger.warning({
                    "event": "newapi_image_parallel_generation_error",
                    "channel": channel,
                    "index": index,
                    "error": last_error[:300],
                })

    if errors:
        failed_indexes = sorted(errors.keys())
        success_indexes = sorted(results.keys())
        detail = "; ".join(f"index {i}: {errors[i]}" for i in failed_indexes)
        if not emitted:
            raise ImageGenerationError(
                image_stream_error_message(last_error or f"no {channel} account could generate images"),
                conversation_id="",
                raw_error=last_error,
                upstream_error=last_error,
            )
        raise ImageGenerationError(
            f"partial image generation failure: {len(success_indexes)}/{request.n} succeeded; "
            f"failed indexes {failed_indexes}: {detail[:400]}",
            conversation_id="",
            raw_error=detail,
            upstream_error=detail,
            code="partial_image_failure",
        )

    if not emitted:
        raise ImageGenerationError(
            image_stream_error_message(last_error or f"no {channel} account could generate images"),
            conversation_id="",
            raw_error=last_error,
            upstream_error=last_error,
        )


def _cfg_image_parallel() -> bool:
    try:
        from services.config import config

        return bool(config.image_parallel_generation)
    except Exception:
        return True


def stream_elss_image_outputs(request: ConversationRequest) -> Iterator[ImageOutput]:
    """ELSS 渠道入口（薄包装，交给共享编排按模型分发的统一入口）。"""
    return stream_newapi_image_outputs(request)


def stream_tokshub_image_outputs(request: ConversationRequest) -> Iterator[ImageOutput]:
    """ToksHub 渠道入口（薄包装，交给共享编排按模型分发的统一入口）。"""
    return stream_newapi_image_outputs(request)
