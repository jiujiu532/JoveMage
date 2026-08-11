"""vivify.video 图像编排：选号占槽 → generate/轮询 → finalize/账本/熔断。

镜像 firefly_orchestration 的文生图链路；P0 只做文生图（edits 留 P2）。
本模块所有函数运行在线程池 worker 内（curl_cffi 同步阻塞）。
"""

from __future__ import annotations

import base64
import time
from concurrent.futures import ThreadPoolExecutor, as_completed
from datetime import datetime, timezone
from typing import Any, Callable, Iterator

from services.account_service import ImageAccountSelectionError, account_service
from services.backends.vivify_catalog import credits_for_resolution, resolve_vivify_image_model
from services.backends.vivify_client import (
    extract_image_urls,
    fetch_bytes as vivify_fetch_bytes,
    generate as vivify_submit,
    get_credits as vivify_get_credits,
    resolve_account_session,
    wait_task as vivify_wait_task,
)
from services.backends.vivify_errors import (
    VivifyAuthError,
    VivifyCreditsExhausted,
    VivifyRequestError,
    VivifyUpstreamTemporary,
    is_rotatable_error,
)
from services.backends.vivify_payloads import payload_from_resolved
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

CHANNEL = "vivify"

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


def _vivify_image_result_output(
    request: ConversationRequest,
    image_bytes: bytes,
    index: int,
    total: int,
) -> ImageOutput:
    if not image_bytes:
        raise ImageGenerationError(
            "vivify upstream returned empty image bytes",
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
    )["data"]
    if not data:
        raise ImageGenerationError(
            "vivify image format produced empty data",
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


def _run_vivify_account_attempts(
    request: ConversationRequest,
    *,
    index: int,
    total: int,
    execute: ExecuteAttempt,
    max_attempts: int,
    select_token: SelectToken | None = None,
) -> list[ImageOutput]:
    """选号占槽 → execute → 错误分类/换号/放槽（vivify 版）。"""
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
                "vivify channel temporarily unavailable (circuit open)",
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
                channel=CHANNEL,
                attempt=attempt,
            )
            token = select(attempted_tokens)
        except ImageAccountSelectionError as exc:
            _monitor_image_stage(
                request,
                "image_local_rejected",
                local_reason="account_pool",
                status="failed",
                index=index,
                total=total,
                channel=CHANNEL,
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
                    "vivify account pool exhausted after retries",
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
                )
            except Exception as mark_exc:
                logger.warning({
                    "event": "vivify_image_account_result_update_failed",
                    "account_email": account_email,
                    "success": success,
                    "error": diagnostic_excerpt(mark_exc, 500),
                })
                try:
                    account_service.release_image_slot(_token)
                except Exception:
                    pass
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
                    "event": "vivify_channel_circuit_record_failed",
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
            channel=CHANNEL,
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
        except VivifyCreditsExhausted as exc:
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
                    "event": "vivify_report_exhausted_failed",
                    "account_email": account_email,
                    "error": diagnostic_excerpt(report_exc, 500),
                })
                finalize_image_slot(
                    False,
                    failure=image_failure("image_quota_exhausted", raw_detail=str(exc)),
                )
            last_error = ImageGenerationError(
                str(exc) or "vivify credits exhausted",
                status_code=429,
                error_type="insufficient_quota",
                code="insufficient_quota",
                account_email=account_email,
                raw_error=str(exc),
                upstream_error=str(exc),
            )
            continue
        except VivifyAuthError as exc:
            try:
                account_service.update_account(token, {"status": "异常"}, quiet=True)
            except Exception as mark_exc:
                logger.warning({
                    "event": "vivify_auth_mark_abnormal_failed",
                    "account_email": account_email,
                    "error": diagnostic_excerpt(mark_exc, 500),
                })
            finalize_image_slot(False)
            last_error = ImageGenerationError(
                str(exc) or "vivify authentication failed",
                status_code=401,
                error_type="authentication_error",
                code="auth_invalid",
                account_email=account_email,
                raw_error=str(exc),
                upstream_error=str(exc),
            )
            continue
        except VivifyUpstreamTemporary as exc:
            finalize_image_slot(
                False,
                failure=image_failure("upstream_unavailable", raw_detail=str(exc)),
                upstream_id=str(getattr(exc, "upstream_id", "") or "").strip() or None,
            )
            last_error = ImageGenerationError(
                str(exc) or "vivify upstream temporary failure",
                status_code=503,
                error_type="server_error",
                code="upstream_unavailable",
                account_email=account_email,
                raw_error=str(exc),
                upstream_error=str(exc),
            )
            continue
        except VivifyRequestError as exc:
            finalize_image_slot(
                False,
                failure=image_failure("upstream_error", raw_detail=str(exc)),
                upstream_id=str(getattr(exc, "upstream_id", "") or "").strip() or None,
            )
            raise ImageGenerationError(
                str(exc) or "vivify request failed",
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
        "vivify image generation failed after retries",
        status_code=503,
        error_type="server_error",
        code="no_available_account",
    )


