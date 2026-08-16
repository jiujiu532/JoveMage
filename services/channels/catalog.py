"""渠道运行时模型目录的公共汇总。"""

from __future__ import annotations

from collections.abc import Callable
from importlib import import_module

from services.account_service import account_service
from services.channels.registry import list_channel_entries


def _provider_callable(entry, kind: str) -> Callable[[], list[str]] | None:
    target = str(getattr(entry, f"{kind}_model_provider", "") or "").strip()
    if not target or ":" not in target:
        return None
    module_name, callable_name = target.rsplit(":", 1)
    try:
        candidate = getattr(import_module(module_name), callable_name)
    except Exception:
        # 单渠道 provider 引导失败不应拖垮整链模型枚举
        return None
    return candidate if callable(candidate) else None


def runtime_models(kind: str) -> list[tuple[str, str]]:
    """返回已启用且有可用账号的渠道模型及其 owned_by。"""
    models: list[tuple[str, str]] = []
    accounts = account_service.list_accounts()
    for entry in list_channel_entries():
        if entry.is_default or kind not in entry.capabilities:
            continue
        # 视频是独立能力：允许只开视频而不开 Firefly 图片总开关。
        if kind != "video" and not entry.enabled:
            continue
        has_account = any(
            isinstance(account, dict)
            and account_service._normalize_source_type(account.get("source_type")) == entry.id
            and account_service._is_image_account_available(account)
            for account in accounts
        )
        if not has_account:
            continue
        provider = _provider_callable(entry, kind)
        if provider is None:
            continue
        try:
            values = provider()
        except Exception:
            continue
        for value in values if isinstance(values, list) else ():
            model = str(value or "").strip()
            if model:
                normalized = model if model.lower().startswith(f"{entry.id}-") else f"{entry.id}-{model}"
                models.append((normalized, entry.owner or entry.id))
    return models
