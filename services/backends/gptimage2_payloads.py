"""gptimage2 文生图请求体构造。

上游 /api/generate 请求体（文档+JS 实测）：
{ "prompt": "...", "mode": "text-to-image", "ratio": "1:1", "count": 1 }
三模型的区分参数（thinking / 4k）待 e2e 确认，先保守透传 mode。
"""

from __future__ import annotations

from typing import Any

from services.backends.gptimage2_constants import DEFAULT_MODEL, DEFAULT_RATIO


def build_text2image_payload(
    *,
    prompt: str,
    model: str = DEFAULT_MODEL,
    ratio: str = DEFAULT_RATIO,
    count: int = 1,
    thinking: bool = False,
    upscale_4k: bool = False,
) -> dict[str, Any]:
    prompt_text = str(prompt or "").strip()
    if not prompt_text:
        raise ValueError("prompt is required")
    n = max(1, min(10, int(count or 1)))
    payload: dict[str, Any] = {
        "prompt": prompt_text,
        "mode": "text-to-image",
        "ratio": str(ratio or DEFAULT_RATIO),
        "count": n,
    }
    # 三模型区分（待 e2e 确认字段名；先附加上游可能识别的键）
    if thinking:
        payload["thinking"] = True
    if upscale_4k:
        payload["upscale"] = "4k"
    return payload


def payload_from_resolved(
    resolved: dict[str, Any],
    *,
    prompt: str,
    n: int = 1,
) -> dict[str, Any]:
    return build_text2image_payload(
        prompt=prompt,
        model=str(resolved.get("upstream_model") or DEFAULT_MODEL),
        ratio=str(resolved.get("ratio") or DEFAULT_RATIO),
        count=n,
        thinking=bool(resolved.get("thinking")),
        upscale_4k=bool(resolved.get("upscale_4k")),
    )
