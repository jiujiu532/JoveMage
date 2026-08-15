from __future__ import annotations

import time
from collections.abc import Callable
from pathlib import Path
from threading import Event, Thread
from typing import Any

from fastapi import HTTPException, Request

from services.account_service import account_service
from services.auth_service import auth_service
from services.channels.probe_dispatch import channel_id_of_account
from services.channels.registry import channel_for_model, get_channel
from services.config import config

BASE_DIR = Path(__file__).resolve().parents[1]
WEB_DIST_DIR = BASE_DIR / "web_dist"

# 巡检 tick 下限，避免配置过短时空转过密
_MIN_WATCHER_TICK_SECONDS = 60
# 每渠道上次探活 epoch（模块内存；重启重置可接受；watcher 单线程读写）
_account_watcher_channel_last_run: dict[str, float] = {}


def extract_bearer_token(authorization: str | None) -> str:
    scheme, _, value = str(authorization or "").partition(" ")
    if scheme.lower() != "bearer" or not value.strip():
        return ""
    return value.strip()


def _legacy_admin_identity(token: str) -> dict[str, object] | None:
    auth_key = str(config.auth_key or "").strip()
    if auth_key and token == auth_key:
        return {"id": "admin", "name": "管理员", "role": "admin"}
    return None


def require_identity(authorization: str | None) -> dict[str, object]:
    token = extract_bearer_token(authorization)
    identity = _legacy_admin_identity(token) or auth_service.authenticate(token)
    if identity is None:
        raise HTTPException(status_code=401, detail={"error": "密钥无效或已失效，请重新登录"})
    return identity


def require_auth_key(authorization: str | None) -> None:
    require_identity(authorization)


def require_admin(authorization: str | None) -> dict[str, object]:
    identity = require_identity(authorization)
    if identity.get("role") != "admin":
        raise HTTPException(status_code=403, detail={"error": "需要管理员权限才能执行这个操作"})
    return identity


def require_channel_access(identity: dict, model: str) -> None:
    """密钥渠道白名单校验。admin / 白名单缺省(=全部) 直通；否则模型渠道须在 allowed_channels 内。"""
    if identity.get("role") == "admin":
        return
    allowed = identity.get("allowed_channels")
    if not allowed:
        return
    cid = channel_for_model(model)
    if cid in allowed:
        return
    entry = get_channel(cid)
    channel_name = entry.name if entry is not None else cid
    raise HTTPException(
        status_code=403,
        detail={"error": f"当前密钥无权使用「{channel_name}」渠道"},
    )


def resolve_image_base_url(request: Request) -> str:
    return config.base_url or f"{request.url.scheme}://{request.headers.get('host', request.url.netloc)}"


def raise_image_quota_error(exc: Exception) -> None:
    message = str(exc)
    status_code = int(getattr(exc, "status_code", 0) or 0)
    code = str(getattr(exc, "code", "") or getattr(exc, "kind", "") or "").strip()
    if status_code:
        raise HTTPException(status_code=status_code, detail={"error": code or message}) from exc
    lower = message.lower()
    if "image_account_selection:quota_exhausted" in lower or "insufficient_quota" in lower:
        raise HTTPException(status_code=429, detail={"error": "insufficient_quota"}) from exc
    if "image_account_selection:" in lower or "no available image quota" in lower:
        raise HTTPException(status_code=503, detail={"error": message}) from exc
    raise HTTPException(status_code=502, detail={"error": message}) from exc


def sanitize_cpa_pool(pool: dict | None) -> dict | None:
    if not isinstance(pool, dict):
        return None
    return {key: value for key, value in pool.items() if key != "secret_key"}


def sanitize_cpa_pools(pools: list[dict]) -> list[dict]:
    return [sanitized for pool in pools if (sanitized := sanitize_cpa_pool(pool)) is not None]


def sanitize_sub2api_server(server: dict | None) -> dict | None:
    if not isinstance(server, dict):
        return None
    sanitized = {key: value for key, value in server.items() if key not in {"password", "api_key"}}
    sanitized["has_api_key"] = bool(str(server.get("api_key") or "").strip())
    return sanitized


def sanitize_sub2api_servers(servers: list[dict]) -> list[dict]:
    return [sanitized for server in servers if (sanitized := sanitize_sub2api_server(server)) is not None]


def _account_watcher_refresh_tokens(
        limited_tokens: list[str],
        expiring_tokens: list[str],
) -> list[str]:
    """Accounts that really need periodic upstream refresh.

    Normal healthy accounts are verified when they are selected for work.  Polling
    every normal account on every watcher tick creates a large amount of
    upstream traffic under load, without improving image dispatch.
    """
    return list(dict.fromkeys([*limited_tokens, *expiring_tokens]))


def _watcher_channel_interval_seconds(channel_id: str) -> int:
    """渠道探活间隔（秒），读 config.channel_probe_interval_minutes。"""
    minutes = max(1, int(config.channel_probe_interval_minutes(channel_id)))
    return minutes * 60


