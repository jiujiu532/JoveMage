"""gptimage2 图像模型目录 + size/quality/resolution 映射。

对照 gptimage2-openai/internal/server/mapping.go。
"""

from __future__ import annotations

import math
import re
from typing import Any

from services.backends.gptimage2_constants import (
    DEFAULT_CHANNEL_MODEL,
    DEFAULT_QUALITY,
    DEFAULT_RESOLUTION,
    DEFAULT_SIZE,
    DEFAULT_UPSTREAM_MODEL,
)

CHANNEL_PREFIX = "gptimage2-"

SUPPORTED_RATIOS: tuple[str, ...] = (
    "1:1",
    "1:2",
    "2:1",
    "1:3",
    "3:1",
    "2:3",
    "3:2",
    "3:4",
    "4:3",
    "4:5",
    "5:4",
    "9:16",
    "16:9",
    "9:21",
    "21:9",
)

GPTIMAGE2_IMAGE_FAMILIES: dict[str, dict[str, Any]] = {
    DEFAULT_CHANNEL_MODEL: {
        "upstream_model": DEFAULT_UPSTREAM_MODEL,
        "description": "GPT Image 2 (gptimage2.im)",
        "resolutions": ("1K", "2K", "4K"),
        "qualities": ("low", "medium", "high"),
        "default_resolution": DEFAULT_RESOLUTION,
        "default_quality": DEFAULT_QUALITY,
        "default_size": DEFAULT_SIZE,
        "credits_base": 5,
    },
}

_FAMILY_ORDER: tuple[str, ...] = (DEFAULT_CHANNEL_MODEL,)

_PIXEL_ALIASES: dict[str, str] = {
    "256x256": "1:1",
    "512x512": "1:1",
    "1024x1024": "1:1",
    "2048x2048": "1:1",
    "4096x4096": "1:1",
    "1792x1024": "16:9",
    "1920x1080": "16:9",
    "2560x1440": "16:9",
    "3840x2160": "16:9",
    "1024x1792": "9:16",
    "1080x1920": "9:16",
    "1440x2560": "9:16",
    "2160x3840": "9:16",
    "1024x768": "4:3",
    "1600x1200": "4:3",
    "2048x1536": "4:3",
    "768x1024": "3:4",
    "1200x1600": "3:4",
    "1536x2048": "3:4",
    "1536x1024": "3:2",
    "1024x682": "3:2",
    "1024x1536": "2:3",
    "682x1024": "2:3",
    "1280x1024": "5:4",
    "1600x1280": "5:4",
    "1024x1280": "4:5",
    "1280x1600": "4:5",
    "2048x1024": "2:1",
    "1920x960": "2:1",
    "1024x2048": "1:2",
    "960x1920": "1:2",
    "2520x1080": "21:9",
    "3440x1440": "21:9",
    "1080x2520": "9:21",
    "1440x3440": "9:21",
}


def list_gptimage2_image_families() -> list[str]:
    return [fid for fid in _FAMILY_ORDER if fid in GPTIMAGE2_IMAGE_FAMILIES]


def strip_channel_prefix(model: object) -> str:
    text = str(model or "").strip()
    low = text.lower()
    if low.startswith(CHANNEL_PREFIX):
        return text[len(CHANNEL_PREFIX) :].strip() or DEFAULT_UPSTREAM_MODEL
    return text or DEFAULT_UPSTREAM_MODEL


def normalize_upstream_model(model: object, default: str = DEFAULT_UPSTREAM_MODEL) -> str:
    text = str(model or "").strip()
    if not text or text.lower() in {"dall-e-2", "dall-e-3", "gpt-image-1"}:
        return default
    if "/" in text:
        text = text.rsplit("/", 1)[-1].strip()
    stripped = strip_channel_prefix(text)
    low = stripped.lower()
    if low in {"gpt-image-2", "gptimage2", "gpt-image2"}:
        return DEFAULT_UPSTREAM_MODEL
    return stripped or default


def _gcd(a: int, b: int) -> int:
    while b:
        a, b = b, a % b
    return a or 1


def _normalize_ratio_token(s: str) -> str:
    text = str(s or "").strip()
    if text.lower() == "auto":
        return "auto"
    if "x" in text.lower() and ":" not in text:
        return text
    parts = text.replace("：", ":").split(":")
    if len(parts) != 2:
        return text
    try:
        w = int(parts[0].strip())
        h = int(parts[1].strip())
    except ValueError:
        return text
    if w <= 0 or h <= 0:
        return text
    return f"{w}:{h}"


