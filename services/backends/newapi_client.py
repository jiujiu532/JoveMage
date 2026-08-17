"""new-api 推理客户端（ELSS / ToksHub 共享）：/v1/images 与 /v1/models、URL 取回。

稳定 API（供图片编排代理调用，勿改名）：
- generate_image(access_token, prompt, *, model, channel_cfg, ...) -> {"created", "data", "usage"}
- edit_image(access_token, prompt, image_bytes, *, model, channel_cfg, ...) -> 同上
- fetch_bytes(url, *, proxy, timeout) -> bytes
- list_models(access_token, *, channel_cfg, ...) -> list[str]

认证：Authorization: Bearer <sk-...>；base = api_base（`https://api.elss.ai` 等）。
响应两种形态（对照 new-api 上游 relay_image.go）：
- 非流式 JSON：{"data": [{"url"|"b64_json"|"revised_prompt"}], "created", "usage"}
- 流式 SSE：事件 {"type":"image_generation.completed", url?/b64_json?/revised_prompt?}
两者都在这里统一成标准 OpenAI Images JSON 形状返回，编排层只消费 data[].{url|b64_json}。
"""

from __future__ import annotations

import json
from typing import Any

from curl_cffi import requests as curl_requests

from services.backends.newapi_auth import (
    DEFAULT_USER_AGENT,
    IMPERSONATE,
    _proxy_kwargs,
    _truncate,
)
from services.backends.newapi_errors import (
    NewApiAuthError,
    NewApiCreditsExhausted,
    NewApiRequestError,
    NewApiUpstreamTemporary,
    classify_biz_message,
    is_retryable_status,
)
from utils.diagnostics import redact_auth_diagnostic
from utils.log import logger


def _base(cfg: dict[str, Any]) -> str:
    return str(cfg.get("api_base") or "").rstrip("/")


def _bearer_headers(cfg: dict[str, Any], access_token: str, *, content_type: str | None = "application/json") -> dict[str, str]:
    origin = str(cfg.get("site_origin") or "").rstrip("/")
    headers: dict[str, str] = {
        "user-agent": DEFAULT_USER_AGENT,
        "accept": "application/json, text/event-stream, text/plain, */*",
        "accept-language": "en-US,en;q=0.9",
        "authorization": f"Bearer {str(access_token or '').strip()}",
    }
    if origin:
        headers["origin"] = origin
        headers["referer"] = f"{origin}/"
    if content_type is not None:
        headers["content-type"] = content_type
    return headers


def _raise_http(status: int, body: str, context: str) -> None:
    text = redact_auth_diagnostic(_truncate(body))
    low = text.lower()
    exc = classify_biz_message(text, code=status)
    if isinstance(exc, NewApiRequestError):
        if status in {401, 403} or "unauthorized" in low or "no auth" in low or "invalid api key" in low:
            exc = NewApiAuthError(f"{context} status {status}: {text}", status_code=status)
        elif is_retryable_status(status):
            exc = NewApiUpstreamTemporary(f"{context} status {status}: {text}", status_code=status)
        elif "insufficient" in low and ("quota" in low or "credit" in low):
            exc = NewApiCreditsExhausted(f"{context} status {status}: {text}", status_code=status)
        else:
            exc = NewApiRequestError(
                f"{context} status {status}: {text}",
                status_code=status,
                error_type=exc.error_type,
                code=status,
            )
    raise exc


def _request_json(
    method: str,
    url: str,
    *,
    cfg: dict[str, Any],
    access_token: str,
    proxy: str | None = None,
    session: Any | None = None,
    json_body: dict[str, Any] | None = None,
    data: Any = None,
    files: Any = None,
    headers: dict[str, str] | None = None,
    timeout: float | None = None,
) -> dict[str, Any]:
    client = session if session is not None else curl_requests
    kwargs: dict[str, Any] = {
        "headers": headers or {},
        "timeout": float(timeout or cfg.get("timeout") or 60.0),
        "impersonate": IMPERSONATE,
        **_proxy_kwargs(proxy, cfg),
    }
    if json_body is not None:
        kwargs["json"] = json_body
    if data is not None:
        kwargs["data"] = data
    if files is not None:
        kwargs["files"] = files
    try:
        resp = client.request(method, url, **kwargs)
    except Exception as exc:
        logger.warning(
            "newapi client %s %s network error: %s",
            method,
            url,
            redact_auth_diagnostic(str(exc))[:300],
        )
        raise NewApiUpstreamTemporary(
            f"{url} network error: {exc}",
            error_type="network",
        ) from exc
    body_text = resp.text or ""
    if resp.status_code >= 400:
        _raise_http(resp.status_code, body_text, url)
    content_type = str(resp.headers.get("content-type") or "")
    if "text/event-stream" in content_type.lower():
        return _parse_image_sse(body_text, context=url)
    if not str(body_text).strip():
        raise NewApiRequestError(f"{url} empty response", status_code=resp.status_code)
    try:
        payload = resp.json()
    except Exception as exc:
        raise NewApiRequestError(
            f"{url} decode: {_truncate(body_text, 200)}",
            status_code=resp.status_code,
        ) from exc
    if not isinstance(payload, dict):
        raise NewApiRequestError(f"{url} non-object response", status_code=resp.status_code)
    if "error" in payload:
        err = payload.get("error")
        if isinstance(err, dict):
            _raise_http(resp.status_code or 400, json.dumps(err), url)
        _raise_http(resp.status_code or 400, str(err), url)
    return payload


