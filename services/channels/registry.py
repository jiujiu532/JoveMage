"""渠道注册表：把「渠道」从隐式特判变成显式、可查询的一等概念。

埋缝期只做静态注册（ChatGPT + Firefly）与模型→渠道前缀路由。
rate_budget / model_resolver / router_hook 仅占位，本期不实现。
"""

from __future__ import annotations

from collections.abc import Callable
from copy import deepcopy
from dataclasses import dataclass, field, replace
from typing import Any

# 默认主体航道 id；无前缀模型一律归它
DEFAULT_CHANNEL_ID = "chatgpt"
# 图库公共身份：缺 channel 且缺 model（或投影不在注册表）时的可见哨兵，不是注册表 id
UNKNOWN_CHANNEL_ID = "unknown"


@dataclass(frozen=True, slots=True)
class ChannelEntry:
    """渠道描述符。id 同时等于账号 source_type 与旁路模型前缀。"""

    id: str
    name: str
    icon: str
    color: str | None
    is_default: bool
    credential_type: str  # "token" | "cookie"
    registerable: bool
    capabilities: list[str]
    enabled: bool
    config_ns: str
    meter_kind: str  # "quota" | "credits"
    # 模型族标记（不含 "{id}-" 前缀）：声明本渠道哪些 rest 算图像/视频，供 image/video 互斥分类。
    # 主体渠道（chatgpt）留空——其模型无前缀、靠 is_default 兜底；旁路渠道按实际声明。
    image_families: tuple[str, ...] = ()
    video_families: tuple[str, ...] = ()
    # 渠道私有能力的惰性导入路径；格式为 ``module`` 或 ``module:callable``。
    # 这些路径只是接线信息，凭证、请求体和上游规则仍留在渠道实现内。
    short_name: str = ""
    owner: str = ""
    import_mode: str = ""
    settings_panel: str = ""
    credential_field: str = ""
    meter_module: str = ""
    probe_module: str = ""
    register_module: str = ""
    image_orchestrator: str = ""
    video_orchestrator: str = ""
    image_model_provider: str = ""
    video_model_provider: str = ""
    # —— Cloudflare Turnstile 人机验证声明：本渠道注册/登录是否强过 CF 质询 ——
    # needs_turnstile=True 且 turnstile_sitekey 非空时，注册机/客户端经
    # get_turnstile_requirement() 统一查询求解参数。
    needs_turnstile: bool = False
    turnstile_sitekey: str = ""
    turnstile_action: str = ""
    # —— 埋缝期占位，本期不实现 ——
    rate_budget: dict[str, Any] | None = None
    model_resolver: Callable[..., Any] | None = field(default=None, repr=False, compare=False)
    router_hook: Callable[..., Any] | None = field(default=None, repr=False, compare=False)

    def to_public_dict(self) -> dict[str, Any]:
        """描述符对外字段（不含 callable 占位）。"""
        min_cost = None
        meter = get_meter(self.id)
        if meter is not None:
            try:
                min_cost = int(meter.min_cost())
            except Exception:
                min_cost = None
        return {
            "id": self.id,
            "name": self.name,
            "icon": self.icon,
            "color": self.color,
            "is_default": self.is_default,
            "credential_type": self.credential_type,
            "registerable": self.registerable,
            "capabilities": list(self.capabilities),
            "enabled": self.enabled,
            "config_ns": self.config_ns,
            "meter_kind": self.meter_kind,
            "min_cost": min_cost,
            "image_families": list(self.image_families),
            "video_families": list(self.video_families),
            "short_name": self.short_name or self.name,
            "owner": self.owner or self.id,
            "import_mode": self.import_mode or None,
            "settings_panel": self.settings_panel or self.id,
            "credential_field": self.credential_field or None,
            "needs_turnstile": self.needs_turnstile,
            "turnstile_sitekey": self.turnstile_sitekey or None,
            "turnstile_action": self.turnstile_action or None,
        }


