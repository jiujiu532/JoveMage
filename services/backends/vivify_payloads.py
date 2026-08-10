"""vivify 文生图 / 图生图请求体与积分估算。

上游 options 使用 aspect_ratio + resolution；图生图用 image_input。
"""

from __future__ import annotations

from typing import Any

from services.backends.vivify_constants import (
    DEFAULT_RESOLUTION,
    DEFAULT_SIZE,
    DEFAULT_UPSTREAM_MODEL,
    MEDIA_TYPE,
    PROVIDER,
    SCENE_IMAGE,
    SCENE_TEXT,
)
from services.backends.vivify_catalog import (
    credits_for_resolution,
    map_resolution,
    map_size,
    normalize_upstream_model,
)


def estimate_credits(resolution: str = DEFAULT_RESOLUTION, n: int = 1) -> int:
    return credits_for_resolution(resolution, n)


def build_text2image_payload(
    *,
    prompt: str,
    model: str = DEFAULT_UPSTREAM_MODEL,
    size: str = DEFAULT_SIZE,
    resolution: str = DEFAULT_RESOLUTION,
    n: int = 1,
) -> dict[str, Any]:
    prompt_text = str(prompt or "").strip()
    if not prompt_text:
        raise ValueError("prompt is required")
    count = max(1, min(10, int(n or 1)))
    aspect = map_size(size, DEFAULT_SIZE)
    res = map_resolution(resolution, DEFAULT_RESOLUTION)
    upstream = normalize_upstream_model(model)
    credits = estimate_credits(res, count)
    return {
        "mediaType": MEDIA_TYPE,
        "scene": SCENE_TEXT,
        "provider": PROVIDER,
        "model": upstream,
        "prompt": prompt_text,
        "options": {
            "aspect_ratio": aspect,
            "resolution": res,
            "n": count,
        },
        "credits": credits,
    }


def build_image2image_payload(
    *,
    prompt: str,
    image_urls: list[str],
    model: str = DEFAULT_UPSTREAM_MODEL,
    size: str = DEFAULT_SIZE,
    resolution: str = DEFAULT_RESOLUTION,
    n: int = 1,
) -> dict[str, Any]:
    urls = [str(u).strip() for u in (image_urls or []) if str(u or "").strip()]
    if not urls:
        raise ValueError("image_urls is required")
    payload = build_text2image_payload(
        prompt=prompt,
        model=model,
        size=size,
        resolution=resolution,
        n=n,
    )
    payload["scene"] = SCENE_IMAGE
    options = dict(payload.get("options") or {})
    options["image_input"] = urls
    if not options.get("aspect_ratio"):
        options["aspect_ratio"] = "auto"
    payload["options"] = options
    return payload


def payload_from_resolved(
    resolved: dict[str, Any],
    *,
    prompt: str,
    n: int = 1,
    image_urls: list[str] | None = None,
) -> dict[str, Any]:
    """由 catalog resolve 结果构造 generate body。"""
    if image_urls:
        return build_image2image_payload(
            prompt=prompt,
            image_urls=image_urls,
            model=str(resolved.get("upstream_model") or DEFAULT_UPSTREAM_MODEL),
            size=str(resolved.get("size") or DEFAULT_SIZE),
            resolution=str(resolved.get("resolution") or DEFAULT_RESOLUTION),
            n=n,
        )
    return build_text2image_payload(
        prompt=prompt,
        model=str(resolved.get("upstream_model") or DEFAULT_UPSTREAM_MODEL),
        size=str(resolved.get("size") or DEFAULT_SIZE),
        resolution=str(resolved.get("resolution") or DEFAULT_RESOLUTION),
        n=n,
    )