def _watcher_tick_seconds(channel_ids: list[str] | None = None) -> int:
    """单调度器 tick = 各渠道 probe 间隔最小值，保底 60s。"""
    ids = [str(cid).strip().lower() for cid in (channel_ids or []) if str(cid or "").strip()]
    if not ids:
        try:
            from services.channels.registry import list_channel_entries

            ids = [entry.id for entry in list_channel_entries()]
        except Exception:
            ids = []
    if not ids:
        ids = ["chatgpt", "vivify", "firefly"]
    return max(
        _MIN_WATCHER_TICK_SECONDS,
        min(_watcher_channel_interval_seconds(cid) for cid in ids),
    )


def _is_channel_probe_due(
        channel_id: str,
        *,
        now: float,
        last_run: dict[str, float],
) -> bool:
    """该渠道距上次探活是否已到 probe_interval。从未跑过视为到点。"""
    last = last_run.get(channel_id)
    if last is None:
        return True
    return (now - float(last)) >= _watcher_channel_interval_seconds(channel_id)


def _partition_tokens_by_channel_due(
        tokens: list[str],
        *,
        resolve_channel: Callable[[str], str],
        now: float,
        last_run: dict[str, float],
) -> tuple[list[str], dict[str, int], list[str]]:
    """按渠道间隔过滤本轮应探 token。

    返回 (due_tokens, due_counts_by_channel, skipped_channel_ids)。
    """
    by_channel: dict[str, list[str]] = {}
    for token in tokens:
        text = str(token or "").strip()
        if not text:
            continue
        cid = str(resolve_channel(text) or "chatgpt").strip().lower() or "chatgpt"
        by_channel.setdefault(cid, []).append(text)

    due_tokens: list[str] = []
    due_counts: dict[str, int] = {}
    skipped: list[str] = []
    for cid, chan_tokens in by_channel.items():
        if _is_channel_probe_due(cid, now=now, last_run=last_run):
            due_tokens.extend(chan_tokens)
            due_counts[cid] = len(chan_tokens)
        else:
            skipped.append(cid)
    return due_tokens, due_counts, skipped


def _resolve_token_channel_id(token: str) -> str:
    account: dict[str, Any] | None = account_service.get_account(token)
    return channel_id_of_account(account)


def start_limited_account_watcher(stop_event: Event) -> Thread:
    def worker() -> None:
        while not stop_event.is_set():
            try:
                limited_tokens = account_service.list_limited_tokens()
                normal_tokens = account_service.list_normal_tokens()
                expiring_tokens = account_service.list_expiring_access_tokens()
                keepalive_tokens = account_service.list_refresh_token_keepalive_tokens()
                expiring_token_set = set(expiring_tokens)
                # keepalive 是 ChatGPT 专属机制，不受渠道探活节流影响
                keepalive_tokens = [token for token in keepalive_tokens if token not in expiring_token_set]

                now = time.time()
                # 探活节流只作用「限流号的额度恢复巡检」；token 续期（expiring）独立时钟、始终到期即刷，
                # 不绑渠道 probe_interval（否则调大间隔会拖住 OAuth 续期）
                due_tokens, due_counts, skipped = _partition_tokens_by_channel_due(
                    limited_tokens,
                    resolve_channel=_resolve_token_channel_id,
                    now=now,
                    last_run=_account_watcher_channel_last_run,
                )
                if due_tokens:
                    account_service.refresh_accounts(due_tokens)
                    # 探活成功返回后才推进 last_run：本轮失败（网络/上游挂）不算已探，下轮重试
                    for cid in due_counts:
                        _account_watcher_channel_last_run[cid] = now

                if due_tokens or skipped:
                    probe_parts = [f"{cid}探{count}个" for cid, count in due_counts.items()]
                    skip_part = f"跳过{'/'.join(skipped)}" if skipped else ""
                    detail = "，".join([*probe_parts, skip_part] if skip_part else probe_parts)
                    print(
                        f"[account-watcher] 渠道节流: {detail} "
                        f"(候选 limited={len(limited_tokens)} expiring={len(expiring_tokens)} "
                        f"normal跳过={len(normal_tokens)})"
                    )
                if expiring_tokens:
                    account_service.refresh_accounts(list(expiring_token_set))
                if keepalive_tokens:
                    print(f"[account-watcher] keepalive {len(keepalive_tokens)} refresh tokens")
                    result = account_service.keepalive_refresh_tokens(keepalive_tokens)
                    if result.get("errors"):
                        print(f"[account-watcher] keepalive errors: {result['errors']}")
            except Exception as exc:
                print(f"[account-watcher] fail {exc}")
            # 每轮重算 tick：取各渠道间隔最小值，保底 60s
            stop_event.wait(_watcher_tick_seconds())

    thread = Thread(target=worker, name="account-watcher", daemon=True)
    thread.start()
    return thread


def resolve_web_asset(requested_path: str) -> Path | None:
    if not WEB_DIST_DIR.exists():
        return None
    clean_path = requested_path.strip("/")
    base_dir = WEB_DIST_DIR.resolve()
    candidates = [base_dir / "index.html"] if not clean_path else [
        base_dir / Path(clean_path),
        base_dir / clean_path / "index.html",
        base_dir / f"{clean_path}.html",
    ]
    for candidate in candidates:
        try:
            candidate.resolve().relative_to(base_dir)
        except ValueError:
            continue
        if candidate.is_file():
            return candidate
    return None