def _persist_session_if_changed(
    token: str,
    account: dict[str, Any],
    session_token: str,
) -> None:
    """session 刷新（re-login 后）静默回写，保持下次直接用新 token。"""
    new_tok = str(session_token or "").strip()
    old_tok = str(account.get("session_token") or account.get("access_token") or "").strip()
    if not new_tok or new_tok == old_tok:
        return
    try:
        account_service.update_account(
            token,
            {"session_token": new_tok, "access_token": new_tok},
            quiet=True,
        )
    except Exception as exc:
        logger.warning({
            "event": "vivify_session_persist_failed",
            "error": diagnostic_excerpt(exc, 300),
        })


def _refresh_account_credits(
    token: str,
    account: dict[str, Any],
    *,
    session_token: str,
    base_url: str,
    proxy: str | None,
    estimated_cost: int = 0,
) -> None:
    """生图成功后回写远端积分；查不到则按本次扣费做本地估算。"""
    remaining: int | None = None
    try:
        remaining = int(
            vivify_get_credits(
                session_token,
                base_url=base_url,
                proxy=proxy,
            )
        )
    except Exception as exc:
        logger.warning({
            "event": "vivify_credits_refresh_failed",
            "account_email": str(account.get("email") or "").strip(),
            "error": diagnostic_excerpt(exc, 300),
        })
        if estimated_cost > 0:
            prev = account.get("remaining_credits")
            if prev is None:
                credits = account.get("credits")
                if isinstance(credits, dict):
                    prev = credits.get("remaining", credits.get("available"))
            try:
                remaining = max(0, int(prev or 0) - int(estimated_cost))
            except (TypeError, ValueError):
                remaining = None
    if remaining is None:
        return
    remaining = max(0, int(remaining))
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
            "event": "vivify_credits_persist_failed",
            "account_email": str(account.get("email") or "").strip(),
            "error": diagnostic_excerpt(exc, 300),
        })


