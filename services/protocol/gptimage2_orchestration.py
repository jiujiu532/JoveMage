"""gptimage2.im 图像编排：选号占槽 → generate/轮询 → finalize/账本/熔断。

镜像 firefly_orchestration 的文生图链路；P0 只做文生图（edits 留 P2）。
本模块所有函数运行在线程池 worker 内（curl_cffi 同步阻塞）。
"""

from __future__ import annotations

import base64
import time
from concurrent.futures import ThreadPoolExecutor, as_completed
from typing import Any, Callable, Iterator

from services.account_service import ImageAccountSelectionError, account_service
from services.backends.gptimage2_catalog import resolve_gptimage2_image_model
from services.backends.gptimage2_client import (
    extract_image_urls,
    fetch_bytes as gptimage2_fetch_bytes,
    generate_and_wait as gptimage2_generate,
    resolve_account_session,
)
from services.backends.gptimage2_errors import (
    GptImage2AuthError,
    GptImage2CreditsExhausted,
    GptImage2RequestError,
    GptImage2UpstreamTemporary,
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


def _gptimage2_image_result_output(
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


def _run_gptimage2_account_attempts(
    request: ConversationRequest,
    *,
    index: int,
    total: int,
    execute: ExecuteAttempt,
    max_attempts: int,
    select_token: SelectToken | None = None,
) -> list[ImageOutput]:
    """选号占槽 → execute → 错误分类/换号/放槽（gptimage2 版）。"""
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
                    "gptimage2 account pool exhausted after retries",
                    status_code=503,
                    error_type="server_error",
                    code="no_available_account",
                )
            break
        attempted_tokens.add(token)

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
                    "event": "gptimage2_image_account_result_update_failed",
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
                    "event": "gptimage2_channel_circuit_record_failed",
                    "channel": ledger_channel,
                    "success": success,
                    "error": diagnostic_excerpt(circuit_exc, 500),
                })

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
        except GptImage2CreditsExhausted as exc:
            try:
                account_service.report_exhausted(token, reason="insufficient_credits")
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
                    "event": "gptimage2_report_exhausted_failed",
                    "account_email": account_email,
                    "error": diagnostic_excerpt(report_exc, 500),
                })
                finalize_image_slot(
                    False,
                    failure=image_failure("image_quota_exhausted", raw_detail=str(exc)),
                )
            last_error = ImageGenerationError(
                str(exc) or "gptimage2 credits exhausted",
                status_code=429,
                error_type="insufficient_quota",
                code="insufficient_quota",
                account_email=account_email,
                raw_error=str(exc),
                upstream_error=str(exc),
            )
            continue
        except GptImage2AuthError as exc:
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
                status_code=401,
                error_type="authentication_error",
                code="auth_invalid",
                account_email=account_email,
                raw_error=str(exc),
                upstream_error=str(exc),
            )
            continue
        except GptImage2UpstreamTemporary as exc:
            finalize_image_slot(
                False,
                failure=image_failure("upstream_unavailable", raw_detail=str(exc)),
                upstream_id=str(getattr(exc, "upstream_id", "") or "").strip() or None,
            )
            last_error = ImageGenerationError(
                str(exc) or "gptimage2 upstream temporary failure",
                status_code=503,
                error_type="server_error",
                code="upstream_unavailable",
                account_email=account_email,
                raw_error=str(exc),
                upstream_error=str(exc),
            )
            continue
        except GptImage2RequestError as exc:
            finalize_image_slot(
                False,
                failure=image_failure("upstream_error", raw_detail=str(exc)),
                upstream_id=str(getattr(exc, "upstream_id", "") or "").strip() or None,
            )
            raise ImageGenerationError(
                str(exc) or "gptimage2 request failed",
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
        "gptimage2 image generation failed after retries",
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
            "event": "gptimage2_session_persist_failed",
            "error": diagnostic_excerpt(exc, 300),
        })


