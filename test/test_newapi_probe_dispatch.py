"""probe_dispatch credits details 探活表惰性化：两种 import 顺序都不漏 elss/tokshub。

问题背景：newapi_probe 会反向 import probe_dispatch（取 ProbeOutcome/register_probe）。
若在 probe_dispatch 模块导入期构建 details 表，会把半初始化的 newapi_probe 收进去，
漏掉 elss/tokshub。修复后改为访问时惰性取/刷新（_get_credits_details_probes）。
本测试在全新子进程里分别验证两种 import 顺序，避免本进程已导入状态干扰。
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
import unittest

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

_REPO_ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def _credits_table_keys_after_import(first_module: str) -> list[str]:
    """在全新子进程里先导入 first_module，再取 credits details 表键（排序后）。"""
    code = (
        "import os\n"
        "os.environ['CHATGPT2API_AUTH_KEY'] = 'test-auth'\n"
        "import importlib\n"
        f"importlib.import_module({first_module!r})\n"
        "from services.channels import probe_dispatch\n"
        "table = probe_dispatch._get_credits_details_probes()\n"
        "import json\n"
        "print(json.dumps(sorted(table.keys())))\n"
    )
    proc = subprocess.run(
        [sys.executable, "-c", code],
        capture_output=True,
        text=True,
        cwd=_REPO_ROOT,
    )
    if proc.returncode != 0:
        raise AssertionError(
            f"subprocess import({first_module!r}) failed rc={proc.returncode}: {proc.stderr}"
        )
    lines = [ln for ln in (proc.stdout or "").splitlines() if ln.strip()]
    if not lines:
        raise AssertionError(f"no output from subprocess import({first_module!r})")
    return json.loads(lines[-1])


class CreditsDetailsLazyTableTests(unittest.TestCase):
    def test_probe_dispatch_first_includes_newapi(self) -> None:
        keys = _credits_table_keys_after_import("services.channels.probe_dispatch")
        self.assertIn("elss", keys)
        self.assertIn("tokshub", keys)
        self.assertIn("vivify", keys)
        self.assertIn("firefly", keys)

    def test_newapi_probe_first_includes_newapi(self) -> None:
        # 回归：newapi_probe 先导入时，模块导入期构建会漏掉 elss/tokshub
        keys = _credits_table_keys_after_import("services.backends.newapi_probe")
        self.assertIn("elss", keys)
        self.assertIn("tokshub", keys)
        self.assertIn("vivify", keys)

    def test_lazy_accessor_returns_callable_entries(self) -> None:
        from services.channels import probe_dispatch

        table = probe_dispatch._get_credits_details_probes()
        self.assertIn("elss", table)
        self.assertIn("tokshub", table)
        self.assertTrue(callable(table["elss"]))
        self.assertTrue(callable(table["tokshub"]))
        self.assertTrue(callable(table["vivify"]))


if __name__ == "__main__":
    unittest.main()