def _build_static_registry() -> dict[str, ChannelEntry]:
    """代码内静态注册表；每个渠道在此声明展示信息及其私有能力入口。"""
    chatgpt = ChannelEntry(
        id="chatgpt",
        name="ChatGPT",
        icon="mdi:chat-outline",
        color=None,
        is_default=True,
        credential_type="token",
        registerable=True,
        capabilities=["chat", "image", "edit"],
        enabled=True,
        config_ns="",
        meter_kind="quota",
        short_name="ChatGPT",
        owner="chatgpt2api",
        settings_panel="chatgpt",
        credential_field="access_token",
        probe_module="services.backends.chatgpt_probe",
    )
    firefly = ChannelEntry(
        id="firefly",
        name="Adobe Firefly",
        icon="mdi:fire",
        color="ember",
        is_default=False,
        credential_type="cookie",
        registerable=False,
        capabilities=["image", "edit", "video"],
        enabled=False,
        config_ns="channels.firefly",
        meter_kind="credits",
        image_families=("nano-banana", "gpt-image"),
        video_families=("sora2", "veo31", "kling"),
        short_name="Firefly",
        owner="adobe-firefly",
        import_mode="firefly_cookie",
        settings_panel="firefly",
        credential_field="cookie",
        meter_module="services.backends.firefly_meter",
        probe_module="services.backends.firefly_probe",
        image_orchestrator="services.protocol.firefly_orchestration:_stream_firefly_image_outputs",
        video_orchestrator="services.protocol.firefly_orchestration:stream_video_outputs_with_pool",
        image_model_provider="services.backends.firefly_catalog:list_firefly_image_families",
        video_model_provider="services.backends.firefly_video_catalog:list_firefly_video_families",
    )
    vivify = ChannelEntry(
        id="vivify",
        name="Vivify",
        icon="mdi:image-filter-center-focus",
        color="violet",
        is_default=False,
        credential_type="cookie",
        registerable=True,
        capabilities=["image", "edit"],
        enabled=False,
        config_ns="channels.vivify",
        meter_kind="credits",
        image_families=("gpt-image",),
        video_families=(),
        short_name="Vivify",
        settings_panel="vivify",
        credential_field="session_token",
        meter_module="services.backends.vivify_meter",
        probe_module="services.backends.vivify_probe",
        register_module="services.register.vivify_register",
        image_orchestrator="services.protocol.vivify_orchestration:stream_vivify_image_outputs",
        image_model_provider="services.backends.vivify_catalog:list_vivify_image_families",
        # 注册被 Cloudflare Turnstile 挡；sitekey 见 vivify 研究报告，action 待实证留空
        needs_turnstile=True,
        turnstile_sitekey="0x4AAAAAAEOphfuI-BwV_UfQ",
    )
    gptimage2 = ChannelEntry(
        id="gptimage2",
        name="GPT Image 2",
        icon="mdi:image-multiple-outline",
        color="rose",
        is_default=False,
        credential_type="cookie",  # 显示列展示 cookie；生图主凭证仍是 api_key（credential_field）
        registerable=True,
        capabilities=["image"],
        enabled=False,
        config_ns="channels.gptimage2",
        meter_kind="credits",
        image_families=("gpt-image",),
        video_families=(),
        short_name="GPT Image 2",
        settings_panel="gptimage2",
        credential_field="api_key",
        meter_module="services.backends.gptimage2_meter",
        probe_module="services.backends.gptimage2_probe",
        register_module="services.register.gptimage2_register",
        image_orchestrator="services.protocol.gptimage2_orchestration:stream_gptimage2_image_outputs",
        image_model_provider="services.backends.gptimage2_catalog:list_gptimage2_models",
    )
    # igly：注册机已落地（register_module），其余 orchestrator/meter/probe/model_provider
    # 本期未实现，先留空，勿声明不存在的模块路径。
    # 模型族按研究报告（.trellis/tasks/08-16-igly-channel/research/gen.md）的模型前缀族声明，待接入核实。
    igly = ChannelEntry(
        id="igly",
        name="igly",
        icon="mdi:image-sync-outline",
        color="cyan",
        is_default=False,
        credential_type="cookie",  # 显示列展示 cookie；生图主凭证仍是 session_token（credential_field）
        registerable=True,
        capabilities=["image", "video"],
        enabled=False,
        config_ns="channels.igly",
        meter_kind="credits",
        image_families=("nano-banana", "seedream", "gpt-image"),  # 待接入核实
        video_families=("seedance", "kling"),  # 待接入核实
        short_name="igly",
        settings_panel="igly",
        credential_field="session_token",
        register_module="services.register.igly_register",
        # 注册/登录强过 Cloudflare Turnstile：sitekey/action 见 research/auth.md（已实测）
        needs_turnstile=True,
        turnstile_sitekey="0x4AAAAAAD9joh5IYgpZtFVH",
        turnstile_action="auth-signup",
    )
    # ELSS / ToksHub：共享 new-api 底座（auth/client/register 已落地），本骨架接入
    # meter/probe/目录。图片编排（image_orchestrator）由 newapi-orchestration 另立，
    # 本期不声明，避免指向不存在模块。
    elss = ChannelEntry(
        id="elss",
        name="ELSS",
        icon="mdi:lightning-bolt-circle",
        color="teal",
        is_default=False,
        credential_type="token",
        registerable=True,
        capabilities=["image", "edit"],
        enabled=False,
        config_ns="channels.elss",
        meter_kind="credits",
        image_families=("gpt-image",),
        video_families=(),
        short_name="ELSS",
        owner="new-api",
        settings_panel="elss",
        credential_field="access_token",
        meter_module="services.backends.newapi_meter",
        probe_module="services.backends.newapi_probe",
        register_module="services.register.newapi_register",
        image_model_provider="services.backends.newapi_catalog:list_elss_image_models",
    )
    tokshub = ChannelEntry(
        id="tokshub",
        name="ToksHub",
        icon="mdi:lightning-bolt-circle",
        color="orange",
        is_default=False,
        credential_type="token",
        registerable=True,
        capabilities=["image", "edit"],
        enabled=False,
        config_ns="channels.tokshub",
        meter_kind="credits",
        image_families=("gpt-image",),
        video_families=(),
        short_name="ToksHub",
        owner="new-api",
        settings_panel="tokshub",
        credential_field="access_token",
        meter_module="services.backends.newapi_meter",
        probe_module="services.backends.newapi_probe",
        register_module="services.register.newapi_register",
        image_model_provider="services.backends.newapi_catalog:list_tokshub_image_models",
    )
    return {
        channel.id: channel
        for channel in (chatgpt, firefly, vivify, gptimage2, igly, elss, tokshub)
    }


