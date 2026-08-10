#!/usr/bin/env python3
"""为「真链路」本地测试准备 data/：清演示号、写注册机 AHEM、开 vivify。

默认：
  - 若 accounts 全是 example.com 演示号 → 备份后清空，留给注册机真出号
  - 若已有非 example.com 真号 → 保留，只删演示号
  - 写入 data/register.json（AHEM + channel 默认 chatgpt，可在 UI 切 vivify）
  - 在 config.json 打开 vivify_enabled（其余配置不动）

用法（仓库根）：
  uv run python scripts/prepare_live_data.py
  uv run python scripts/prepare_live_data.py --keep-demo   # 不清号，只配注册/vivify
  uv run python scripts/prepare_live_data.py --force-empty # 强制清空全部账号
"""

from __future__ import annotations

import argparse
import json
import shutil
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DATA = ROOT / "data"
ACCOUNTS = DATA / "accounts.json"
REGISTER = DATA / "register.json"
CONFIG = ROOT / "config.json"

AHEM_API = "https://mail.jiuuij.de5.net/api"
AHEM_DOMAIN = "gpt.enjoyapi.bond"


def _load_json(path: Path, default):
    if not path.exists():
        return default
    try:
        return json.loads(path.read_text(encoding="utf-8"))
    except Exception:
        return default


def _save_json(path: Path, data) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def _accounts_list(raw) -> list:
    if isinstance(raw, list):
        return [x for x in raw if isinstance(x, dict)]
    if isinstance(raw, dict):
        for key in ("accounts", "items", "data"):
            if isinstance(raw.get(key), list):
                return [x for x in raw[key] if isinstance(x, dict)]
        # id -> account map
        vals = list(raw.values())
        if vals and isinstance(vals[0], dict) and (
            "email" in vals[0] or "access_token" in vals[0] or "source_type" in vals[0]
        ):
            return [x for x in vals if isinstance(x, dict)]
    return []


def _is_demo_account(acc: dict) -> bool:
    if acc.get("is_demo"):
        return True
    email = str(acc.get("email") or "").lower()
    if email.endswith("@example.com"):
        return True
    # 演示注入常用假 token 很短/占位时仍按 email 判
    return False


def prepare_accounts(*, keep_demo: bool, force_empty: bool) -> tuple[int, int]:
    raw = _load_json(ACCOUNTS, [])
    items = _accounts_list(raw)
    if force_empty:
        keep: list[dict] = []
    elif keep_demo:
        keep = items
    else:
        keep = [a for a in items if not _is_demo_account(a)]

    removed = len(items) - len(keep)
    if removed > 0 or force_empty:
        stamp = time.strftime("%Y%m%d-%H%M%S")
        bak = DATA / f"accounts.json.bak-before-live-{stamp}"
        if ACCOUNTS.exists():
            shutil.copy2(ACCOUNTS, bak)
            print(f"[accounts] 已备份 -> {bak.name}")
        # 保持 list 形态（与当前文件一致）
        _save_json(ACCOUNTS, keep)
        print(f"[accounts] 保留真号 {len(keep)}，移除演示号 {removed}")
    else:
        print(f"[accounts] 无需清理（真号 {len(keep)}，演示号 0）")
    return len(keep), removed


def prepare_register() -> None:
    existing = _load_json(REGISTER, {})
    if not isinstance(existing, dict):
        existing = {}

    mail = existing.get("mail") if isinstance(existing.get("mail"), dict) else {}
    providers = mail.get("providers") if isinstance(mail.get("providers"), list) else []

    # 确保有可用 AHEM，且至少有一个允许域名（空域名虽可远端拉取，但 UI 空白易误判）
    ahem_entries = [
        p for p in providers
        if isinstance(p, dict) and str(p.get("type") or "").lower() == "ahem" and p.get("enable") is not False
    ]
    if not ahem_entries:
        providers = [
            {
                "id": "ahem-live",
                "type": "ahem",
                "enable": True,
                "label": "AHEM (live)",
                "api_base": AHEM_API,
                "domain": [AHEM_DOMAIN],
            },
            *[p for p in providers if isinstance(p, dict)],
        ]
        print(f"[register] 写入 AHEM provider api={AHEM_API} domain={AHEM_DOMAIN}")
    else:
        for p in ahem_entries:
            raw_domains = p.get("domain") or []
            if isinstance(raw_domains, list):
                domains = [str(x).strip() for x in raw_domains if str(x).strip()]
            else:
                domains = [str(raw_domains).strip()] if str(raw_domains).strip() else []
            if not domains:
                p["domain"] = [AHEM_DOMAIN]
                print(f"[register] AHEM 允许域名为空，已补 {AHEM_DOMAIN}")
            if not str(p.get("api_base") or "").strip():
                p["api_base"] = AHEM_API
        print("[register] 已有启用中的 AHEM，保留/补全域名")

    cfg = {
        **existing,
        "channel": existing.get("channel") or "chatgpt",
        "total": int(existing.get("total") or 1),
        "threads": int(existing.get("threads") or 1),
        "mode": existing.get("mode") or "total",
        "enabled": False,
        "proxy": existing.get("proxy") or "",
        "proxy_pool": existing.get("proxy_pool") if isinstance(existing.get("proxy_pool"), list) else [],
        "mail": {
            **mail,
            "providers": providers,
            "request_timeout": mail.get("request_timeout") or 30,
            "wait_timeout": mail.get("wait_timeout") or 120,
            "wait_interval": mail.get("wait_interval") or 3,
        },
    }
    _save_json(REGISTER, cfg)
    print(f"[register] 已写 {REGISTER.relative_to(ROOT)}（UI 可切换 channel=chatgpt|vivify）")


def prepare_config() -> None:
    if not CONFIG.exists():
        print("[config] 无 config.json，跳过 vivify 开关（请用环境变量 CHATGPT2API_VIVIFY_ENABLED=true）")
        return
    cfg = _load_json(CONFIG, {})
    if not isinstance(cfg, dict):
        return
    changed = False
    if not cfg.get("vivify_enabled"):
        cfg["vivify_enabled"] = True
        changed = True
    if not str(cfg.get("vivify_default_model") or "").strip():
        cfg["vivify_default_model"] = "vivify-gpt-image-2"
        changed = True
    if not str(cfg.get("vivify_base_url") or "").strip():
        cfg["vivify_base_url"] = "https://vivify.video"
        changed = True
    if changed:
        stamp = time.strftime("%Y%m%d-%H%M%S")
        bak = ROOT / f"config.json.bak-before-live-{stamp}"
        shutil.copy2(CONFIG, bak)
        _save_json(CONFIG, cfg)
        print(f"[config] vivify_enabled=true（备份 {bak.name}）")
    else:
        print("[config] vivify 已启用，无需改")


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--keep-demo", action="store_true", help="保留演示号")
    ap.add_argument("--force-empty", action="store_true", help="强制清空全部账号")
    args = ap.parse_args()

    DATA.mkdir(parents=True, exist_ok=True)
    prepare_accounts(keep_demo=args.keep_demo, force_empty=args.force_empty)
    prepare_register()
    prepare_config()
    print("[ok] live 数据已就绪")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
