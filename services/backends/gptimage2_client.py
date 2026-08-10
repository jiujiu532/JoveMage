"""gptimage2.im 3P 客户端：generate / query / wait / credits / upload / fetch。"""

from __future__ import annotations

import json
import time
from typing import Any

from curl_cffi import requests as curl_requests

from services.backends.gptimage2_auth import ensure_session_token
from services.backends.gptimage2_constants import (
    DEFAULT_BASE_URL,
    IMPERSONATE,
    auth_headers,
    browser_headers,
    proxy_kwargs,
)
from services.backends.gptimage2_errors import (
    GptImage2AuthError,
    GptImage2CreditsExhausted,
    GptImage2RequestError,
    GptImage2UpstreamTemporary,
    classify_biz_message,
    is_retryable_status,
)
from utils.diagnostics import redact_auth_diagnostic
from utils.log import logger


def _base(url: str | None) -> str:
    return str(url or DEFAULT_BASE_URL).rstrip("/")


def _truncate(text: str, n: int = 300) -> str:
    s = str(text or "")
    return s if len(s) <= n else s[:n] + "..."


def _looks_url(s: str) -> bool:
    return s.startswith("http://") or s.startswith("https://")


def _unwrap_json(raw: Any) -> Any:
    if raw is None:
        return None
    if isinstance(raw, (dict, list)):
        return raw
    if isinstance(raw, (bytes, bytearray)):
        try:
            raw = raw.decode("utf-8")
        except Exception:
            return None
    if isinstance(raw, str):
        text = raw.strip()
        if not text or text == "null":
            return None
        try:
            return json.loads(text)
        except Exception:
            return None
    return None


def _collect_urls(value: Any) -> list[str]:
    if value is None:
        return []
    if isinstance(value, str):
        return [value] if _looks_url(value.strip()) else []
    if isinstance(value, list):
        out: list[str] = []
        for item in value:
            out.extend(_collect_urls(item))
        return out
    if isinstance(value, dict):
        for key in ("url", "uri", "image", "src", "imageUrl", "image_url"):
            s = value.get(key)
            if isinstance(s, str) and _looks_url(s.strip()):
                return [s.strip()]
        return []
    return []


def extract_image_urls(task: dict[str, Any] | None) -> list[str]:
    """从 finished task 抽 CDN / 上游 URL。"""
    if not isinstance(task, dict):
        return []
    out: list[str] = []
    task_info = _unwrap_json(task.get("taskInfo") or task.get("task_info"))
    if isinstance(task_info, dict):
        images = task_info.get("images")
        if isinstance(images, list):
            for item in images:
                if isinstance(item, dict):
                    u = str(item.get("imageUrl") or item.get("url") or "").strip()
                    if u:
                        out.append(u)
                elif isinstance(item, str) and _looks_url(item):
                    out.append(item.strip())
    task_result = _unwrap_json(task.get("taskResult") or task.get("task_result"))
    if isinstance(task_result, dict):
        results = task_result.get("results")
        if isinstance(results, list):
            for item in results:
                if isinstance(item, str) and _looks_url(item.strip()):
                    out.append(item.strip())
        result_data = task_result.get("result_data")
        if isinstance(result_data, list):
            for item in result_data:
                if isinstance(item, dict):
                    u = str(item.get("url") or "").strip()
                    if u:
                        out.append(u)
        out.extend(_collect_urls(task_result.get("images")))
        out.extend(_collect_urls(task_result.get("output")))
        out.extend(_collect_urls(task_result.get("data")))
    # 去重保序
    seen: set[str] = set()
    unique: list[str] = []
    for u in out:
        u = str(u).strip()
        if not u or u in seen:
            continue
        seen.add(u)
        unique.append(u)
    return unique


def _raise_http(status: int, body: str, context: str) -> None:
    text = redact_auth_diagnostic(_truncate(body))
    low = text.lower()
    if status in {401, 403} or "no auth" in low:
        raise GptImage2AuthError(
            f"{context} status {status}: {text}",
            status_code=status,
        )
    if is_retryable_status(status):
        raise GptImage2UpstreamTemporary(
            f"{context} status {status}: {text}",
            status_code=status,
        )
    if "insufficient credit" in low:
        raise GptImage2CreditsExhausted(
            f"{context}: {text}",
            status_code=429,
        )
    raise GptImage2RequestError(
        f"{context} status {status}: {text}",
        status_code=status,
    )