_REGISTRY: dict[str, ChannelEntry] = _build_static_registry()


def _read_enabled(channel_id: str, fallback: bool) -> bool:
    """读渠道开关：优先 channels.<id>.enabled，再回落历史 {id}_enabled property。

    新渠道只需在 config.json 写 channels.<id>.enabled，无需在 config.py 加 property。
    """
    entry = _REGISTRY.get(str(channel_id or "").strip().lower())
    if entry is None:
        return fallback
    if entry.is_default:
        return True
    try:
        from services.config import config

        namespaced = config.channel_config_value(entry.id, "enabled", None)
        # 仅当命名空间明确给出布尔/0/1 时采用；否则回落历史 property（也兼容测试 mock）
        if isinstance(namespaced, bool):
            return namespaced
        if isinstance(namespaced, (int, float)) and namespaced in (0, 1):
            return bool(namespaced)
        if isinstance(namespaced, str) and namespaced.strip().lower() in {"0", "1", "true", "false", "yes", "no", "on", "off"}:
            return namespaced.strip().lower() in {"1", "true", "yes", "on"}
        legacy = getattr(config, f"{entry.id}_enabled", None)
        return fallback if legacy is None else bool(legacy)
    except Exception:
        return fallback


def _with_live_enabled(entry: ChannelEntry) -> ChannelEntry:
    """返回带最新 enabled 的 entry 副本（capabilities 浅拷贝防外泄修改）。"""
    enabled = _read_enabled(entry.id, entry.enabled)
    caps = list(entry.capabilities)
    # Firefly 视频能力跟随独立开关：firefly_video_enabled 关闭时不对外暴露 video，
    # 避免 Studio 仍出现视频模式并在提交时被后端 503。
    if entry.id == "firefly" and "video" in caps:
        try:
            from services.config import config

            if not bool(config.firefly_video_enabled):
                caps.remove("video")
        except Exception:
            caps.remove("video")
    rate = deepcopy(entry.rate_budget) if entry.rate_budget is not None else None
    return replace(entry, enabled=enabled, capabilities=caps, rate_budget=rate)


