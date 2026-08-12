"""一键巡检后果预估：只读本地缓存 + 渠道策略，不调上游、不改状态。"""

from __future__ import annotations

from typing import Any

from services.channels.probe_dispatch import channel_id_of_account
from services.channels.registry import get_channel, get_probe

# 仅当 entry.name 偏长时的展示短名兜底（新渠道用 entry.name 即可，无需再登记）
_CHANNEL_SHORT_NAME_FALLBACK: dict[str, str] = {
    "firefly": "Firefly",  # entry.name = "Adobe Firefly"
}

_STATUS_NORMAL = "正常"
_STATUS_LIMITED = "限流"
_STATUS_INVALID = "异常"
_STATUS_DISABLED = "禁用"


def channel_display_name(channel_id: str) -> str:
    """渠道展示名：优先注册表 entry.name；偏长名走极小短名兜底，再回落 id。

    新渠道只需在 registry 写好 entry.name，无需再改本表。
    """
    cid = str(channel_id or "").strip().lower() or "chatgpt"
    # 仅 firefly 等 entry.name 偏长时覆盖；vivify 等短名直接用 entry.name
    short = _CHANNEL_SHORT_NAME_FALLBACK.get(cid)
    if short:
        return short
    entry = get_channel(cid)
    if entry is not None and entry.name:
        return str(entry.name)
    return cid


def is_probe_available(channel_id: str) -> bool:
    """该渠道是否有真 probe。

    判定：get_probe 能取到，且不是兜底 BaseProbe 本体，且未标记 is_stub。
    不 import 各渠道 probe 实体类。
    """
    from services.channels.probe import BaseProbe

    probe = get_probe(channel_id)
    if probe is None:
        return False
    # 精确 BaseProbe 实例才是兜底；ChatGPTProbe 等子类不算
    if type(probe) is BaseProbe:
        return False
    if bool(getattr(probe, "is_stub", False)):
        return False
    return True


def policy_source(config_obj: Any, channel_id: str, key: str) -> str:
    """渠道段是否显式覆盖了 key：true/false → channel；缺省/None(跟随全局) → global。"""
    cid = str(channel_id or "").strip().lower() or "chatgpt"
    section = config_obj._channel_section(cid)
    # 三态：None 也是「跟随全局」，不算渠道覆盖（与 channel_auto_remove_* 读路径一致）
    if key in section and section.get(key) is not None:
        return "channel"
    return "global"


def estimate_inspect_preview(
    accounts: list[dict[str, Any]] | None,
    *,
    config_obj: Any,
) -> dict[str, Any]:
    """按本地 status + 渠道生效策略估算巡检后果。

    - 禁用号跳过不计
    - 异常 → invalid 策略开删/关标
    - 限流 → exhausted 策略开删/关标
    - 正常 → ok
    """
    total = 0
    estimated_delete = 0
    estimated_mark = 0
    estimated_ok = 0

    # channel_id → 累计
    buckets: dict[str, dict[str, Any]] = {}

    for account in accounts or []:
        if not isinstance(account, dict):
            continue
        status = str(account.get("status") or "").strip()
        if status == _STATUS_DISABLED:
            continue

        cid = channel_id_of_account(account)
        bucket = buckets.get(cid)
        if bucket is None:
            auto_remove_invalid = bool(config_obj.channel_auto_remove_invalid(cid))
            auto_remove_exhausted = bool(config_obj.channel_auto_remove_exhausted(cid))
            bucket = {
                "id": cid,
                "name": channel_display_name(cid),
                "count": 0,
                "probe_available": is_probe_available(cid),
                "auto_remove_invalid": auto_remove_invalid,
                "auto_remove_invalid_source": policy_source(
                    config_obj, cid, "auto_remove_invalid"
                ),
                "auto_remove_exhausted": auto_remove_exhausted,
                "auto_remove_exhausted_source": policy_source(
                    config_obj, cid, "auto_remove_exhausted"
                ),
                "estimated_delete": 0,
                "estimated_mark": 0,
                "estimated_ok": 0,
            }
            buckets[cid] = bucket

        bucket["count"] = int(bucket["count"]) + 1
        total += 1

        if status == _STATUS_INVALID:
            if bucket["auto_remove_invalid"]:
                estimated_delete += 1
                bucket["estimated_delete"] = int(bucket["estimated_delete"]) + 1
            else:
                estimated_mark += 1
                bucket["estimated_mark"] = int(bucket["estimated_mark"]) + 1
        elif status == _STATUS_LIMITED:
            if bucket["auto_remove_exhausted"]:
                estimated_delete += 1
                bucket["estimated_delete"] = int(bucket["estimated_delete"]) + 1
            else:
                estimated_mark += 1
                bucket["estimated_mark"] = int(bucket["estimated_mark"]) + 1
        else:
            # 正常及其它未知状态：按 ok 计（不会因本地缓存触发删/标）
            estimated_ok += 1
            bucket["estimated_ok"] = int(bucket["estimated_ok"]) + 1

    # 渠道顺序：注册表顺序优先，未知 id 按出现顺序追加
    ordered_ids: list[str] = []
    try:
        from services.channels.registry import list_channel_entries

        for entry in list_channel_entries():
            if entry.id in buckets:
                ordered_ids.append(entry.id)
    except Exception:
        pass
    for cid in buckets:
        if cid not in ordered_ids:
            ordered_ids.append(cid)

    channels = [buckets[cid] for cid in ordered_ids]
    return {
        "total": total,
        "estimated_delete": estimated_delete,
        "estimated_mark": estimated_mark,
        "estimated_ok": estimated_ok,
        "channels": channels,
    }
