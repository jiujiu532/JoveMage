"""gptimage2.ai 图像编排：选号占槽 → Bearer 生成/轮询 → finalize/账本/熔断。

镜像 vivify_orchestration 的文生图链路；凭证从 session_token 换成 api_key。
本模块所有函数运行在线程池 worker 内（curl_cffi 同步阻塞）。
"""

from __future__ import annotations

import base64
import time
from concurrent.futures import ThreadPoolExecutor, as_completed
from datetime import datetime, timezone
from typing import Any, Callable, Iterator

from services.account_service import ImageAccountSelectionError, account_service
from services.backends.gptimage2_catalog import resolve_gptimage2_image_model
from services.backends.gptimage2_client import (
    extract_image_urls,
    extract_remaining_credits,
    fetch_bytes as g2_fetch_bytes,
    generate as g2_submit,
    resolve_account_api_key,
    wait_task as g2_wait_task,
)
from services.backends.gptimage2_constants import CREDIT_COST
from services.backends.gptimage2_errors import (
    Gptimage2AuthError,
    Gptimage2CreditsExhausted,
    Gptimage2RequestError,
    Gptimage2UpstreamTemporary,
    is_rotatable_error,
)
from services.backends.gptimage2_payloads import payload_from_resolved
from services.channel_usage_service import channel_usage_service
from services.channels.runtime import (
    is_channel_open,
    record_channel_failure,
    record_channel_success,
)
from services.config import config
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

CHANNEL = "gptimage2"

FinalizeImageSlot = Callable[..., None]
SelectToken = Callable[[set[str]], str]
ExecuteAttempt = Callable[..., list[ImageOutput]]


def _cfg(name: str, default: Any) -> Any:
    return getattr(config, name, default)


def _default_select_token(attempted_tokens: set[str]) -> str:
    return account_service.get_available_access_token(
        source_type=CHANNEL,
        excluded_tokens=attempted_tokens,
    )


def _g2_image_result_output(
    request: ConversationRequest,
    image_bytes: bytes,
    index: int,
    total: int,
) -> ImageOutput:
    if not image_bytes:
        raise ImageGenerationError(
            "gptimage2 upstream returned empty image bytes",
            status_code=400,
            error_type="invalid_request_error",
            code="no_image_generated",
        )
    image_items = [{"b64_json": base64.b64encode(image_bytes).decode("ascii")}]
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
            "gptimage2 image format produced empty data",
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