def _parse_image_sse(body: str, *, context: str) -> dict[str, Any]:
    """解析 new-api 流式图片 SSE，返回标准 {"created","data","usage"}。

    事件形如 {"type":"image_generation.completed","created_at":..., url?/b64_json?/revised_prompt?, usage?}。
    """
    items: list[dict[str, Any]] = []
    usage: dict[str, Any] | None = None
    created: int | None = None
    for line in (body or "").splitlines():
        line = line.strip()
        if not line.startswith("data:"):
            continue
        data_text = line[len("data:"):].strip()
        if not data_text or data_text == "[DONE]":
            continue
        try:
            event = json.loads(data_text)
        except Exception:
            continue
        if not isinstance(event, dict):
            continue
        event_type = str(event.get("type") or "").lower()
        if created is None and event.get("created_at") is not None:
            try:
                created = int(event.get("created_at"))
            except (TypeError, ValueError):
                pass
        if isinstance(event.get("usage"), dict):
            usage = event.get("usage")
        url = str(event.get("url") or "").strip()
        b64 = str(event.get("b64_json") or "").strip()
        revised = str(event.get("revised_prompt") or "").strip()
        if not url and not b64:
            continue
        item: dict[str, Any] = {}
        if b64:
            item["b64_json"] = b64
        if url:
            item["url"] = url
        if revised:
            item["revised_prompt"] = revised
        items.append(item)
    if not items:
        # 无图片事件不视为异常——交给编排层按「无图生成」处理
        logger.warning("newapi image SSE %s: no image_generation.completed events", context)
    return {"created": created, "data": items, "usage": usage}


def _normalize_image_response(payload: dict[str, Any], *, context: str) -> dict[str, Any]:
    data = payload.get("data")
    if not isinstance(data, list):
        data = []
    items: list[dict[str, Any]] = []
    for entry in data:
        if not isinstance(entry, dict):
            continue
        item: dict[str, Any] = {}
        url = str(entry.get("url") or "").strip()
        b64 = str(entry.get("b64_json") or "").strip()
        revised = str(entry.get("revised_prompt") or "").strip()
        if not url and not b64:
            continue
        if b64:
            item["b64_json"] = b64
        if url:
            item["url"] = url
        if revised:
            item["revised_prompt"] = revised
        items.append(item)
    created = payload.get("created")
    try:
        created_int = int(created) if created is not None else None
    except (TypeError, ValueError):
        created_int = None
    usage = payload.get("usage") if isinstance(payload.get("usage"), dict) else None
    return {"created": created_int, "data": items, "usage": usage}


def generate_image(
    access_token: str,
    prompt: str,
    *,
    model: str,
    channel_cfg: dict[str, Any],
    proxy: str | None = None,
    session: Any | None = None,
    n: int = 1,
    size: str | None = None,
    quality: str | None = None,
    style: str | None = None,
    response_format: str | None = None,
    timeout: float | None = None,
) -> dict[str, Any]:
    """POST {api_base}/v1/images/generations（Bearer sk-）。

    返回 {"created": int|None, "data": [{"url"|"b64_json", "revised_prompt"?}], "usage": dict|None}。
    """
    token = str(access_token or "").strip()
    model_text = str(model or "").strip()
    prompt_text = str(prompt or "").strip()
    if not token:
        raise NewApiAuthError("generate_image: access_token required", status_code=401)
    if not model_text:
        raise NewApiRequestError("generate_image: model required", status_code=400)
    body: dict[str, Any] = {"model": model_text, "prompt": prompt_text, "n": max(1, int(n or 1))}
    if size:
        body["size"] = str(size)
    if quality:
        body["quality"] = str(quality)
    if style:
        body["style"] = str(style)
    if response_format:
        body["response_format"] = str(response_format)
    url = f"{_base(channel_cfg)}/v1/images/generations"
    headers = _bearer_headers(channel_cfg, token)
    payload = _request_json(
        "POST",
        url,
        cfg=channel_cfg,
        access_token=token,
        proxy=proxy,
        session=session,
        json_body=body,
        headers=headers,
        timeout=timeout,
    )
    return _normalize_image_response(payload, context=url)


