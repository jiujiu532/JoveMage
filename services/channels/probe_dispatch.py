"""按渠道分流探活：消灭写死 ChatGPT 的刷新/巡检入口。

依赖 probe-core 骨架（`services.channels.probe` 的 ProbeOutcome / get_probe，
以及 registry 的 register_probe）。骨架未合并时本模块提供最小兼容层，
保证适配器与入口可独立联调；合并后优先走正式接口。
"""

from __future__ import annotations

from dataclasses import dataclass
from datetime import datetime, timezone
from enum import Enum
from typing import Any, Protocol, runtime_checkable

from services.channels.registry import DEFAULT_CHANNEL_ID, get_channel

# ---------------------------------------------------------------------------
# ProbeOutcome / 协议：优先正式骨架，缺失时本地兼容
# ---------------------------------------------------------------------------

try:
    from services.channels.probe import (  # type: ignore
        BaseProbe as _BaseProbe,
        ChannelProbe as _ChannelProbe,
        ProbeOutcome as _ProbeOutcome,
    )

    ProbeOutcome = _ProbeOutcome
    BaseProbe = _BaseProbe
    ChannelProbe = _ChannelProbe
except Exception:
    class ProbeOutcome(str, Enum):
        """探活四态（与 probe-core 契约对齐）。"""

        OK = "ok"
        INVALID = "invalid"
        EXHAUSTED = "exhausted"
        UNREACHABLE = "unreachable"

    @runtime_checkable
    class ChannelProbe(Protocol):
        def probe(self, account: dict[str, Any]) -> ProbeOutcome: ...

    class BaseProbe:
        """探活适配器基类占位。"""

        def probe(self, account: dict[str, Any]) -> ProbeOutcome:  # pragma: no cover
            return ProbeOutcome.UNREACHABLE


# 本地 fallback 注册表：registry 尚未提供 register_probe/get_probe 时使用
_LOCAL_PROBE_REGISTRY: dict[str, Any] = {}


def register_probe(channel_id: str, probe: Any) -> None:
    """登记探活适配器；优先写正式 registry，并同步本地表。"""
    key = str(channel_id or "").strip().lower()
    if not key:
        return
    _LOCAL_PROBE_REGISTRY[key] = probe
    try:
        from services.channels import registry as channel_registry

        reg = getattr(channel_registry, "register_probe", None)
        if callable(reg):
            reg(key, probe)
    except Exception:
        pass


def get_probe(channel_id: str) -> Any | None:
    """取渠道探活适配器；正式 registry 优先，再回落本地表。"""
    key = str(channel_id or "").strip().lower()
    if not key:
        return None
    try:
        from services.channels import registry as channel_registry

        getter = getattr(channel_registry, "get_probe", None)
        if callable(getter):
            probe = getter(key)
            if probe is not None:
                return probe
    except Exception:
        pass
    if key not in _LOCAL_PROBE_REGISTRY:
        _bootstrap_probe(key)
    return _LOCAL_PROBE_REGISTRY.get(key)


def _bootstrap_probe(channel_id: str) -> None:
    """惰性导入渠道 probe 模块（模块级会 register_probe）。

    权威表：registry._PROBE_BOOTSTRAP（单表；新渠道只登记一处）。
    """
    path = None
    try:
        from services.channels import registry as channel_registry

        bootstrap = getattr(channel_registry, "_PROBE_BOOTSTRAP", None)
        if isinstance(bootstrap, dict):
            path = bootstrap.get(channel_id)
    except Exception:
        pass
    if not path:
        return
    try:
        import importlib

        importlib.import_module(str(path))
    except Exception:
        pass


def channel_id_of_account(account: dict[str, Any] | None) -> str:
    """账号 → 渠道 id：source_type 命中已注册渠道则用之，否则归默认 chatgpt。"""
    if not isinstance(account, dict):
        return DEFAULT_CHANNEL_ID
    source = str(account.get("source_type") or "").strip().lower()
    if not source:
        return DEFAULT_CHANNEL_ID
    entry = get_channel(source)
    if entry is not None:
        return entry.id
    # 兜底：source_type 命中注册表里的非默认渠道（get_channel 因异常失败时）
    try:
        from services.channels.registry import list_channel_entries

        for e in list_channel_entries():
            if not e.is_default and e.id == source:
                return source
    except Exception:
        pass
    return DEFAULT_CHANNEL_ID


def is_chatgpt_channel(channel_id: str) -> bool:
    """主体航道（ChatGPT）仍走 fetch_remote_info 老路径。

    末尾集合是 ChatGPT 账号的历史 source_type 别名（web/oauth/codex 等），
    不是渠道名，与渠道注册表无关，保持原样。
    """
    key = str(channel_id or "").strip().lower()
    if not key or key == DEFAULT_CHANNEL_ID:
        return True
    entry = get_channel(key)
    if entry is not None and bool(entry.is_default):
        return True
    return key in {"web", "oauth", "oauth_login", "codex", "chatgpt", "register", "passwordless"}