def _is_supported_ratio(s: str) -> bool:
    token = _normalize_ratio_token(s)
    return token in SUPPORTED_RATIOS or token == "auto"


def _nearest_ratio(w: int, h: int, default: str = DEFAULT_SIZE) -> str:
    if w <= 0 or h <= 0:
        return default
    g = _gcd(w, h)
    exact = f"{w // g}:{h // g}"
    if _is_supported_ratio(exact):
        return exact
    target = w / h
    best = default
    best_diff = math.inf
    for ratio in SUPPORTED_RATIOS:
        rw_s, rh_s = ratio.split(":")
        rw, rh = int(rw_s), int(rh_s)
        diff = abs(target - (rw / rh))
        if diff < best_diff:
            best_diff = diff
            best = ratio
    return best


def map_size(size: object, default: str = DEFAULT_SIZE) -> str:
    raw = str(size or "").strip()
    if not raw:
        return default
    low = raw.lower().replace("×", "x")
    if low == "auto":
        return "auto"
    if ":" in raw or "：" in raw:
        token = _normalize_ratio_token(raw)
        if _is_supported_ratio(token):
            return token
        parts = token.split(":")
        if len(parts) == 2:
            try:
                return _nearest_ratio(int(parts[0]), int(parts[1]), default)
            except ValueError:
                return default
        return default
    if low in _PIXEL_ALIASES:
        return _PIXEL_ALIASES[low]
    m = re.fullmatch(r"(\d+)\s*[xX]\s*(\d+)", low)
    if m:
        return _nearest_ratio(int(m.group(1)), int(m.group(2)), default)
    return default


def map_quality(quality: object, default: str = DEFAULT_QUALITY) -> str:
    q = str(quality or "").strip().lower()
    if not q:
        return default
    if q in {"standard", "medium", "med", "mid", "中"}:
        return "medium"
    if q in {"hd", "high", "hi", "高"}:
        return "high"
    if q in {"low", "draft", "低"}:
        return "low"
    if q == "auto":
        return default
    if q in {"low", "medium", "high"}:
        return q
    return default


def map_resolution(resolution: object, default: str = DEFAULT_RESOLUTION) -> str:
    r = str(resolution or "").strip().upper()
    if not r:
        return default
    if r in {"1K", "1", "1024"}:
        return "1K"
    if r in {"2K", "2", "2048"}:
        return "2K"
    if r in {"4K", "4", "4096"}:
        return "4K"
    return default


def resolve_gptimage2_image_model(
    model: object,
    *,
    size: object = None,
    quality: object = None,
    resolution: object = None,
) -> dict[str, Any] | None:
    """解析对外模型 id → 上游参数。未知族返回 None。"""
    raw = str(model or "").strip()
    if not raw:
        return None
    low = raw.lower()
    family_id = low if low in GPTIMAGE2_IMAGE_FAMILIES else None
    if family_id is None and low.startswith(CHANNEL_PREFIX):
        # 允许 gptimage2-gpt-image-2 及未知后缀回落默认族
        if low == DEFAULT_CHANNEL_MODEL or low.startswith("gptimage2-gpt-image"):
            family_id = DEFAULT_CHANNEL_MODEL
        else:
            # 其它 gptimage2-* 也按默认族处理（上游仅 gpt-image-2）
            family_id = DEFAULT_CHANNEL_MODEL
    if family_id is None:
        return None

    meta = GPTIMAGE2_IMAGE_FAMILIES[family_id]
    res = map_resolution(resolution if resolution is not None else meta.get("default_resolution"), DEFAULT_RESOLUTION)
    qual = map_quality(quality if quality is not None else meta.get("default_quality"), DEFAULT_QUALITY)
    aspect = map_size(size if size is not None else meta.get("default_size"), DEFAULT_SIZE)
    upstream = normalize_upstream_model(meta.get("upstream_model") or DEFAULT_UPSTREAM_MODEL)
    return {
        "family_id": family_id,
        "channel_model": family_id,
        "upstream_model": upstream,
        "size": aspect,
        "quality": qual,
        "resolution": res,
        "credits_base": int(meta.get("credits_base") or 5),
        "description": str(meta.get("description") or ""),
    }
