#!/usr/bin/env python3
"""为「真链路」本地测试准备 data/：清演示数据、写注册机 AHEM、开 vivify。

默认会清理：
  - @example.com / is_demo 演示账号
  - 演示注入的调用日志、channel_usage、dashboard 指标
  - 画廊 mock 图（小色块 + tags 含 mock）与对应索引
  - 演示 image_tasks

会保留：
  - 非演示真实账号
  - 真实 vivify / 非 example 邮箱相关的调用与用量
  - 真实大图（非 mock 标签、非演示色块文件名）

用法（仓库根）：
  uv run python scripts/prepare_live_data.py
  uv run python scripts/prepare_live_data.py --keep-demo   # 不清演示，只配注册/vivify
  uv run python scripts/prepare_live_data.py --force-empty # 强制清空全部账号
  uv run python scripts/prepare_live_data.py --purge-all-ops  # 连真实调用/图也清掉，只留账号+配置
"""

from __future__ import annotations

import argparse
import json
import re
import shutil
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DATA = ROOT / "data"
ACCOUNTS = DATA / "accounts.json"
REGISTER = DATA / "register.json"
CONFIG = ROOT / "config.json"
LOGS = DATA / "logs.jsonl"
CHANNEL_USAGE = DATA / "channel_usage.json"
DASHBOARD = DATA / "dashboard_metrics.json"
IMAGE_INDEX = DATA / "image_index.json"
IMAGE_TAGS = DATA / "image_tags.json"
IMAGE_TASKS = DATA / "image_tasks.json"
IMAGES_DIR = DATA / "images"
THUMBS_DIR = DATA / "image_thumbnails"

AHEM_API = "https://mail.jiuuij.de5.net/api"
AHEM_DOMAIN = "gpt.enjoyapi.bond"

_DEMO_COLOR_RE = re.compile(
    r"_(cyan|slate|ink|rose|yellow|green|red|orange|grey|blue|violet|gold)\.png$",
    re.I,
)
_DEMO_EMAIL_SUFFIXES = (
    "@example.com",
    "@example.org",
    "@example.net",
)
_DEMO_ACCOUNT_IDS = {
    "adobe-acc-alpha",
    "adobe-acc-beta",
    "adobe-acc-gamma",
    "adobe-acc-delta",
    "system",
}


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


def _backup(path: Path, label: str) -> Path | None:
    if not path.exists():
        return None
    stamp = time.strftime("%Y%m%d-%H%M%S")
    bak = path.with_name(f"{path.name}.bak-before-live-{label}-{stamp}")
    shutil.copy2(path, bak)
    print(f"[backup] {path.name} -> {bak.name}")
    return bak


def _accounts_list(raw) -> list:
    if isinstance(raw, list):
        return [x for x in raw if isinstance(x, dict)]
    if isinstance(raw, dict):
        for key in ("accounts", "items", "data"):
            if isinstance(raw.get(key), list):
                return [x for x in raw[key] if isinstance(x, dict)]
        vals = list(raw.values())
        if vals and isinstance(vals[0], dict) and (
            "email" in vals[0] or "access_token" in vals[0] or "source_type" in vals[0]
        ):
            return [x for x in vals if isinstance(x, dict)]
    return []


def _is_demo_email(email: object) -> bool:
    text = str(email or "").strip().lower()
    if not text:
        return False
    return any(text.endswith(suffix) for suffix in _DEMO_EMAIL_SUFFIXES)


def _is_demo_account(acc: dict) -> bool:
    if acc.get("is_demo"):
        return True
    return _is_demo_email(acc.get("email"))


def _is_demo_account_id(value: object) -> bool:
    text = str(value or "").strip().lower()
    if not text:
        return False
    if text in _DEMO_ACCOUNT_IDS:
        return True
    return _is_demo_email(text)


def _urls_text(detail: dict) -> str:
    urls = detail.get("urls")
    if isinstance(urls, list):
        return " ".join(str(u) for u in urls)
    return str(urls or "")