def _post_json(
    path: str,
    payload: dict[str, Any] | None,
    *,
    session_token: str,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 60.0,
) -> Any:
    url = f"{_base(base_url)}{path}"
    headers = auth_headers(session_token, base_url=base_url)
    try:
        resp = curl_requests.post(
            url,
            headers=headers,
            json=payload if payload is not None else {},
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        logger.warning(
            "gptimage2 post %s network error: %s",
            path,
            redact_auth_diagnostic(str(exc))[:300],
        )
        raise GptImage2UpstreamTemporary(
            f"{path} network error: {exc}",
            error_type="network",
        ) from exc
    raw = resp.text or ""
    if resp.status_code >= 400:
        _raise_http(resp.status_code, raw, path)
    if not str(raw).strip():
        return None
    try:
        return resp.json()
    except Exception as exc:
        raise GptImage2RequestError(
            f"{path} decode: {_truncate(raw, 200)}",
            status_code=resp.status_code,
        ) from exc


def post_biz(
    path: str,
    payload: dict[str, Any] | None,
    *,
    session_token: str,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 60.0,
) -> Any:
    """业务 envelope：{code,message,data}；code!=0 抛分类异常。"""
    env = _post_json(
        path,
        payload,
        session_token=session_token,
        base_url=base_url,
        proxy=proxy,
        timeout=timeout,
    )
    if not isinstance(env, dict):
        return env
    # better-auth 风格无 envelope 时直接返回
    if "code" not in env and "data" not in env:
        return env
    code = env.get("code")
    try:
        code_int = int(code) if code is not None else 0
    except (TypeError, ValueError):
        code_int = 0
    if code_int != 0:
        msg = str(env.get("message") or "upstream error")
        raise classify_biz_message(msg, code=code_int)
    data = env.get("data")
    return data


def get_credits(
    session_token: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
) -> int:
    data = post_biz(
        "/api/user/get-user-credits",
        {},
        session_token=session_token,
        base_url=base_url,
        proxy=proxy,
    )
    if isinstance(data, dict):
        for key in ("remainingCredits", "remaining_credits", "credits", "available"):
            if key in data:
                try:
                    return int(data.get(key) or 0)
                except (TypeError, ValueError):
                    continue
    try:
        return int(data or 0)
    except (TypeError, ValueError):
        return 0


def generate(
    session_token: str,
    payload: dict[str, Any],
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 60.0,
) -> dict[str, Any]:
    data = post_biz(
        "/api/ai/generate",
        payload,
        session_token=session_token,
        base_url=base_url,
        proxy=proxy,
        timeout=timeout,
    )
    if not isinstance(data, dict):
        raise GptImage2RequestError("generate returned empty task")
    return data


def query_task(
    session_token: str,
    task_id: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 60.0,
) -> dict[str, Any]:
    tid = str(task_id or "").strip()
    if not tid:
        raise GptImage2RequestError("taskId is required")
    data = post_biz(
        "/api/ai/query",
        {"taskId": tid},
        session_token=session_token,
        base_url=base_url,
        proxy=proxy,
        timeout=timeout,
    )
    if not isinstance(data, dict):
        raise GptImage2RequestError("query returned empty task")
    return data


def wait_task(
    session_token: str,
    task_id: str,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    poll_interval: float = 2.0,
    poll_timeout: float = 180.0,
    cancel_check: Any | None = None,
) -> dict[str, Any]:
    """轮询至 success/failed/canceled 或超时。"""
    deadline = time.time() + max(5.0, float(poll_timeout or 180.0))
    interval = max(0.5, float(poll_interval or 2.0))
    last: dict[str, Any] | None = None
    while True:
        if callable(cancel_check):
            cancel_check()
        last = query_task(
            session_token,
            task_id,
            base_url=base_url,
            proxy=proxy,
        )
        status = str(last.get("status") or "").strip().lower()
        if status in {"success", "failed", "canceled", "cancelled"}:
            return last
        if time.time() >= deadline:
            raise GptImage2UpstreamTemporary(
                f"poll timeout after {poll_timeout}s (last status={status})",
                status_code=504,
                upstream_id=task_id,
            )
        time.sleep(interval)


def generate_and_wait(
    session_token: str,
    payload: dict[str, Any],
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    poll_interval: float = 2.0,
    poll_timeout: float = 180.0,
    cancel_check: Any | None = None,
) -> dict[str, Any]:
    task = generate(session_token, payload, base_url=base_url, proxy=proxy)
    # 平台 UUID：字段 id（非 evolink taskId）
    platform_id = str(task.get("id") or "").strip()
    if not platform_id:
        # 已终态则直接返回
        status = str(task.get("status") or "").strip().lower()
        if status in {"success", "failed", "canceled", "cancelled"}:
            return task
        raise GptImage2RequestError("generate returned no platform task id")
    return wait_task(
        session_token,
        platform_id,
        base_url=base_url,
        proxy=proxy,
        poll_interval=poll_interval,
        poll_timeout=poll_timeout,
        cancel_check=cancel_check,
    )


def upload_image(
    session_token: str,
    filename: str,
    content: bytes,
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
    timeout: float = 60.0,
) -> str:
    """multipart 上传，返回 CDN URL。"""
    url = f"{_base(base_url)}/api/storage/upload-image"
    headers = auth_headers(session_token, base_url=base_url, content_type=None)
    files = {"files": (filename or "image.png", content)}
    try:
        resp = curl_requests.post(
            url,
            headers=headers,
            files=files,
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise GptImage2UpstreamTemporary(
            f"upload network error: {exc}",
            error_type="network",
        ) from exc
    raw = resp.text or ""
    if resp.status_code >= 400:
        _raise_http(resp.status_code, raw, "upload")
    try:
        env = resp.json()
    except Exception as exc:
        raise GptImage2RequestError(f"upload decode: {_truncate(raw, 200)}") from exc
    if isinstance(env, dict) and "code" in env:
        try:
            code_int = int(env.get("code") or 0)
        except (TypeError, ValueError):
            code_int = 0
        if code_int != 0:
            raise classify_biz_message(str(env.get("message") or "upload failed"), code=code_int)
        data = env.get("data")
    else:
        data = env
    if isinstance(data, dict):
        urls = data.get("urls")
        if isinstance(urls, list) and urls:
            return str(urls[0]).strip()
        for key in ("url", "imageUrl", "image_url"):
            if data.get(key):
                return str(data.get(key)).strip()
    raise GptImage2RequestError("upload returned no urls")


def fetch_bytes(
    url: str,
    *,
    proxy: str | None = None,
    timeout: float = 60.0,
) -> bytes:
    target = str(url or "").strip()
    if not target:
        raise GptImage2RequestError("fetch url is required")
    headers = browser_headers()
    try:
        resp = curl_requests.get(
            target,
            headers=headers,
            timeout=timeout,
            impersonate=IMPERSONATE,
            **proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise GptImage2UpstreamTemporary(
            f"fetch image network error: {exc}",
            error_type="network",
        ) from exc
    if resp.status_code >= 400:
        raise GptImage2UpstreamTemporary(
            f"fetch image status {resp.status_code}",
            status_code=resp.status_code,
        )
    content = resp.content or b""
    if not content:
        raise GptImage2RequestError("fetch image empty body")
    return bytes(content)


def resolve_account_session(
    account: dict[str, Any],
    *,
    base_url: str = DEFAULT_BASE_URL,
    proxy: str | None = None,
) -> str:
    """从账号记录取/刷新 session_token。"""
    if not isinstance(account, dict):
        raise GptImage2AuthError("account required")
    session_token = str(
        account.get("session_token")
        or account.get("access_token")
        or ""
    ).strip()
    email = str(account.get("email") or "").strip()
    password = str(account.get("password") or "")
    account_proxy = str(account.get("proxy") or "").strip() or proxy
    return ensure_session_token(
        session_token=session_token,
        email=email,
        password=password,
        base_url=base_url,
        proxy=account_proxy,
    )
