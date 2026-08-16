"""渠道私有编排能力的惰性分发。"""

from __future__ import annotations

from collections.abc import Callable
from importlib import import_module
from typing import Any

from services.channels.registry import get_channel


def _load_callable(channel_id: str, field: str) -> Callable[..., Any] | None:
    entry = get_channel(channel_id)
    target = str(getattr(entry, field, "") or "").strip() if entry else ""
    if not target or ":" not in target:
        return None
    module_name, callable_name = target.rsplit(":", 1)
    try:
        candidate = getattr(import_module(module_name), callable_name)
    except (AttributeError, ImportError):
        return None
    return candidate if callable(candidate) else None


def get_image_orchestrator(channel_id: str) -> Callable[..., Any] | None:
    """返回渠道登记的图片编排入口；主体渠道未登记时由调用方走原链路。"""
    return _load_callable(channel_id, "image_orchestrator")


def get_video_orchestrator(channel_id: str) -> Callable[..., Any] | None:
    """返回渠道登记的视频编排入口。"""
    return _load_callable(channel_id, "video_orchestrator")