def _run_g2_account_attempts(
    request: ConversationRequest,
    *,
    index: int,
    total: int,
    execute: ExecuteAttempt,
    max_attempts: int,
    select_token: SelectToken | None = None,
) -> list[ImageOutput]:
    select = select_token or _default_select_token
    ledger_channel = CHANNEL
    ledger_action = "image"
    account_email = ""
    attempted_tokens: set[str] = set()
    last_error: Exception | None = None
    attempts = max(1, int(max_attempts or 1))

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
                "gptimage2 channel temporarily unavailable (circuit open)",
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
                request, "image_getting_account",
                index=index, total=total, channel=CHANNEL, attempt=attempt,
            )
            token = select(attempted_tokens)
        except ImageAccountSelectionError as exc:
            _monitor_image_stage(
                request, "image_local_rejected", local_reason="account_pool",
                status="failed", index=index, total=total, channel=CHANNEL,
            )
            raise ImageGenerationError(
                str(exc) or "image generation failed",
                status_code=exc.status_code, error_type=exc.error_type,
                code=exc.code, account_email=account_email,
            ) from exc
        except RuntimeError as exc:
            raise ImageGenerationError(
                str(exc) or "image generation failed", account_email=account_email
            ) from exc

        if token in attempted_tokens:
            try:
                account_service.release_image_slot(token)
            except Exception:
                pass
            if last_error is None:
                last_error = ImageGenerationError(
                    "gptimage2 account pool exhausted after retries",
                    status_code=503, error_type="server_error", code="no_available_account",
                )
            break
        attempted_tokens.add(token)

        account_wait_ms = int((time.perf_counter() - account_wait_started) * 1000)
        account = account_service.get_account(token) or {}
        account_email = str(account.get("email") or "").strip()
        attempt_access_token = token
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
                    _token, success, failure=failure,
                    quota_consumed=quota_consumed, expected_access_token=attempt_access_token,
                )
            except Exception as mark_exc:
                logger.warning({
                    "event": "gptimage2_image_account_result_update_failed",
                    "account_email": account_email, "success": success,
                    "error": diagnostic_excerpt(mark_exc, 500),
                })
                try:
                    account_service.release_image_slot(_token)
                except Exception:
                    pass
            _record_ledger(
                token=_token, account=_account, success=success, failure=failure,
                quota_consumed=quota_consumed, attempt_seq=_attempt,
                attempt_started=_attempt_started, upstream_id=upstream_id,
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
                    "event": "gptimage2_channel_circuit_record_failed",
                    "channel": ledger_channel, "success": success,
                    "error": diagnostic_excerpt(circuit_exc, 500),
                })

        _monitor_image_stage(
            request, "image_account_lookup",
            account_wait_ms=account_wait_ms, account_email=account_email,
            account_found=bool(account), index=index, total=total,
            channel=CHANNEL, attempt=attempt,
        )

        try:
            return execute(
                token, account if isinstance(account, dict) else {},
                finalize_image_slot, attempt=attempt,
            )
        except RequestCancelledError as exc:
            finalize_image_slot(False, count_circuit=False)
            raise ImageGenerationError(
                str(exc) or "request cancelled by administrator",
                status_code=499, error_type="server_error",
                code="request_cancelled", account_email=account_email,
            ) from exc
        except Gptimage2CreditsExhausted as exc:
            try:
                account_service.report_exhausted(token, reason="insufficient_credits")
                try:
                    account_service.update_account(
                        token,
                        {"remaining_credits": 0, "credits": {"remaining": 0, "available": 0}},
                        quiet=True,
                    )
                except Exception:
                    pass
                image_slot_finalized = True
                _record_ledger(
                    token=token, account=account if isinstance(account, dict) else {},
                    success=False,
                    failure=image_failure("image_quota_exhausted", raw_detail=str(exc)),
                    quota_consumed=False, attempt_seq=attempt,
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
                            or account_email or "system"
                        ),
                    )
                except Exception:
                    pass
            except Exception as report_exc:
                logger.warning({
                    "event": "gptimage2_report_exhausted_failed",
                    "account_email": account_email,
                    "error": diagnostic_excerpt(report_exc, 500),
                })
                finalize_image_slot(
                    False, failure=image_failure("image_quota_exhausted", raw_detail=str(exc)),
                )
            last_error = ImageGenerationError(
                str(exc) or "gptimage2 credits exhausted",
                status_code=429, error_type="insufficient_quota",
                code="insufficient_quota", account_email=account_email,
                raw_error=str(exc), upstream_error=str(exc),
            )
            continue
        except Gptimage2AuthError as exc:
            try:
                account_service.update_account(token, {"status": "异常"}, quiet=True)
            except Exception as mark_exc:
                logger.warning({
                    "event": "gptimage2_auth_mark_abnormal_failed",
                    "account_email": account_email,
                    "error": diagnostic_excerpt(mark_exc, 500),
                })
            finalize_image_slot(False)
            last_error = ImageGenerationError(
                str(exc) or "gptimage2 authentication failed",
                status_code=401, error_type="authentication_error",
                code="auth_invalid", account_email=account_email,
                raw_error=str(exc), upstream_error=str(exc),
            )
            continue
        except Gptimage2UpstreamTemporary as exc:
            finalize_image_slot(
                False, failure=image_failure("upstream_unavailable", raw_detail=str(exc)),
                upstream_id=str(getattr(exc, "upstream_id", "") or "").strip() or None,
            )
            last_error = ImageGenerationError(
                str(exc) or "gptimage2 upstream temporary failure",
                status_code=503, error_type="server_error",
                code="upstream_unavailable", account_email=account_email,
                raw_error=str(exc), upstream_error=str(exc),
            )
            continue
        except Gptimage2RequestError as exc:
            finalize_image_slot(
                False, failure=image_failure("upstream_error", raw_detail=str(exc)),
                upstream_id=str(getattr(exc, "upstream_id", "") or "").strip() or None,
            )
            raise ImageGenerationError(
                str(exc) or "gptimage2 request failed",
                status_code=int(getattr(exc, "status_code", 0) or 400),
                error_type="invalid_request_error",
                code=str(getattr(exc, "code", "") or "upstream_error"),
                account_email=account_email, raw_error=str(exc), upstream_error=str(exc),
            ) from exc
        except ImageGenerationError as exc:
            if not image_slot_finalized:
                finalize_image_slot(
                    False, failure=image_failure("upstream_error"),
                    upstream_id=str(getattr(exc, "upstream_id", "") or "").strip() or None,
                )
            raise
        except Exception as exc:
            finalize_image_slot(False, failure=classify_image_exception(exc))
            try:
                rotatable = bool(is_rotatable_error(exc))
            except Exception:
                rotatable = False
            last_error = ImageGenerationError(
                image_stream_error_message(str(exc)), account_email=account_email,
                raw_error=str(exc), upstream_error=str(exc), code="upstream_error",
            )
            if rotatable and attempt < attempts:
                continue
            raise last_error from exc
        finally:
            if token and not image_slot_finalized:
                try:
                    account_service.release_image_slot(token)
                    image_slot_finalized = True
                except Exception:
                    pass

    raise last_error or ImageGenerationError(
        "gptimage2 image generation failed after retries",
        status_code=503, error_type="server_error", code="no_available_account",
    )