def dispatch_probe(account: dict[str, Any] | None) -> ProbeOutcome:
    """按账号渠道取 probe 并执行；无 probe 安全兜底 UNREACHABLE（不误删）。"""
    channel_id = channel_id_of_account(account)
    probe = get_probe(channel_id)
    if probe is None:
        return ProbeOutcome.UNREACHABLE
    try:
        result = probe.probe(account if isinstance(account, dict) else {})
    except Exception:
        # 适配器自身抛错：保守当不可达，避免误判废号
        return ProbeOutcome.UNREACHABLE
    if isinstance(result, ProbeOutcome):
        return result
    # 兼容返回字符串：归一到四态常量之一
    text = str(result or "").strip().lower()
    if text in ProbeOutcome.ALL:
        return text
    return ProbeOutcome.UNREACHABLE


@dataclass(slots=True)
class ProbeApplyResult:
    """入口侧应用探活结论后的摘要（便于计数）。"""

    channel_id: str
    outcome: ProbeOutcome
    removed: bool = False
    marked_invalid: bool = False
    marked_rate_limited: bool = False
    refreshed: bool = False
    remaining_credits: int | None = None
    error: str = ""


def _auto_remove_invalid(channel_id: str) -> bool:
    """渠道级废号自动删除；骨架未就绪时回落全局 auto_remove_invalid_accounts。"""
    try:
        from services.config import config

        fn = getattr(config, "channel_auto_remove_invalid", None)
        if callable(fn):
            return bool(fn(channel_id))
        return bool(getattr(config, "auto_remove_invalid_accounts", False))
    except Exception:
        return False


def _auto_remove_exhausted(channel_id: str) -> bool:
    """渠道级额度尽自动删除；骨架未就绪时回落全局 auto_remove_rate_limited_accounts。"""
    try:
        from services.config import config

        fn = getattr(config, "channel_auto_remove_exhausted", None)
        if callable(fn):
            return bool(fn(channel_id))
        return bool(getattr(config, "auto_remove_rate_limited_accounts", False))
    except Exception:
        return False


def _now_iso() -> str:
    return datetime.now(timezone.utc).isoformat()


def apply_probe_outcome(
    account_service: Any,
    account: dict[str, Any],
    outcome: ProbeOutcome,
    *,
    event: str = "probe",
    remaining_credits: int | None = None,
    error: str = "",
    remove_invalid: bool | None = None,
    remove_exhausted: bool | None = None,
) -> ProbeApplyResult:
    """把四态结论落到账号：删/标/写余额。UNREACHABLE 不改状态。

    只负责旁路渠道；ChatGPT 仍由 fetch_remote_info 自管。
    """
    token = str(
        (account or {}).get("access_token")
        or (account or {}).get("session_token")
        or ""
    ).strip()
    channel_id = channel_id_of_account(account)
    result = ProbeApplyResult(channel_id=channel_id, outcome=outcome, error=error)

    if not token:
        return result

    if outcome == ProbeOutcome.UNREACHABLE:
        # 不可达：不动状态，只记一次远端检查失败痕迹（可选，失败不影响主流程）
        try:
            account_service.update_account(
                token,
                {
                    "last_remote_check_attempt_at": _now_iso(),
                    "last_remote_check_event": event,
                    "last_remote_check_result": "unreachable",
                    "last_remote_check_error": str(error or "unreachable")[:300],
                    "last_remote_check_error_at": _now_iso(),
                },
                quiet=True,
            )
        except Exception:
            pass
        return result

    if outcome == ProbeOutcome.INVALID:
        should_remove = (
            _auto_remove_invalid(channel_id) if remove_invalid is None else bool(remove_invalid)
        )
        if should_remove:
            removed = bool(
                account_service.delete_accounts([token], return_items=False).get("removed")
            )
            result.removed = removed
            if not removed:
                account_service.update_account(
                    token,
                    {
                        "status": "异常",
                        "last_remote_check_result": "invalid",
                        "last_remote_checked_at": _now_iso(),
                        "last_remote_check_event": event,
                        "last_remote_check_error": str(error or "invalid")[:300],
                    },
                    quiet=True,
                )
                result.marked_invalid = True
        else:
            account_service.update_account(
                token,
                {
                    "status": "异常",
                    "last_remote_check_result": "invalid",
                    "last_remote_checked_at": _now_iso(),
                    "last_remote_check_event": event,
                    "last_remote_check_error": str(error or "invalid")[:300],
                },
                quiet=True,
            )
            result.marked_invalid = True
        return result

    if outcome == ProbeOutcome.EXHAUSTED:
        should_remove = (
            _auto_remove_exhausted(channel_id)
            if remove_exhausted is None
            else bool(remove_exhausted)
        )
        updates: dict[str, Any] = {
            "status": "限流",
            "last_remote_check_result": "exhausted",
            "last_remote_checked_at": _now_iso(),
            "last_remote_check_event": event,
        }
        if remaining_credits is not None:
            credits = max(0, int(remaining_credits))
            updates["remaining_credits"] = credits
            updates["credits"] = {"remaining": credits, "available": credits}
            updates["last_credits_checked_at"] = _now_iso()
            result.remaining_credits = credits
        else:
            updates["remaining_credits"] = 0
            updates["credits"] = {"remaining": 0, "available": 0}
            updates["last_credits_checked_at"] = _now_iso()
            result.remaining_credits = 0

        if should_remove:
            # 先标限流，再借 update_account 的 auto_remove_rate_limited 或显式删除
            updated = account_service.update_account(token, updates, quiet=True)
            if updated is None and account_service.get_account(token) is None:
                result.removed = True
            else:
                removed = bool(
                    account_service.delete_accounts([token], return_items=False).get("removed")
                )
                result.removed = removed
                if not removed:
                    result.marked_rate_limited = True
        else:
            account_service.update_account(token, updates, quiet=True)
            result.marked_rate_limited = True
        return result

    # OK：写余额（若有）+ 恢复正常 + 远端检查成功痕迹
    updates = {
        "status": "正常",
        "last_remote_check_result": "ok",
        "last_remote_checked_at": _now_iso(),
        "last_remote_check_attempt_at": _now_iso(),
        "last_remote_check_event": event,
        "last_remote_check_error": "",
    }
    if remaining_credits is not None:
        credits = max(0, int(remaining_credits))
        updates["remaining_credits"] = credits
        updates["credits"] = {"remaining": credits, "available": credits}
        updates["last_credits_checked_at"] = _now_iso()
        result.remaining_credits = credits
    account_service.update_account(token, updates, quiet=True)
    result.refreshed = True
    return result


