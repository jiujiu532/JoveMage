from __future__ import annotations

from typing import Any

from services.account_service import account_service
from services.channels.catalog import runtime_models
from services.model_catalog_service import get_model_catalog
from services.openai_backend_api import OpenAIBackendAPI
from utils.helper import CODEX_IMAGE_MODEL


def _model_item(model: str, *, owned_by: str = "chatgpt2api") -> dict[str, Any]:
    return {
        "id": model,
        "object": "model",
        "created": 0,
        "owned_by": owned_by,
        "permission": [],
        "root": model,
        "parent": None,
    }


def _append_model(data: list[Any], seen: set[str], model: object, *, owned_by: str = "chatgpt2api") -> None:
    model_id = str(model or "").strip()
    if not model_id or model_id in seen:
        return
    seen.add(model_id)
    data.append(_model_item(model_id, owned_by=owned_by))


def _append_models(data: list[Any], seen: set[str], models: object, *, owned_by: str = "chatgpt2api") -> None:
    if not isinstance(models, list):
        return
    for model in models:
        _append_model(data, seen, model, owned_by=owned_by)


def _append_upstream_models(data: list[Any], seen: set[str]) -> None:
    try:
        with OpenAIBackendAPI() as backend:
            result = backend.list_models()
    except Exception:
        return
    upstream_data = result.get("data")
    if not isinstance(upstream_data, list):
        return
    for item in upstream_data:
        if not isinstance(item, dict):
            continue
        _append_model(data, seen, item.get("id"))


def _dynamic_image_models() -> list[str]:
    models: list[str] = []
    accounts = account_service.list_accounts()
    try:
        from services.channels.registry import list_channel_entries

        bypass = {
            str(entry.id).strip().lower()
            for entry in list_channel_entries()
            if not entry.is_default and str(entry.id or "").strip()
        }
    except Exception:
        bypass = {"firefly", "vivify"}
    web_image_accounts = [
        account
        for account in accounts
        if isinstance(account, dict)
           and account_service._is_image_account_available(account)
           and account_service._normalize_source_type(account.get("source_type")) not in bypass
    ]
    codex_types = {
        normalized
        for account in accounts
        if isinstance(account, dict)
           and account_service._normalize_source_type(account.get("source_type")) == "codex"
           and account_service._is_image_account_available(account)
           and (normalized := account_service._normalize_account_type(account.get("type")))
    }

    if web_image_accounts:
        models.append("gpt-image-2")
    if codex_types & {"Plus", "Team", "Pro"}:
        models.append(CODEX_IMAGE_MODEL)
    for plan_type in ("Plus", "Team", "Pro"):
        if plan_type in codex_types:
            models.append(f"{plan_type.lower()}-{CODEX_IMAGE_MODEL}")

    return models


# newapi 共享渠道（elss/tokshub）：依赖旁路 catalog，缺模块静默跳过
_NEWAPI_IMAGE_CHANNELS: tuple[str, ...] = ("elss", "tokshub")


def _channel_enabled(channel_id: str) -> bool:
    value = None
    try:
        from services.config import config

        value = config.channel_config_value(channel_id, "enabled", None)
    except Exception:
        return False
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return bool(value)
    if isinstance(value, str):
        return value.strip().lower() in {"1", "true", "yes", "on"}
    return False


def _dynamic_newapi_image_models() -> list[str]:
    """newapi 共享渠道（elss/tokshub）图片模型 id；渠道开 + 有可用账号时经 catalog 注入。"""
    models: list[str] = []
    accounts = account_service.list_accounts()
    for channel_id in _NEWAPI_IMAGE_CHANNELS:
        if not _channel_enabled(channel_id):
            continue
        has_account = any(
            isinstance(account, dict)
            and account_service._normalize_source_type(account.get("source_type")) == channel_id
            and account_service._is_image_account_available(account)
            for account in accounts
        )
        if not has_account:
            continue
        try:
            from services.backends.newapi_catalog import list_newapi_image_models
        except ImportError:
            continue
        try:
            listed = list_newapi_image_models(channel_id)
        except Exception:
            continue
        if not isinstance(listed, list):
            continue
        for item in listed:
            model = str(item or "").strip()
            if not model:
                continue
            models.append(model if model.lower().startswith(f"{channel_id}-") else f"{channel_id}-{model}")
    return models


def list_models() -> dict[str, Any]:
    catalog = get_model_catalog()
    data: list[Any] = []
    seen: set[str] = set()

    runtime = [*runtime_models("image"), *runtime_models("video")]
    _append_models(data, seen, catalog.get("chat_models"))
    _append_upstream_models(data, seen)
    for model, owner in runtime:
        _append_model(data, seen, model, owned_by=owner)
    _append_models(data, seen, catalog.get("image_models"))
    _append_models(data, seen, _dynamic_image_models())
    _append_models(data, seen, _dynamic_newapi_image_models(), owned_by="newapi")

    return {"object": "list", "data": data}
