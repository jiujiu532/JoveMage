"""firefly 探活适配器（二期 stub）。

TODO(二期): 接 Cookie 探活 + Credits 对账；
现有 firefly Cookie 刷新间隔 / Credits 对账 为二期接入点。

当前 probe() 一律返回 UNREACHABLE，避免误删/误标。
"""

from __future__ import annotations

from typing import Any

from services.channels.probe_dispatch import ProbeOutcome, register_probe


class FireflyProbe:
    """Firefly 占位探活：二期前不判活、不改状态。"""

    # inspect-preview / 前端用：真探活落地前标 stub，避免误显示为可用
    is_stub = True

    def probe(self, account: dict[str, Any]) -> ProbeOutcome:
        # TODO(二期): Cookie 探活 + Credits 对账
        # 现有 firefly Cookie 刷新间隔 / Credits 对账 为二期接入点
        _ = account
        return ProbeOutcome.UNREACHABLE


firefly_probe = FireflyProbe()

# 模块加载即登记
register_probe("firefly", firefly_probe)