def get_channel(channel_id: str) -> ChannelEntry | None:
    """按 id 取渠道；未知 id 返回 None。enabled 每次现读 config。"""
    key = str(channel_id or "").strip().lower()
    entry = _REGISTRY.get(key)
    if entry is None:
        return None
    return _with_live_enabled(entry)


def list_channel_entries() -> list[ChannelEntry]:
    """返回全部已注册渠道 entry（注册顺序），enabled 现读。"""
    return [_with_live_enabled(entry) for entry in _REGISTRY.values()]


def list_channels() -> list[dict[str, Any]]:
    """返回全部渠道的公共描述（无账号统计），enabled 现读。"""
    return [entry.to_public_dict() for entry in list_channel_entries()]


def get_turnstile_requirement(channel_id: str) -> dict | None:
    """返回渠道的 Cloudflare Turnstile 求解要求；无要求时返回 None。

    仅当 entry 声明 needs_turnstile=True 且 sitekey 非空时返回
    ``{"sitekey": ..., "action": ...}``（action 未实证时可能为 None）。
    供注册机/客户端统一查询，避免各自硬编码渠道特判。
    """
    key = str(channel_id or "").strip().lower()
    entry = _REGISTRY.get(key)
    if entry is None:
        return None
    if not entry.needs_turnstile or not entry.turnstile_sitekey:
        return None
    return {
        "sitekey": entry.turnstile_sitekey,
        "action": entry.turnstile_action or None,
    }


def get_meter(channel_id: str):
    """取渠道的硬积分计量器；非 credits 渠道或未挂载返回 None。

    meter 由各渠道模块在 import 时通过 register_meter 自我登记（惰性，避免循环依赖）。
    首次访问某渠道时尝试引导其 meter 模块。
    """
    key = str(channel_id or "").strip().lower()
    if key and key not in _METER_REGISTRY:
        _bootstrap_meter(key)
    return _METER_REGISTRY.get(key)


# 渠道 id → meter 实例；由渠道模块 register_meter 填入
_METER_REGISTRY: dict[str, Any] = {}

# 渠道 id → 其 meter 模块的 import 路径（首次 get_meter 时惰性引导）
_METER_BOOTSTRAP: dict[str, str] = {
    "vivify": "services.backends.vivify_meter",
    "firefly": "services.backends.firefly_meter",
    "gptimage2": "services.backends.gptimage2_meter",
    "elss": "services.backends.newapi_meter",
    "tokshub": "services.backends.newapi_meter",
}


def register_meter(channel_id: str, meter: Any) -> None:
    """渠道模块在 import 时登记自己的 meter。"""
    key = str(channel_id or "").strip().lower()
    if key:
        _METER_REGISTRY[key] = meter


def _bootstrap_module(channel_id: str, field: str, legacy_paths: dict[str, str]) -> None:
    """按渠道声明惰性导入能力模块，历史映射仅作为旧声明兼容。"""
    entry = _REGISTRY.get(channel_id)
    path = str(getattr(entry, field, "") or "").strip() if entry else ""
    path = path or legacy_paths.get(channel_id, "")
    if not path:
        return
    try:
        import importlib

        importlib.import_module(path)
    except Exception:
        pass


