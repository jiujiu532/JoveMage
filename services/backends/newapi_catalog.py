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


def _channel_default_model(cid: str) -> str:
    """渠道默认模型（bare id）：config ``channels.<id>.default_model`` > 内置 gpt-image-2。

    默认模型必须出现在模型目录，并作为「空/等价模型请求」的解析目标。
    """
    raw = _config_value(cid, "default_model", None)
    text = str(raw or "").strip()
    if text:
        return strip_channel_prefix(cid, text) or "gpt-image-2"
    return "gpt-image-2"


def _channel_upstream_model(cid: str) -> str:
    """渠道上游覆盖模型（bare id）：config ``channels.<id>.upstream_model``。

    仅对「默认/等价请求」生效（见 resolve_newapi_image_model）；
    未配置返回空串（不覆盖）。
    """
    raw = _config_value(cid, "upstream_model", None)
    text = str(raw or "").strip()
    if not text:
        return ""
    return strip_channel_prefix(cid, text) or ""


# 明显文本模型前缀：这类模型误投到 /v1/images/generations 必失败，直接 400 提示。
# 不追求穷举——漏网的未知模型仍放行（可能是平台私有图片模型），打上游失败代价可控。
_TEXT_MODEL_PREFIXES: tuple[str, ...] = (
    "gpt-4",
    "gpt-5",
    "gpt-3",
    "gpt-oss",
    "o1",
    "o3",
    "o4",
    "o5",
    "claude-",
    "claude3",
    "claude4",
    "claude5",
    "gemini",
    "deepseek",
    "llama",
    "qwen",
    "glm",
    "mistral",
    "phi-",
    "command-",
    "grok",
)


def _looks_like_text_model(low: str) -> bool:
    return any(low.startswith(prefix) for prefix in _TEXT_MODEL_PREFIXES)


def _is_acceptable_image_model(cid: str, bare: str) -> bool:
    """显式请求的裸模型是否允许送 Images API。

    放行：图片模型族（``gpt-image-*`` / ``dall-e-*``）、用户显式定价/配置的模型
    （``model_prices`` 键、``default_model`` / ``upstream_model``），以及未知模型
    （可能是平台私有图片模型，价格回落 default_price_usd）。
    仅拒绝明显文本模型前缀（如 ``gpt-4o`` / ``gpt-5``），避免误投到
    ``POST /v1/images/generations``。
    """
    low = str(bare or "").strip().lower()
    if not low:
        return False
    if low.startswith("gpt-image") or low.startswith("dall-e"):
        return True
    raw = _config_value(cid, "model_prices", None)
    if isinstance(raw, dict):
        for key in raw:
            k = str(key or "").strip().lower()
            if k == low or k == f"{cid}-{low}":
                return True
    if low == str(_channel_default_model(cid) or "").lower():
        return True
    if low == str(_channel_upstream_model(cid) or "").lower():
        return True
    return not _looks_like_text_model(low)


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
    """静态声明模型族（bare id）+ 渠道默认模型（bare id，去重）。"""
    cid = _channel_key(channel_id)
    models = list(_DEFAULT_MODELS)
    default = _channel_default_model(cid)
    if default and default not in models:
        models.append(default)
    return models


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

    - 空/未指定模型回落渠道默认模型（``channels.<id>.default_model``，缺省 gpt-image-2）
    - 显式模型请求优先：``upstream_model`` 仅对「默认/等价请求」生效
      （空模型，或请求模型 == 渠道默认模型），其余显式模型按裸 id 原样上游
    - 价格/前缀按**公开模型**（bare）计算，不受上游覆盖影响

    返回字段（编排层依赖，勿改名）：
    - ``channel_id`` / ``model``（裸上游模型 id）/ ``channel_model``（带渠道前缀）
    - ``upstream_model``：真正发给 ``POST /v1/images/generations`` 的 model
    - ``price_cents``：该模型单价（integer cents）
    - ``cost_cents``：本次请求成本（单张口径；编排层按 n 乘算）
    - ``size`` / ``quality``：透传（骨架未做档位映射，保留供后续校准）
    """
    cid = _channel_key(channel_id)
    raw = str(model or "").strip()
    default_bare = _channel_default_model(cid)
    if not raw:
        # 空模型 → 渠道默认模型（等价于默认请求，允许上游覆盖）
        bare = default_bare
        if not bare:
            return None
        is_default_request = True
    else:
        bare = strip_channel_prefix(cid, raw)
        if not bare:
            return None
        if not _is_acceptable_image_model(cid, bare):
            # 显式请求的文本/未知模型 → 不送 Images API（防 gpt-4o 误投）
            return None
        is_default_request = str(bare).lower() == str(default_bare or "").lower()

    upstream = bare
    if is_default_request:
        override = _channel_upstream_model(cid)
        if override:
            upstream = override
    cents = price_cents(cid, bare)
    return {
        "channel_id": cid,
        "model": bare,
        "upstream_model": upstream,
        "channel_model": f"{cid}-{bare}",
        "price_cents": cents,
        "cost_cents": cents,
        "size": size,
        "quality": quality,
    }


def resolve_image_model(channel_id: object, model: object) -> dict[str, Any] | None:
    """兼容旧名：同 ``resolve_newapi_image_model``（无 size/quality 透传）。"""
    return resolve_newapi_image_model(channel_id, model)