def _is_demo_call_log(entry: dict) -> bool:
    """识别 _inject_demo_data / 旧 mock 调用日志。"""
    if not isinstance(entry, dict) or entry.get("type") != "call":
        return False
    detail = entry.get("detail") if isinstance(entry.get("detail"), dict) else {}
    email = str(detail.get("account_email") or "").strip().lower()
    if _is_demo_email(email):
        return True
    urls = _urls_text(detail).lower()
    if "example.test" in urls or "example.com/" in urls:
        return True
    duration = detail.get("duration_ms")
    try:
        duration_ms = int(duration or 0)
    except (TypeError, ValueError):
        duration_ms = 0
    key_name = str(detail.get("key_name") or "").strip()
    model = str(detail.get("model") or "").lower()
    # 演示注入：极短耗时 + 无真实邮箱 + 无真实 URL（Owner / 管理员 等）
    if duration_ms <= 50 and not email and not urls:
        return True
    if key_name in {"Owner", "管理员", "admin"} and duration_ms <= 50 and not email:
        return True
    if key_name == "Owner" and model.startswith("firefly-") and _is_demo_email(email):
        return True
    # firefly 演示账号邮箱族
    if email in {
        "adobe.li@example.com",
        "firefly.wang@example.com",
        "express.zhang@example.com",
        "kling.chen@example.com",
        "alice.chen@example.com",
        "bob.wang@example.com",
    }:
        return True
    return False


def _is_demo_usage_row(row: dict) -> bool:
    if not isinstance(row, dict):
        return True
    if _is_demo_account_id(row.get("account_id")):
        return True
    note = str(row.get("note") or "").lower()
    if "demo" in note or "mock" in note:
        return True
    return False


def _is_mock_image_rel(rel: str, tags: dict[str, list] | None = None) -> bool:
    path = str(rel or "").replace("\\", "/").lstrip("/")
    name = path.rsplit("/", 1)[-1]
    if _DEMO_COLOR_RE.search(name):
        return True
    if tags and path in tags:
        tag_list = tags.get(path) or []
        if isinstance(tag_list, list) and any(str(t).lower() == "mock" for t in tag_list):
            return True
    # 磁盘上极小占位/损坏文件（真实成图通常 > 几十 KB）
    img_path = IMAGES_DIR / path
    try:
        if img_path.is_file() and img_path.stat().st_size < 1024:
            return True
    except OSError:
        pass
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
        _backup(ACCOUNTS, "accounts")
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
        _backup(CONFIG, "config")
        _save_json(CONFIG, cfg)
        print("[config] vivify_enabled=true")
    else:
        print("[config] vivify 已启用，无需改")


def purge_logs(*, purge_all: bool) -> None:
    if not LOGS.exists():
        print("[logs] 无 logs.jsonl")
        return
    lines = LOGS.read_text(encoding="utf-8").splitlines()
    kept: list[str] = []
    removed = 0
    for line in lines:
        text = line.strip()
        if not text:
            continue
        try:
            entry = json.loads(text)
        except Exception:
            kept.append(line)
            continue
        if purge_all and entry.get("type") == "call":
            removed += 1
            continue
        if entry.get("type") == "call" and _is_demo_call_log(entry):
            removed += 1
            continue
        kept.append(json.dumps(entry, ensure_ascii=False))
    if removed:
        _backup(LOGS, "logs")
        LOGS.write_text(("\n".join(kept) + ("\n" if kept else "")), encoding="utf-8")
    print(f"[logs] 保留 {len(kept)} 行，移除演示/调用 {removed}")


def purge_channel_usage(*, purge_all: bool) -> None:
    rows = _load_json(CHANNEL_USAGE, [])
    if not isinstance(rows, list):
        rows = []
    if purge_all:
        keep: list = []
    else:
        keep = [r for r in rows if isinstance(r, dict) and not _is_demo_usage_row(r)]
    removed = len(rows) - len(keep)
    if removed:
        _backup(CHANNEL_USAGE, "usage")
        _save_json(CHANNEL_USAGE, keep)
    print(f"[channel_usage] 保留 {len(keep)}，移除演示 {removed}")


def purge_dashboard(*, purge_all: bool) -> None:
    """演示 dashboard 与注入日志绑定；live 下直接重置为空窗口。"""
    existing = _load_json(DASHBOARD, {})
    if not isinstance(existing, dict):
        existing = {}
    # 只要做过演示清理或要求 purge，就重置，避免假成功率/假日曲线
    if purge_all or existing:
        _backup(DASHBOARD, "dashboard")
        _save_json(
            DASHBOARD,
            {
                "version": int(existing.get("version") or 1),
                "retention_days": int(existing.get("retention_days") or 30),
                "updated_at": time.strftime("%Y-%m-%dT%H:%M:%S+08:00"),
                "days": {},
            },
        )
        print("[dashboard] 已重置为空指标窗口")
    else:
        print("[dashboard] 已空，跳过")