def _bootstrap_meter(channel_id: str) -> None:
    """按渠道声明惰性导入 meter 模块。"""
    _bootstrap_module(channel_id, "meter_module", _METER_BOOTSTRAP)


# 渠道 id → probe 实例；由渠道模块 register_probe 填入
_PROBE_REGISTRY: dict[str, Any] = {}

# 渠道 id → 其 probe 模块的 import 路径（首次 get_probe 时惰性引导）
_PROBE_BOOTSTRAP: dict[str, str] = {
    "chatgpt": "services.backends.chatgpt_probe",
    "vivify": "services.backends.vivify_probe",
    "firefly": "services.backends.firefly_probe",
    "gptimage2": "services.backends.gptimage2_probe",
    "elss": "services.backends.newapi_probe",
    "tokshub": "services.backends.newapi_probe",
}


def register_probe(channel_id: str, probe: Any) -> None:
    """渠道模块在 import 时登记自己的 probe。"""
    key = str(channel_id or "").strip().lower()
    if key:
        _PROBE_REGISTRY[key] = probe


def get_probe(channel_id: str):
    """取渠道的探活适配器；未挂载返回 None。

    probe 由各渠道模块在 import 时通过 register_probe 自我登记（惰性，避免循环依赖）。
    首次访问某渠道时尝试引导其 probe 模块。
    """
    key = str(channel_id or "").strip().lower()
    if key and key not in _PROBE_REGISTRY:
        _bootstrap_probe(key)
    return _PROBE_REGISTRY.get(key)


def _bootstrap_probe(channel_id: str) -> None:
    """按渠道声明惰性导入 probe 模块。"""
    _bootstrap_module(channel_id, "probe_module", _PROBE_BOOTSTRAP)


def is_credits_channel(channel_id: str) -> bool | None:
    """是否硬积分渠道。

    判定顺序：
    1. 注册表 entry.meter_kind == "credits"
    2. get_meter 能取到（渠道已挂载 meter）
    3. 无法判断时返回 None，由调用方兜底

    不抛异常；get_channel / get_meter 失败都当「无法判断」。
    """
    key = str(channel_id or "").strip().lower()
    if not key:
        return None
    try:
        entry = get_channel(key)
        if entry is not None:
            return str(entry.meter_kind or "").strip().lower() == "credits"
        if get_meter(key) is not None:
            return True
    except Exception:
        return None
    return None


def channel_for_model(model_id: object) -> str:
    """模型 id → 渠道 id。

    约定：旁路渠道模型为 ``{channel_id}-...``；无匹配前缀则归默认 chatgpt。
    权威入口——业务侧「模型属于哪个渠道」应走这里，而不是散落 is_firefly_* 特判。
    """
    text = str(model_id or "").strip().lower()
    if not text:
        return DEFAULT_CHANNEL_ID
    for channel_id, entry in _REGISTRY.items():
        if entry.is_default:
            continue
        if text.startswith(f"{channel_id}-"):
            return channel_id
    return DEFAULT_CHANNEL_ID


def resolve_public_channel_id(channel: object = None, model: object = None) -> str:
    """图库公共身份：合法注册表 channel，否则非空 model 走 channel_for_model。

    空 model 不送进 channel_for_model，避免「无前缀即 chatgpt」把缺身份装成主体。
    投影结果不在注册表、或两边都缺 → unknown。
    """
    explicit = str(channel or "").strip().lower()
    if explicit and get_channel(explicit) is not None:
        return explicit
    model_text = str(model or "").strip()
    if not model_text:
        return UNKNOWN_CHANNEL_ID
    projected = channel_for_model(model_text)
    if get_channel(projected) is not None:
        return projected
    return UNKNOWN_CHANNEL_ID