def edit_image(
    access_token: str,
    prompt: str,
    image_bytes: bytes,
    *,
    model: str,
    channel_cfg: dict[str, Any],
    proxy: str | None = None,
    session: Any | None = None,
    n: int = 1,
    size: str | None = None,
    response_format: str | None = None,
    filename: str = "image.png",
    timeout: float | None = None,
) -> dict[str, Any]:
    """POST {api_base}/v1/images/edits（multipart；图生图/编辑）。

    返回形状同 generate_image。
    """
    token = str(access_token or "").strip()
    model_text = str(model or "").strip()
    prompt_text = str(prompt or "").strip()
    if not token:
        raise NewApiAuthError("edit_image: access_token required", status_code=401)
    if not model_text:
        raise NewApiRequestError("edit_image: model required", status_code=400)
    if not image_bytes:
        raise NewApiRequestError("edit_image: image_bytes required", status_code=400)
    fields: list[tuple[str, str]] = [
        ("model", model_text),
        ("prompt", prompt_text),
        ("n", str(max(1, int(n or 1)))),
    ]
    if size:
        fields.append(("size", str(size)))
    if response_format:
        fields.append(("response_format", str(response_format)))
    files = [("image", (str(filename or "image.png"), bytes(image_bytes)))]
    url = f"{_base(channel_cfg)}/v1/images/edits"
    headers = _bearer_headers(channel_cfg, token, content_type=None)
    payload = _request_json(
        "POST",
        url,
        cfg=channel_cfg,
        access_token=token,
        proxy=proxy,
        session=session,
        data=fields,
        files=files,
        headers=headers,
        timeout=timeout,
    )
    return _normalize_image_response(payload, context=url)


def fetch_bytes(
    url: str,
    *,
    proxy: str | None = None,
    timeout: float = 60.0,
) -> bytes:
    """下载 new-api CDN / 任意 http(s) URL → bytes。

    编排层拿到的 data[].url 必须先取回成字节再进 image_storage_service.save()，
    new-api 的存储 URL 不可透传。
    """
    target = str(url or "").strip()
    if not target:
        raise NewApiRequestError("fetch_bytes: url required", status_code=400)
    headers = {
        "user-agent": DEFAULT_USER_AGENT,
        "accept": "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8",
        "accept-language": "en-US,en;q=0.9",
    }
    try:
        resp = curl_requests.get(
            target,
            headers=headers,
            timeout=float(timeout or 60.0),
            impersonate=IMPERSONATE,
            **_proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise NewApiUpstreamTemporary(
            f"fetch image network error: {exc}",
            error_type="network",
        ) from exc
    if resp.status_code >= 400:
        raise NewApiUpstreamTemporary(
            f"fetch image status {resp.status_code}",
            status_code=resp.status_code,
        )
    content = resp.content or b""
    if not content:
        raise NewApiRequestError("fetch image empty body", status_code=resp.status_code)
    return bytes(content)


def list_models(
    access_token: str,
    *,
    channel_cfg: dict[str, Any],
    proxy: str | None = None,
    session: Any | None = None,
    timeout: float | None = None,
) -> list[str]:
    """GET {api_base}/v1/models → 模型 id 列表（按 key 过滤）。

    目录校准用；编排层/目录服务在注册后调一次。
    """
    token = str(access_token or "").strip()
    if not token:
        raise NewApiAuthError("list_models: access_token required", status_code=401)
    url = f"{_base(channel_cfg)}/v1/models"
    headers = _bearer_headers(channel_cfg, token)
    client = session if session is not None else curl_requests
    try:
        resp = client.get(
            url,
            headers=headers,
            timeout=float(timeout or channel_cfg.get("timeout") or 30.0),
            impersonate=IMPERSONATE,
            **_proxy_kwargs(proxy, channel_cfg),
        )
    except Exception as exc:
        raise NewApiUpstreamTemporary(
            f"{url} network error: {exc}",
            error_type="network",
        ) from exc
    body_text = resp.text or ""
    if resp.status_code >= 400:
        _raise_http(resp.status_code, body_text, url)
    try:
        payload = resp.json()
    except Exception as exc:
        raise NewApiRequestError(f"{url} decode: {_truncate(body_text, 200)}") from exc
    data = payload.get("data") if isinstance(payload, dict) else None
    if not isinstance(data, list):
        return []
    out: list[str] = []
    for entry in data:
        if isinstance(entry, dict):
            mid = str(entry.get("id") or "").strip()
        elif isinstance(entry, str):
            mid = entry.strip()
        else:
            continue
        if mid:
            out.append(mid)
    return out
