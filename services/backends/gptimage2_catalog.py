"""gptimage2.ai 模型目录。

三模型独立暴露，恒定 10 积分/张：
- gptimage2-gpt-image-2：标准文生图（默认）
- gptimage2-gpt-image-2-thinking：推理多 pass
- gptimage2-gpt-image-2-4k：放大版
"""

from __future__ import annotations

from typing import Any

from services.backends.gptimage2_constants import (
    CHANNEL_PREFIX,
    CREDIT_COST,
    DEFAULT_CHANNEL_MODEL,
    DEFAULT_MODEL,
    DEFAULT_RATIO,
    MODEL_GPT_IMAGE_2,
    MODEL_GPT_IMAGE_2_4K,
    MODEL_GPT_IMAGE_2_THINKING,
)

# 对外模型 id → 目录
GPTIMAGE2_MODELS: dict[str, dict[str, Any]] = {
    MODEL_GPT_IMAGE_2: {
        "upstream_model": DEFAULT_MODEL,
        "description": "GPT Image 2（gptimage2.ai 标准文生图）",
        "default_ratio": DEFAULT_RATIO,
        "mode": "text-to-image",
    },
    MODEL_GPT_IMAGE_2_THINKING: {
        "upstream_model": DEFAULT_MODEL,
        "description": "GPT Image 2 — Thinking（推理多 pass）",
        "default_ratio": DEFAULT_RATIO,
        "mode": "text-to-image",
        "thinking": True,
    },
    MODEL_GPT_IMAGE_2_4K: {
        "upstream_model": DEFAULT_MODEL,
        "description": "GPT Image 2 4K（放大版）",
        "default_ratio": DEFAULT_RATIO,
        "mode": "text-to-image",
        "upscale_4k": True,
    },
}

_MODEL_ORDER: tuple[str, ...] = (MODEL_GPT_IMAGE_2, MODEL_GPT_IMAGE_2_THINKING, MODEL_GPT_IMAGE_2_4K)

# 支持的比例
SUPPORTED_RATIOS: tuple[str, ...] = (
    "1:1",
    "16:9",
    "9:16",
    "4:3",
    "3:4",
    "3:2",
    "2:3",
)


def list_gptimage2_models() -> list[str]:
    return [mid for mid in _MODEL_ORDER if mid in GPTIMAGE2_MODELS]


def strip_channel_prefix(model: object) -> str:
    text = str(model or "").strip()
    low = text.lower()
    if low.startswith(CHANNEL_PREFIX):
        return text[len(CHANNEL_PREFIX):].strip() or DEFAULT_MODEL
    return text or DEFAULT_MODEL


def normalize_model(model: object) -> str | None:
    """规范化对外模型 id；未知返回 None。"""
    raw = str(model or "").strip()
    if not raw:
        return None
    low = raw.lower()
    if low in GPTIMAGE2_MODELS:
        return low
    # 兼容裸名：gpt-image-2 / gptimage2 / gptimage2-gpt-image-2 等
    stripped = strip_channel_prefix(raw).lower()
    for mid in GPTIMAGE2_MODELS:
        if stripped == mid.lower() or stripped == GPTIMAGE2_MODELS[mid]["upstream_model"]:
            return mid
    # 默认模型别名
    if stripped in {"gpt-image-2", "gptimage2", "gptimage2-gpt-image-2"}:
        return MODEL_GPT_IMAGE_2
    return None


def resolve_gptimage2_image_model(
    model: object,
    *,
    size: object = None,
    quality: object = None,
) -> dict[str, Any] | None:
    """解析对外模型 id → 上游参数。未知返回 None。"""
    family_id = normalize_model(model)
    if family_id is None:
        return None
    meta = GPTIMAGE2_MODELS[family_id]
    return {
        "family_id": family_id,
        "channel_model": family_id,
        "upstream_model": meta["upstream_model"],
        "mode": meta.get("mode", "text-to-image"),
        "ratio": DEFAULT_RATIO,
        "credits": CREDIT_COST,
        "description": str(meta.get("description") or ""),
        "thinking": bool(meta.get("thinking")),
        "upscale_4k": bool(meta.get("upscale_4k")),
    }


def credits_for_model(model: object) -> int:
    """恒定 10/张。"""
    return CREDIT_COST