def purge_images_and_gallery(*, purge_all: bool) -> None:
    tags_raw = _load_json(IMAGE_TAGS, {})
    tags: dict[str, list] = tags_raw if isinstance(tags_raw, dict) else {}
    index_raw = _load_json(IMAGE_INDEX, {"items": {}})
    if not isinstance(index_raw, dict):
        index_raw = {"items": {}}
    items = index_raw.get("items")
    if not isinstance(items, dict):
        items = {}

    remove_rels: set[str] = set()
    if purge_all:
        remove_rels = set(items.keys()) | set(tags.keys())
        # 也扫磁盘
        if IMAGES_DIR.exists():
            for path in IMAGES_DIR.rglob("*"):
                if path.is_file():
                    remove_rels.add(path.relative_to(IMAGES_DIR).as_posix())
    else:
        for rel in list(items.keys()) + list(tags.keys()):
            if _is_mock_image_rel(str(rel), tags):
                remove_rels.add(str(rel).replace("\\", "/"))
        # 磁盘上的 color mock 文件
        if IMAGES_DIR.exists():
            for path in IMAGES_DIR.rglob("*.png"):
                rel = path.relative_to(IMAGES_DIR).as_posix()
                if _is_mock_image_rel(rel, tags):
                    remove_rels.add(rel)

    if not remove_rels and not tags:
        print("[gallery] 无 mock 图需要清理")
        return

    _backup(IMAGE_INDEX, "image_index")
    _backup(IMAGE_TAGS, "image_tags")

    deleted_files = 0
    for rel in sorted(remove_rels):
        img = IMAGES_DIR / rel
        if img.exists() and img.is_file():
            img.unlink()
            deleted_files += 1
        thumb = THUMBS_DIR / rel
        if thumb.exists() and thumb.is_file():
            thumb.unlink()
        items.pop(rel, None)
        tags.pop(rel, None)

    # 去掉 tags 里残留 mock
    for rel, tag_list in list(tags.items()):
        if isinstance(tag_list, list) and any(str(t).lower() == "mock" for t in tag_list):
            tags.pop(rel, None)
            items.pop(rel, None)

    index_raw["items"] = items
    _save_json(IMAGE_INDEX, index_raw)
    _save_json(IMAGE_TAGS, tags)
    print(f"[gallery] 删除 mock 文件 {deleted_files}，索引剩余 {len(items)}")


def purge_image_tasks(*, purge_all: bool) -> None:
    raw = _load_json(IMAGE_TASKS, {"tasks": []})
    if not isinstance(raw, dict):
        raw = {"tasks": []}
    tasks = raw.get("tasks")
    if not isinstance(tasks, list):
        tasks = []
    if purge_all:
        keep: list = []
    else:
        keep = []
        for task in tasks:
            if not isinstance(task, dict):
                continue
            model = str(task.get("model") or "").lower()
            # 保留真实 vivify / 有真实 data url 且非 example 的任务
            data = task.get("data") if isinstance(task.get("data"), list) else []
            urls = " ".join(str((item or {}).get("url") or "") for item in data if isinstance(item, dict))
            if "example." in urls.lower():
                continue
            if model.startswith("vivify") or "enjoyapi" in urls or "/images/2026/08/" in urls:
                keep.append(task)
                continue
            # 其余旧任务（演示/无价值）丢弃
        # 上面默认丢弃非 vivify 旧任务，避免 Owner 假任务残留
    removed = len(tasks) - len(keep)
    if removed:
        _backup(IMAGE_TASKS, "image_tasks")
        raw["tasks"] = keep
        _save_json(IMAGE_TASKS, raw)
    print(f"[image_tasks] 保留 {len(keep)}，移除 {removed}")


def purge_demo_ops(*, purge_all: bool) -> None:
    print("[ops] 清理演示调用/画廊/指标 …")
    purge_logs(purge_all=purge_all)
    purge_channel_usage(purge_all=purge_all)
    purge_dashboard(purge_all=True)  # 演示曲线不可信，live 一律重置
    purge_images_and_gallery(purge_all=purge_all)
    purge_image_tasks(purge_all=purge_all)


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--keep-demo", action="store_true", help="保留演示号与演示运营数据")
    ap.add_argument("--force-empty", action="store_true", help="强制清空全部账号")
    ap.add_argument(
        "--purge-all-ops",
        action="store_true",
        help="清空全部调用日志/用量/图库/任务（只留账号与配置）",
    )
    args = ap.parse_args()

    DATA.mkdir(parents=True, exist_ok=True)
    prepare_accounts(keep_demo=args.keep_demo, force_empty=args.force_empty)
    if not args.keep_demo:
        purge_demo_ops(purge_all=bool(args.purge_all_ops))
    else:
        print("[ops] --keep-demo：跳过运营数据清理")
    prepare_register()
    prepare_config()
    print("[ok] live 数据已就绪（无演示假数据）")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
