"""注册机渠道注册表：worker / family / pool_metric 分发。

对齐 services/channels/registry.py 的 register_meter / register_probe 模式：
- 渠道模块 import 时 register_register_channel 自我登记
- 首次 get 时按 _BOOTSTRAP 惰性 import，避免循环依赖

与 channels/registry 的 ChannelEntry 职责不同：
- ChannelEntry：对外能力（meter/probe/选号/巡检）
- RegisterChannelEntry：注册机分发（worker/family）
两者通过 id 对齐；ChannelEntry.registerable=True 的渠道才应出现在此表。
"""

from __future__ import annotations

import importlib
import logging
from collections.abc import Callable
from dataclasses import dataclass
from typing import Any

from services.register.runtime import SharedRegisterRuntime

logger = logging.getLogger(__name__)

# worker(index, runtime) → {"ok": bool, "index": int, "result"?: dict, "error"?: str}
WorkerFn = Callable[[int, SharedRegisterRuntime], dict[str, Any]]


@dataclass(frozen=True, slots=True)
class RegisterChannelEntry:
    """注册机渠道描述符。"""

    id: str  # "chatgpt" | "vivify" | ...
    name: str
    family: str  # "oauth_passwordless" | "otp_credits"
    worker: WorkerFn
    source_types: tuple[str, ...]  # 落库 source_type，用于号池按渠道过滤
    pool_metric: str = "count"  # "quota" | "available" | "credits" | "count"
    domain_ban_on_error: bool = False  # 注册失败是否自动拉黑域名


_REGISTRY: dict[str, RegisterChannelEntry] = {}

# 惰性 import，避免 register_service ↔ openai_register ↔ registry 循环
_BOOTSTRAP: dict[str, str] = {
    "chatgpt": "services.register.openai_register",
    "vivify": "services.register.vivify_register",
    "gptimage2": "services.register.gptimage2_register",
    "elss": "services.register.newapi_register",
    "tokshub": "services.register.newapi_register",
}


def register_register_channel(entry: RegisterChannelEntry) -> None:
    """渠道模块在 import 时登记自己的注册机入口。"""
    key = str(entry.id or "").strip().lower()
    if not key:
        return
    _REGISTRY[key] = entry


def _bootstrap(channel_id: str) -> None:
    """按渠道声明惰性导入注册机模块。

    优先读 ChannelEntry.register_module（注册表声明），_BOOTSTRAP 仅作历史兜底。
    新渠道在注册表写 register_module 即自动接入，无需改此表。
    """
    path = _BOOTSTRAP.get(channel_id, "")
    try:
        from services.channels.registry import get_channel

        entry = get_channel(channel_id)
        declared = str(getattr(entry, "register_module", "") or "").strip() if entry else ""
        path = declared or path
    except Exception:
        pass
    if not path:
        return
    try:
        importlib.import_module(path)
    except Exception:
        # 引导失败必须显式报错，禁止静默回落导致跨渠道误注册
        logger.error("register channel bootstrap failed: %s", channel_id, exc_info=True)


def get_register_channel(channel_id: str) -> RegisterChannelEntry | None:
    """按 id 取注册机渠道；未知 id 返回 None。首次访问时惰性 bootstrap。"""
    key = str(channel_id or "").strip().lower()
    if not key:
        return None
    if key not in _REGISTRY:
        _bootstrap(key)
    return _REGISTRY.get(key)


def list_registerable_channels() -> list[RegisterChannelEntry]:
    """返回全部已登记的注册机渠道（先按注册表声明引导）。

    优先遍历 channels/registry 中 registerable 渠道，凡声明了 register_module
    的惰性引导其注册机模块自我登记；_BOOTSTRAP 仅作历史兜底。
    """
    try:
        from services.channels.registry import list_channel_entries

        for entry in list_channel_entries():
            if not getattr(entry, "registerable", False):
                continue
            if entry.id not in _REGISTRY:
                _bootstrap(entry.id)
    except Exception:
        pass
    for channel_id in list(_BOOTSTRAP):
        if channel_id not in _REGISTRY:
            _bootstrap(channel_id)
    return list(_REGISTRY.values())
