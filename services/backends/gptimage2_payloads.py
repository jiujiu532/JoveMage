"""gptimage2 文生图 / 图生图请求体与积分估算。"""

from __future__ import annotations

from typing import Any

from services.backends.gptimage2_constants import (
    DEFAULT_CREDITS_BASE,
    DEFAULT_QUALITY,
    DEFAULT_RESOLUTION,
    DEFAULT_SIZE,
    DEFAULT_UPSTREAM_MODEL,
    MEDIA_TYPE,
    PROVIDER,
    SCENE_IMAGE,
    SCENE_TEXT,
)
from services.backends.gptimage2_catalog import (
    map_quality,
    map_resolution,
    map_size,
    normalize_upstream_model,
)


def estimate_credits(
    base: int = DEFAULT_CREDITS_BASE,
    n: int = 1,
    quality: str = DEFAULT_QUALITY,
    resolution: str = DEFAULT_RESOLUTION,
) -> int:
    """镜像前端公式：base * n * (high?2:1) * (4K?2:1)。"""
    count = max(1, int(n or 1))
    base_val = int(base or DEFAULT_CREDITS_BASE)
    if base_val <= 0:
        base_val = DEFAULT_CREDITS_BASE
    mult = 1
    if str(quality or "").strip().lower() == "high":
        mult *= 2
    if str(resolution or "").strip().upper() == "4K":
        mult *= 2
    return base_val * count * mult


def build_text2image_payload(
    *,
    prompt: str,
    model: str = DEFAULT_UPSTREAM_MODEL,
    size: str = DEFAULT_SIZE,
    quality: str = DEFAULT_QUALITY,
    resolution: str = DEFAULT_RESOLUTION,
    n: int = 1,
    credits_base: int = DEFAULT_CREDITS_BASE,
) -> dict[str, Any]:
    prompt_text = str(prompt or "").strip()
    if not prompt_text:
        raise ValueError("prompt is required")
    count = max(1, min(10, int(n or 1)))
    aspect = map_size(size, DEFAULT_SIZE)
    qual = map_quality(quality, DEFAULT_QUALITY)
    res = map_resolution(resolution, DEFAULT_RESOLUTION)
    upstream = normalize_upstream_model(model)
    credits = estimate_credits(credits_base, count, qual, res)
    return {
        "mediaType": MEDIA_TYPE,
        "scene": SCENE_TEXT,
        "provider": PROVIDER,
        "model": upstream,
        "prompt": prompt_text,
        "options": {
            "size": aspect,
            "resolution": res,
            "quality": qual,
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
    quality: str = DEFAULT_QUALITY,
    resolution: str = DEFAULT_RESOLUTION,
    n: int = 1,
    credits_base: int = DEFAULT_CREDITS_BASE,
) -> dict[str, Any]:
    urls = [str(u).strip() for u in (image_urls or []) if str(u or "").strip()]
    if not urls:
        raise ValueError("image_urls is required")
    payload = build_text2image_payload(
        prompt=prompt,
        model=model,
        size=size,
        quality=quality,
        resolution=resolution,
        n=n,
        credits_base=credits_base,
    )
    payload["scene"] = SCENE_IMAGE
    options = dict(payload.get("options") or {})
    options["image_urls"] = urls
    # 图生图 size 常用 auto
    if not options.get("size"):
        options["size"] = "auto"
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
            quality=str(resolved.get("quality") or DEFAULT_QUALITY),
            resolution=str(resolved.get("resolution") or DEFAULT_RESOLUTION),
            n=n,
            credits_base=int(resolved.get("credits_base") or DEFAULT_CREDITS_BASE),
        )
    return build_text2image_payload(
        prompt=prompt,
        model=str(resolved.get("upstream_model") or DEFAULT_UPSTREAM_MODEL),
        size=str(resolved.get("size") or DEFAULT_SIZE),
        quality=str(resolved.get("quality") or DEFAULT_QUALITY),
        resolution=str(resolved.get("resolution") or DEFAULT_RESOLUTION),
        n=n,
        credits_base=int(resolved.get("credits_base") or DEFAULT_CREDITS_BASE),
    )