def _generate_single_image_gptimage2(
    request: ConversationRequest,
    index: int,
    total: int,
) -> list[ImageOutput]:
    """gptimage2 单图：选号占槽 → resolve session → generate/轮询 → fetch → finalize。"""
    if not _cfg("gptimage2_enabled", False):
        raise ImageGenerationError(
            "gptimage2 channel is disabled",
            status_code=503,
            error_type="server_error",
            code="no_available_account",
        )

    resolved = resolve_gptimage2_image_model(
        request.model,
        size=request.size,
        quality=request.quality,
    )
    if resolved is None:
        raise ImageGenerationError(
            f"unsupported gptimage2 image model: {request.model}",
            status_code=400,
            error_type="invalid_request_error",
            code="unsupported_model",
        )

    max_attempts = max(1, int(_cfg("gptimage2_retry_max_attempts", 3)))
    single_started = time.perf_counter()
    base_url = str(_cfg("gptimage2_base_url", "https://gptimage2.im"))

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
            request.progress_callback("starting_generation")
        _monitor_image_stage(
            request,
            "image_generation_start",
            account_email=account_email,
            index=index,
            total=total,
            channel=CHANNEL,
            attempt=attempt,
        )

        session_token = resolve_account_session(account, base_url=base_url)
        _persist_session_if_changed(token, account, session_token)

        payload = payload_from_resolved(resolved, prompt=request.prompt, n=1)
        gen_started = time.perf_counter()
        task = gptimage2_generate(
            session_token,
            payload,
            base_url=base_url,
            proxy=proxy,
            poll_interval=float(_cfg("gptimage2_poll_interval_sec", 2)),
            poll_timeout=float(_cfg("gptimage2_gen_timeout_sec", 180)),
            cancel_check=lambda: _raise_if_request_cancelled(request),
        )
        gen_ms = int((time.perf_counter() - gen_started) * 1000)
        upstream_id = str(task.get("id") or "").strip() or None

        status = str(task.get("status") or "").strip().lower()
        if status not in {"success", "succeeded", "completed", "done"}:
            detail = str(
                task.get("error")
                or task.get("failReason")
                or task.get("message")
                or f"status={status}"
            )
            raise GptImage2RequestError(
                f"gptimage2 task not successful: {detail}",
                status_code=502,
                upstream_id=upstream_id,
            )

        urls = extract_image_urls(task)
        if not urls:
            raise GptImage2RequestError(
                "gptimage2 task succeeded but no image urls",
                status_code=502,
                upstream_id=upstream_id,
            )
        image_bytes = gptimage2_fetch_bytes(urls[0], proxy=proxy)

        output = _gptimage2_image_result_output(request, image_bytes, index, total)
        output.account_email = account_email
        finalize_image_slot(True, quota_consumed=False, upstream_id=upstream_id)
        if request.trace_image_perf:
            _monitor_image_stage(
                request,
                "image_single_done",
                total_ms=int((time.perf_counter() - single_started) * 1000),
                gen_ms=gen_ms,
                status="success",
                account_email=account_email,
                index=index,
                total=total,
                channel=CHANNEL,
            )
        return [output]

    return _run_gptimage2_account_attempts(
        request,
        index=index,
        total=total,
        execute=execute,
        max_attempts=max_attempts,
    )


def stream_gptimage2_image_outputs(request: ConversationRequest) -> Iterator[ImageOutput]:
    """gptimage2 渠道并行/串行编排，形状对齐 stream_image_outputs_with_pool。"""
    if request.images:
        # P0 仅文生图；图生图 edits 留 P2
        raise ImageGenerationError(
            "gptimage2 image edit is not supported yet",
            status_code=400,
            error_type="invalid_request_error",
            code="unsupported_model",
        )

    if request.n <= 1:
        for output in _generate_single_image_gptimage2(request, 1, 1):
            yield output
        return

    if not config.image_parallel_generation:
        for index in range(1, request.n + 1):
            for output in _generate_single_image_gptimage2(request, index, request.n):
                yield output
        return

    futures = {}
    results: dict[int, list[ImageOutput]] = {}
    errors: dict[int, Exception] = {}
    with ThreadPoolExecutor(max_workers=request.n) as executor:
        for index in range(1, request.n + 1):
            future = executor.submit(_generate_single_image_gptimage2, request, index, request.n)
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
                    "index": index,
                    "error": last_error[:300],
                })

    if errors:
        failed_indexes = sorted(errors.keys())
        success_indexes = sorted(results.keys())
        detail = "; ".join(f"index {i}: {errors[i]}" for i in failed_indexes)
        if not emitted:
            raise ImageGenerationError(
                image_stream_error_message(last_error or "no gptimage2 account could generate images"),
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
            image_stream_error_message(last_error or "no gptimage2 account could generate images"),
            conversation_id="",
            raw_error=last_error,
            upstream_error=last_error,
        )