def _refresh_account_credits(
    token: str,
    account: dict[str, Any],
    *,
    remaining: int | None,
    estimated_cost: int = 0,
) -> None:
    """生图成功后回写远端积分（来自响应 remainingCredits）；缺则按本次扣费本地估算。"""
    value = remaining
    if value is None and estimated_cost > 0:
        prev = account.get("remaining_credits")
        if prev is None:
            credits = account.get("credits")
            if isinstance(credits, dict):
                prev = credits.get("remaining", credits.get("available"))
        try:
            value = max(0, int(prev or 0) - int(estimated_cost))
        except (TypeError, ValueError):
            value = None
    if value is None:
        return
    value = max(0, int(value))
    checked_at = datetime.now(timezone.utc).isoformat()
    try:
        account_service.update_account(
            token,
            {
                "remaining_credits": value,
                "credits": {"remaining": value, "available": value},
                "last_credits_checked_at": checked_at,
            },
            quiet=True,
        )
        account["remaining_credits"] = value
        account["credits"] = {"remaining": value, "available": value}
        account["last_credits_checked_at"] = checked_at
    except Exception as exc:
        logger.warning({
            "event": "gptimage2_credits_persist_failed",
            "account_email": str(account.get("email") or "").strip(),
            "error": diagnostic_excerpt(exc, 300),
        })


def _generate_single_image_g2(
    request: ConversationRequest,
    index: int,
    total: int,
) -> list[ImageOutput]:
    """gptimage2 单图：选号占槽 → api_key → generate/轮询 → fetch → finalize。"""
    if not _cfg("gptimage2_enabled", False):
        raise ImageGenerationError(
            "gptimage2 channel is disabled",
            status_code=503, error_type="server_error", code="no_available_account",
        )

    resolved = resolve_gptimage2_image_model(
        request.model, size=request.size, quality=request.quality,
    )
    if resolved is None:
        raise ImageGenerationError(
            f"unsupported gptimage2 image model: {request.model}",
            status_code=400, error_type="invalid_request_error", code="unsupported_model",
        )

    max_attempts = max(1, int(_cfg("gptimage2_retry_max_attempts", 3)))
    single_started = time.perf_counter()
    base_url = str(_cfg("gptimage2_base_url", "https://gptimage2.ai"))
    required_credits = CREDIT_COST

    def _select_with_credits(attempted_tokens: set[str]) -> str:
        return account_service.get_available_access_token(
            source_type=CHANNEL,
            excluded_tokens=attempted_tokens,
            required_credits=required_credits,
        )

    def execute(
        token: str,
        account: dict[str, Any],
        finalize_image_slot: FinalizeImageSlot,
        *,
        attempt: int = 1,
    ) -> list[ImageOutput]:
        account_email = str(account.get("email") or "").strip()
        proxy = str(account.get("proxy") or "").strip() or None

        if request.progress_callback:
            request.progress_callback("preparing_conversation")
        _monitor_image_stage(
            request, "image_preparing_conversation",
            account_email=account_email, index=index, total=total,
            channel=CHANNEL, attempt=attempt,
        )
        api_key = resolve_account_api_key(account)

        if request.progress_callback:
            request.progress_callback("starting_generation")
        payload = payload_from_resolved(resolved, prompt=request.prompt, n=1)
        _monitor_image_stage(
            request, "image_starting_generation",
            account_email=account_email, index=index, total=total,
            channel=CHANNEL, attempt=attempt,
        )
        submitted = g2_submit(api_key, payload, base_url=base_url, proxy=proxy)

        job_id = str(submitted.get("jobId") or submitted.get("id") or "").strip()
        status = str(submitted.get("status") or "").strip().lower()
        resolve_started = time.perf_counter()
        if request.progress_callback:
            request.progress_callback("image_stream_resolve_start")
        if job_id and status not in {"succeeded", "success", "completed", "done", "failed", "canceled", "cancelled", "error"}:
            task = g2_wait_task(
                api_key, job_id, base_url=base_url, proxy=proxy,
                poll_interval=float(_cfg("gptimage2_poll_interval_sec", 2)),
                poll_timeout=float(_cfg("gptimage2_gen_timeout_sec", 180)),
                cancel_check=lambda: _raise_if_request_cancelled(request),
            )
        elif job_id or status in {"succeeded", "success", "completed", "done", "failed", "canceled", "cancelled", "error"}:
            task = submitted
        else:
            raise Gptimage2RequestError("generate returned no job id")
        resolve_ms = int((time.perf_counter() - resolve_started) * 1000)
        upstream_id = str(task.get("jobId") or task.get("id") or job_id or "").strip() or None

        status = str(task.get("status") or "").strip().lower()
        if status not in {"succeeded", "success", "completed", "done"}:
            detail = str(
                task.get("error") or task.get("failReason") or task.get("message") or f"status={status}"
            )
            raise Gptimage2RequestError(
                f"gptimage2 task not successful: {detail}",
                status_code=502, upstream_id=upstream_id,
            )

        urls = extract_image_urls(task)
        if not urls:
            raise Gptimage2RequestError(
                "gptimage2 task succeeded but no image urls",
                status_code=502, upstream_id=upstream_id,
            )

        if request.progress_callback:
            request.progress_callback("receiving_image")
        download_started = time.perf_counter()
        image_bytes = g2_fetch_bytes(urls[0], proxy=proxy)
        download_ms = int((time.perf_counter() - download_started) * 1000)
        if request.trace_image_perf:
            _monitor_image_stage(
                request, "image_download_done",
                download_ms=download_ms, download_bytes=len(image_bytes or b""),
                status="success", account_email=account_email,
                index=index, total=total, channel=CHANNEL,
            )

        output = _g2_image_result_output(request, image_bytes, index, total)
        output.account_email = account_email
        # 旁路积分渠道：成功不扣本地 quota，回写远端 remaining_credits（优先响应里的 remainingCredits）
        _refresh_account_credits(
            token, account,
            remaining=extract_remaining_credits(task) or extract_remaining_credits(submitted),
            estimated_cost=CREDIT_COST,
        )
        finalize_image_slot(True, quota_consumed=False, upstream_id=upstream_id)
        if request.trace_image_perf:
            _monitor_image_stage(
                request, "image_single_done",
                total_ms=int((time.perf_counter() - single_started) * 1000),
                resolve_ms=resolve_ms, download_ms=download_ms,
                status="success", account_email=account_email,
                index=index, total=total, channel=CHANNEL,
            )
        return [output]

    return _run_g2_account_attempts(
        request, index=index, total=total,
        execute=execute, max_attempts=max_attempts, select_token=_select_with_credits,
    )