def refresh_bypass_account(
    account_service: Any,
    account: dict[str, Any],
    *,
    event: str = "refresh_accounts",
    remove_invalid: bool | None = None,
) -> ProbeApplyResult:
    """旁路渠道刷新：探活 +（vivify）写余额 + 按策略删/标。

    返回 ProbeApplyResult；调用方按 removed/refreshed 计入 refreshed 数。
    """
    channel_id = channel_id_of_account(account)
    remaining: int | None = None
    error = ""

    # credits 渠道：一次探活同时完成判活与余额回写，避免 double hop。
    # 能 details 就 details（vivify/firefly/gptimage2/elss/tokshub），去硬编码特判；
    # 其它渠道走 dispatch_probe。details 表访问时惰性取/刷新，不缓存模块导入期结果。
    details_probe = _get_credits_details_probes().get(channel_id)
    if details_probe is not None:
        try:
            outcome, remaining, error = details_probe(account)
        except Exception as exc:
            outcome, remaining, error = ProbeOutcome.UNREACHABLE, None, str(exc)
    else:
        outcome = dispatch_probe(account)

    return apply_probe_outcome(
        account_service,
        account,
        outcome,
        event=event,
        remaining_credits=remaining,
        error=error,
        remove_invalid=remove_invalid,
        remove_exhausted=None,
    )


def _load_credits_details_probes() -> dict[str, Any]:
    """按注册表收集 credits 渠道的 details 探活函数（一次拿 outcome+余额）。

    约定：meter_kind=credits 的渠道，其 probe_module 导出 ``probe_<id>_details``。
    新 credits 渠道实现该函数即自动接入，无需在此登记。
    """
    table: dict[str, Any] = {}
    import importlib

    from services.channels.registry import list_channel_entries

    for entry in list_channel_entries():
        if str(entry.meter_kind or "").strip().lower() != "credits":
            continue
        module_path = str(entry.probe_module or "").strip()
        if not module_path:
            continue
        try:
            module = importlib.import_module(module_path)
            fn = getattr(module, f"probe_{entry.id}_details", None)
            if callable(fn):
                table[entry.id] = fn
        except Exception:
            continue
    return table


def _get_credits_details_probes() -> dict[str, Any]:
    """访问时惰性取/刷新 credits 渠道的 details 探活表（每次重取，不缓存模块导入期结果）。

    约定：meter_kind=credits 的渠道，其 probe_module 导出 ``probe_<id>_details``。
    新 credits 渠道实现该函数即自动接入，无需在此登记。

    不在模块导入期构建：newapi_probe 会反向 import probe_dispatch，若在模块导入期
    收集会把半初始化的 newapi_probe 收进去而漏掉 elss/tokshub。改为运行时每次访问
    重新 import + getattr：既保留既有渠道（vivify/firefly/gptimage2），又自动纳入
    新渠道（含后导入的 newapi_probe）。importlib.import_module 命中 sys.modules 缓存，
    仅 list + getattr，开销可忽略。
    """
    return _load_credits_details_probes()
