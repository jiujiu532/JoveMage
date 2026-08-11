"""渠道探活：系统定巡检/刷新骨架，渠道只返回四态结论。

设计要点：
- 调度/删除/打标固定在系统侧；probe 只回答「这个号现在怎么样」。
- 四态：ok / invalid / exhausted / unreachable。
- 新渠道未实现时走 BaseProbe → unreachable（安全兜底，不误删）。
- 禁止在 probe 内删除账号或写 status——只判结论返回。
"""

from __future__ import annotations

from typing import Protocol, runtime_checkable


class ProbeOutcome:
    """探活四态常量（字符串，便于日志/序列化）。"""

    OK = "ok"
    INVALID = "invalid"
    EXHAUSTED = "exhausted"
    UNREACHABLE = "unreachable"

    ALL = (OK, INVALID, EXHAUSTED, UNREACHABLE)


@runtime_checkable
class ChannelProbe(Protocol):
    """渠道探活能力。

    约定：禁止在 probe 内做删除/写状态——只判结论返回；
    删除与打标由系统侧按策略（channel_auto_remove_* 等）统一处理。
    """

    def probe(self, account: dict) -> str:
        """探活一次，返回 ProbeOutcome 四态之一。"""
        ...


class BaseProbe:
    """默认探活实现：一律 unreachable。

    新渠道零配置安全兜底——连不上不等于废号，避免误删。
    """

    def probe(self, account: dict) -> str:  # pragma: no cover - 安全兜底
        return ProbeOutcome.UNREACHABLE