def stream_gptimage2_image_outputs(request: ConversationRequest) -> Iterator[ImageOutput]:
    """gptimage2 渠道并行/串行编排，形状对齐 stream_vivify_image_outputs。"""
    if request.images:
        raise ImageGenerationError(
            "gptimage2 image edit is not supported yet",
            status_code=400, error_type="invalid_request_error", code="unsupported_model",
        )

    if request.n <= 1:
        for output in _generate_single_image_g2(request, 1, 1):
            yield output
        return

    if not config.image_parallel_generation:
        for index in range(1, request.n + 1):
            for output in _generate_single_image_g2(request, index, request.n):
                yield output
        return

    futures = {}
    results: dict[int, list[ImageOutput]] = {}
    errors: dict[int, Exception] = {}
    with ThreadPoolExecutor(max_workers=request.n) as executor:
        for index in range(1, request.n + 1):
            future = executor.submit(_generate_single_image_g2, request, index, request.n)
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
                    "event": "gptimage2_image_parallel_generation_error",
                    "index": index, "error": last_error[:300],
                })

    if errors:
        failed_indexes = sorted(errors.keys())
        success_indexes = sorted(results.keys())
        detail = "; ".join(f"index {i}: {errors[i]}" for i in failed_indexes)
        if not emitted:
            raise ImageGenerationError(
                image_stream_error_message(last_error or "no gptimage2 account could generate images"),
                conversation_id="", raw_error=last_error, upstream_error=last_error,
            )
        raise ImageGenerationError(
            f"partial image generation failure: {len(success_indexes)}/{request.n} succeeded; "
            f"failed indexes {failed_indexes}: {detail[:400]}",
            conversation_id="", raw_error=detail, upstream_error=detail,
            code="partial_image_failure",
        )

    if not emitted:
        raise ImageGenerationError(
            image_stream_error_message(last_error or "no gptimage2 account could generate images"),
            conversation_id="", raw_error=last_error, upstream_error=last_error,
        )