def _generate_single_image_vivify(
    request: ConversationRequest,
    index: int,
    total: int,
) -> list[ImageOutput]:
    """vivify 单图：选号占槽 → resolve session → generate/轮询 → fetch → finalize。"""
    if not _cfg("vivify_enabled", False):
        raise ImageGenerationError(
            "vivify channel is disabled",
            status_code=503,
            error_type="server_error",
            code="no_available_account",
        )

    resolved = resolve_vivify_image_model(
        request.model,
        size=request.size,
        quality=request.quality,
        resolution=getattr(request, "resolution", None),
    )
    if resolved is None:
        raise ImageGenerationError(
            f"unsupported vivify image model: {request.model}",
            status_code=400,
            error_type="invalid_request_error",
            code="unsupported_model",
        )

    max_attempts = max(1, int(_cfg("vivify_retry_max_attempts", 3)))
    single_started = time.perf_counter()
    base_url = str(_cfg("vivify_base_url", "https://vivify.video"))

    # 本次费用（按已解析分辨率）：用于选号余额预筛，6 分号可接 1K、拒 2K/4K
    required_credits = int(
        resolved.get("credits")
        or credits_for_resolution(resolved.get("resolution") or request.size, 1)
        or 0
    ) or None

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

        # 1) session 准备（登录/复用 token）
        if request.progress_callback:
            request.progress_callback("preparing_conversation")
        prepare_started = time.perf_counter()
        _monitor_image_stage(
            request,
            "image_preparing_conversation",
            account_email=account_email,
            index=index,
            total=total,
            channel=CHANNEL,
            attempt=attempt,
        )
        session_token = resolve_account_session(account, base_url=base_url)
        _persist_session_if_changed(token, account, session_token)
        prepare_conversation_ms = int((time.perf_counter() - prepare_started) * 1000)
        if request.trace_image_perf:
            _monitor_image_stage(
                request,
                "image_preparing_conversation",
                prepare_conversation_ms=prepare_conversation_ms,
                account_email=account_email,
                index=index,
                total=total,
                channel=CHANNEL,
            )

        # 2) 提交上游任务
        if request.progress_callback:
            request.progress_callback("starting_generation")
        payload = payload_from_resolved(resolved, prompt=request.prompt, n=1)
        submit_started = time.perf_counter()
        _monitor_image_stage(
            request,
            "image_starting_generation",
            account_email=account_email,
            index=index,
            total=total,
            channel=CHANNEL,
            attempt=attempt,
        )
        submitted = vivify_submit(
            session_token,
            payload,
            base_url=base_url,
            proxy=proxy,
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
                channel=CHANNEL,
            )

        platform_id = str(submitted.get("id") or "").strip()
        status = str(submitted.get("status") or "").strip().lower()
        # 3) 轮询至终态（提交响应已是终态则跳过）
        resolve_started = time.perf_counter()
        if request.progress_callback:
            request.progress_callback("image_stream_resolve_start")
        _monitor_image_stage(
            request,
            "image_stream_resolve_start",
            account_email=account_email,
            index=index,
            total=total,
            channel=CHANNEL,
            attempt=attempt,
        )
        if platform_id and status not in {"success", "failed", "canceled", "cancelled", "succeeded", "completed", "done"}:
            task = vivify_wait_task(
                session_token,
                platform_id,
                base_url=base_url,
                proxy=proxy,
                poll_interval=float(_cfg("vivify_poll_interval_sec", 2)),
                poll_timeout=float(_cfg("vivify_gen_timeout_sec", 180)),
                cancel_check=lambda: _raise_if_request_cancelled(request),
            )
        elif platform_id or status in {"success", "succeeded", "completed", "done", "failed", "canceled", "cancelled"}:
            task = submitted
        else:
            raise VivifyRequestError("generate returned no platform task id")
        resolve_ms = int((time.perf_counter() - resolve_started) * 1000)
        upstream_id = str(task.get("id") or platform_id or "").strip() or None

        status = str(task.get("status") or "").strip().lower()
        if status not in {"success", "succeeded", "completed", "done"}:
            detail = str(
                task.get("error")
                or task.get("failReason")
                or task.get("message")
                or f"status={status}"
            )
            if request.trace_image_perf:
                _monitor_image_stage(
                    request,
                    "image_resolve_failed",
                    resolve_ms=resolve_ms,
                    status="failed",
                    account_email=account_email,
                    index=index,
                    total=total,
                    channel=CHANNEL,
                )
            raise VivifyRequestError(
                f"vivify task not successful: {detail}",
                status_code=502,
                upstream_id=upstream_id,
            )
        if request.trace_image_perf:
            _monitor_image_stage(
                request,
                "image_resolve_done",
                resolve_ms=resolve_ms,
                status="success",
                account_email=account_email,
                index=index,
                total=total,
                channel=CHANNEL,
            )

        urls = extract_image_urls(task)
        if not urls:
            raise VivifyRequestError(
                "vivify task succeeded but no image urls",
                status_code=502,
                upstream_id=upstream_id,
            )

        # 4) 下载结果图
        if request.progress_callback:
            request.progress_callback("receiving_image")
        download_started = time.perf_counter()
        image_bytes = vivify_fetch_bytes(urls[0], proxy=proxy)
        download_ms = int((time.perf_counter() - download_started) * 1000)
        if request.trace_image_perf:
            download_bytes = len(image_bytes or b"")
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
                channel=CHANNEL,
            )

        output = _vivify_image_result_output(request, image_bytes, index, total)
        output.account_email = account_email
        # 旁路积分渠道：成功不扣本地 quota，改为回写远端 remaining_credits
        estimated_cost = int(
            resolved.get("credits")
            or credits_for_resolution(resolved.get("resolution") or request.size, 1)
            or 0
        )
        _refresh_account_credits(
            token,
            account,
            session_token=session_token,
            base_url=base_url,
            proxy=proxy,
            estimated_cost=estimated_cost,
        )
        finalize_image_slot(True, quota_consumed=False, upstream_id=upstream_id)
        if request.trace_image_perf:
            _monitor_image_stage(
                request,
                "image_single_done",
                total_ms=int((time.perf_counter() - single_started) * 1000),
                prepare_conversation_ms=prepare_conversation_ms,
                generation_start_ms=generation_start_ms,
                resolve_ms=resolve_ms,
                download_ms=download_ms,
                status="success",
                account_email=account_email,
                index=index,
                total=total,
                channel=CHANNEL,
            )
        return [output]

    return _run_vivify_account_attempts(
        request,
        index=index,
        total=total,
        execute=execute,
        max_attempts=max_attempts,
        select_token=_select_with_credits,
    )


def stream_vivify_image_outputs(request: ConversationRequest) -> Iterator[ImageOutput]:
    """vivify 渠道并行/串行编排，形状对齐 stream_image_outputs_with_pool。"""
    if request.images:
        # P0 仅文生图；图生图 edits 留 P2
        raise ImageGenerationError(
            "vivify image edit is not supported yet",
            status_code=400,
            error_type="invalid_request_error",
            code="unsupported_model",
        )

    if request.n <= 1:
        for output in _generate_single_image_vivify(request, 1, 1):
            yield output
        return

    if not config.image_parallel_generation:
        for index in range(1, request.n + 1):
            for output in _generate_single_image_vivify(request, index, request.n):
                yield output
        return

    futures = {}
    results: dict[int, list[ImageOutput]] = {}
    errors: dict[int, Exception] = {}
    with ThreadPoolExecutor(max_workers=request.n) as executor:
        for index in range(1, request.n + 1):
            future = executor.submit(_generate_single_image_vivify, request, index, request.n)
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
                    "event": "vivify_image_parallel_generation_error",
                    "index": index,
                    "error": last_error[:300],
                })

    if errors:
        failed_indexes = sorted(errors.keys())
        success_indexes = sorted(results.keys())
        detail = "; ".join(f"index {i}: {errors[i]}" for i in failed_indexes)
        if not emitted:
            raise ImageGenerationError(
                image_stream_error_message(last_error or "no vivify account could generate images"),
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
            image_stream_error_message(last_error or "no vivify account could generate images"),
            conversation_id="",
            raw_error=last_error,
            upstream_error=last_error,
        )
