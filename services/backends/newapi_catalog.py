"""ELSS / ToksHub 共享 new-api 模型目录（骨架）。

new-api 站点（DevToks 血统）模型与价格是**渠道私有动态配置**：
- 平台侧按模型/渠道定价，可能随时调价、限时折扣、按 key 分组差异
- 本骨架只提供静态声明族（供 Studio /v1/models 展示）与价格解析
- 价格读取顺序：config ``channels.<id>.image_model_prices``（integer cents）
  > 内置默认价 > ``None``（未知模型，退回不预筛）

统一契约：价格与余额均为 **integer cents**；未知模型价格返回 ``None``。
"""

from __future__ import annotations

from typing import Any

# 内置默认价（integer cents/张）。
# gpt-image-2 为「用户一手证据」（ELSS $0.02/张；ToksHub $0.19/张），
# 其余为常规 OpenAI 图片档默认值；运行时以 config 的 image_model_prices 为准。
_DEFAULT_IMAGE_PRICES: dict[str, int] = {
    "gpt-image-2": 2,
    "gpt-image-1": 4,
    "dall-e-3": 4,
    "dall-e-2": 2,
}

# ToksHub 渠道覆盖（gpt-image-2 标价较高）
_TOKSHUB_PRICE_OVERRIDES: dict[str, int] = {
    "gpt-image-2": 19,  # ToksHub gpt-image-2 $0.19/张（5% off）
}

# 静态声明模型族（bare 模型 id；注册号后可经 GET /v1/models 校准扩展）
_DEFAULT_MODELS: tuple[str, ...] = (
    "gpt-image-2",
    "gpt-image-1",
    "dall-e-3",
    "dall-e-2",
)


def _channel_key(channel_id: object) -> str:
    return str(channel_id or "").strip().lower() or "elss"


def strip_channel_prefix(channel_id: object, model: object) -> str:
    """剥掉 ``elss-`` / ``tokshub-`` 渠道前缀，返回裸上游模型 id。"""
    text = str(model or "").strip()
    prefix = f"{_channel_key(channel_id)}-"
    low = text.lower()
    if low.startswith(prefix):
        return text[len(prefix):].strip() or "gpt-image-2"
    return text


def image_model_prices(channel_id: object) -> dict[str, int]:
    """合并价格表（integer cents）：config 覆盖 > 内置默认。"""
    cid = _channel_key(channel_id)
    merged = dict(_DEFAULT_IMAGE_PRICES)
    if cid == "tokshub":
        merged.update(_TOKSHUB_PRICE_OVERRIDES)
    try:
        from services.config import config

        raw = config.channel_config_value(cid, "image_model_prices", None)
    except Exception:
        raw = None
    if isinstance(raw, dict):
        for key, value in raw.items():
            try:
                cents = int(float(value))
            except (TypeError, ValueError, OverflowError):
                continue
            merged[str(key).strip().lower()] = max(0, cents)
    return merged


def price_cents(channel_id: object, model: object) -> int | None:
    """模型 → integer cents；未知返回 None。"""
    cid = _channel_key(channel_id)
    bare = strip_channel_prefix(cid, model).lower()
    return image_model_prices(cid).get(bare)


def min_price_cents(channel_id: object) -> int:
    """最便宜一档（integer cents）；价格表为空时给保守 1。"""
    prices = image_model_prices(_channel_key(channel_id))
    if not prices:
        return 1
    return max(1, min(prices.values()))


def list_newapi_image_models(channel_id: object) -> list[str]:
    """静态声明模型族（bare id）。"""
    return list(_DEFAULT_MODELS)


def list_elss_image_models() -> list[str]:
    return list_newapi_image_models("elss")


def list_tokshub_image_models() -> list[str]:
    return list_newapi_image_models("tokshub")


def resolve_image_model(channel_id: object, model: object) -> dict[str, Any] | None:
    """解析对外模型 id → 上游参数；未知模型返回 None。

    返回 ``{"channel_id", "model", "channel_model", "price_cents"}``，
    ``price_cents`` 未知模型时为 None。
    """
    raw = str(model or "").strip()
    if not raw:
        return None
    cid = _channel_key(channel_id)
    bare = strip_channel_prefix(cid, raw)
    if not bare:
        return None
    return {
        "channel_id": cid,
        "model": bare,
        "channel_model": f"{cid}-{bare}",
        "price_cents": price_cents(cid, bare),
    }
