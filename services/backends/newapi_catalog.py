"""ELSS / ToksHub 共享 new-api 模型目录（骨架）。

new-api 站点（DevToks 血统）模型与价格是**渠道私有动态配置**：
- 平台侧按模型/渠道定价，可能随时调价、限时折扣、按 key 分组差异
- 配置价格权威：``channels.<id>.model_prices``（USD/张）+ ``channels.<id>.default_price_usd``
  （USD，未知模型的兜底单价）；本模块负责把 USD 换算成 **integer cents** 输出
- 内置默认价仅作接入兜底（gpt-image-2 为「用户一手证据」），运行时以 config 为准

统一契约：价格/余额均为 **integer cents**；``resolve_newapi_image_model`` 返回
``upstream_model / price_cents / cost_cents``；无法解析的模型返回 ``None``。
"""

from __future__ import annotations

from typing import Any

# 内置默认价（USD/张）。gpt-image-2 为「用户一手证据」（ELSS $0.02/张；ToksHub $0.19/张），
# 其余为常规 OpenAI 图片档默认值；运行时以 config 的 model_prices / default_price_usd 为准。
_DEFAULT_PRICE_USD: dict[str, float] = {
    "gpt-image-2": 0.02,
    "gpt-image-1": 0.04,
    "dall-e-3": 0.04,
    "dall-e-2": 0.02,
}

# ToksHub 渠道覆盖（gpt-image-2 标价较高）
_TOKSHUB_PRICE_OVERRIDES: dict[str, float] = {
    "gpt-image-2": 0.19,  # ToksHub gpt-image-2 $0.19/张（5% off）
}

# 各渠道内置默认兜底单价（USD/张）：价格表缺省时给最常用档
_DEFAULT_FALLBACK_PRICE_USD: dict[str, float] = {
    "elss": 0.02,
    "tokshub": 0.19,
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


def _config_value(channel_id: str, key: str, default: object = None) -> object:
    try:
        from services.config import config

        return config.channel_config_value(channel_id, key, default)
    except Exception:
        return default


def _builtin_price_usd(cid: str) -> dict[str, float]:
    merged = dict(_DEFAULT_PRICE_USD)
    if cid == "tokshub":
        merged.update(_TOKSHUB_PRICE_OVERRIDES)
    return merged


def model_price_usd(channel_id: object, model: object) -> float | None:
    """模型 → USD/张；无显式价时返回 None（由调用方回落 default_price_usd）。"""
    cid = _channel_key(channel_id)
    bare = strip_channel_prefix(cid, model).lower()
    raw = _config_value(cid, "model_prices", None)
    if isinstance(raw, dict):
        value = raw.get(bare)
        if value is None:
            value = raw.get(f"{cid}-{bare}")
        if value is not None:
            try:
                parsed = float(value)
                if parsed > 0:
                    return parsed
            except (TypeError, ValueError):
                pass
    return _builtin_price_usd(cid).get(bare)


def default_price_usd(channel_id: object) -> float:
    """渠道兜底单价（USD/张）：config ``channels.<id>.default_price_usd`` > 内置默认。"""
    cid = _channel_key(channel_id)
    raw = _config_value(cid, "default_price_usd", None)
    if raw is not None:
        try:
            parsed = float(raw)
            if parsed > 0:
                return parsed
        except (TypeError, ValueError):
            pass
    return _DEFAULT_FALLBACK_PRICE_USD.get(cid, 0.02)


def _usd_to_cents(usd: float) -> int:
    return max(0, round(float(usd) * 100))


def price_cents(channel_id: object, model: object) -> int:
    """模型 → integer cents（USD × 100 四舍五入）。

    显式价（config model_prices > 内置默认）优先；无显式价回落渠道 default_price_usd。
    """
    cid = _channel_key(channel_id)
    usd = model_price_usd(cid, model)
    if usd is None:
        usd = default_price_usd(cid)
    return _usd_to_cents(usd)


def min_price_cents(channel_id: object) -> int:
    """最便宜一档（integer cents）；价格表为空时给保守 1。"""
    cid = _channel_key(channel_id)
    prices = _builtin_price_usd(cid)
    raw = _config_value(cid, "model_prices", None)
    if isinstance(raw, dict):
        for key, value in raw.items():
            try:
                parsed = float(value)
                if parsed > 0:
                    prices[str(key).strip().lower()] = parsed
            except (TypeError, ValueError):
                continue
    if not prices:
        return _usd_to_cents(default_price_usd(cid)) or 1
    return max(1, min(_usd_to_cents(v) for v in prices.values()))


def list_newapi_image_models(channel_id: object) -> list[str]:
    """静态声明模型族（bare id）。"""
    return list(_DEFAULT_MODELS)


def list_elss_image_models() -> list[str]:
    return list_newapi_image_models("elss")


def list_tokshub_image_models() -> list[str]:
    return list_newapi_image_models("tokshub")


def resolve_newapi_image_model(
    channel_id: object,
    model: object,
    *,
    size: object = None,
    quality: object = None,
) -> dict[str, Any] | None:
    """解析对外模型 id → 上游参数；无法解析返回 None。

    返回字段（编排层依赖，勿改名）：
    - ``channel_id`` / ``model``（裸上游模型 id）/ ``channel_model``（带渠道前缀）
    - ``upstream_model``：真正发给 ``POST /v1/images/generations`` 的 model
    - ``price_cents``：该模型单价（integer cents）
    - ``cost_cents``：本次请求成本（单张口径；编排层按 n 乘算）
    - ``size`` / ``quality``：透传（骨架未做档位映射，保留供后续校准）
    """
    raw = str(model or "").strip()
    if not raw:
        return None
    cid = _channel_key(channel_id)
    bare = strip_channel_prefix(cid, raw)
    if not bare:
        return None
    cents = price_cents(cid, bare)
    return {
        "channel_id": cid,
        "model": bare,
        "upstream_model": bare,
        "channel_model": f"{cid}-{bare}",
        "price_cents": cents,
        "cost_cents": cents,
        "size": size,
        "quality": quality,
    }


def resolve_image_model(channel_id: object, model: object) -> dict[str, Any] | None:
    """兼容旧名：同 ``resolve_newapi_image_model``（无 size/quality 透传）。"""
    return resolve_newapi_image_model(channel_id, model)
