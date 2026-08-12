from __future__ import annotations

import json
import re
import threading
import time
import uuid
from concurrent.futures import FIRST_COMPLETED, ThreadPoolExecutor, wait
from datetime import datetime, time as dt_time, timedelta, timezone
from pathlib import Path

from services.account_service import account_service
from services.config import DATA_DIR
from services.json_file import read_json_object, write_json_file
from services.register import mail_provider, openai_register
from services.register.registry import get_register_channel, list_registerable_channels
from services.register.runtime import SharedRegisterRuntime, set_default_runtime
from utils.timezone import BEIJING_TZ, beijing_now


REGISTER_FILE = DATA_DIR / "register.json"


def _serialize_outlook_pool(credentials: list[dict]) -> str:
    return "\n".join(
        f'{c["email"]}----{c.get("password", "")}----{c["client_id"]}----{c["refresh_token"]}' for c in credentials
    )


def _merge_outlook_pool(old_text: str, new_text: str) -> str:
    """合并已存邮箱池与新导入文本，按邮箱去重，新导入的同名邮箱覆盖旧凭据。"""
    merged: dict[str, dict] = {}
    for credential in mail_provider.parse_outlook_credentials(old_text or ""):
        merged[credential["email"].strip().lower()] = credential
    for credential in mail_provider.parse_outlook_credentials(new_text or ""):
        merged[credential["email"].strip().lower()] = credential
    return _serialize_outlook_pool(list(merged.values()))


def _outlook_credential_changed(old: dict | None, new: dict) -> bool:
    if not old:
        return False
    for key in ("password", "client_id", "refresh_token"):
        if str(old.get(key) or "") != str(new.get(key) or ""):
            return True
    return False


def _safe_bool(value: object, fallback: bool = False) -> bool:
    if isinstance(value, bool):
        return value
    text = str(value).strip().lower()
    if text in {"1", "true", "yes", "on"}:
        return True
    if text in {"0", "false", "no", "off"}:
        return False
    return fallback


def _clamp_int(value: object, *, fallback: int, lower: int, upper: int) -> int:
    try:
        parsed = int(str(value)) if value not in (None, "") else fallback
    except (TypeError, ValueError):
        parsed = fallback
    return min(max(parsed, lower), upper)


def _now() -> str:
    return datetime.now(timezone.utc).isoformat()


def _provider_id(provider: dict) -> str:
    return str(provider.get("id") or provider.get("provider_id") or "").strip()


def _ensure_provider_id(provider: dict) -> str:
    provider_id = _provider_id(provider)
    if provider_id:
        provider["id"] = provider_id
        provider.pop("provider_id", None)
        return provider_id
    provider_id = f"provider-{uuid.uuid4().hex[:12]}"
    provider["id"] = provider_id
    return provider_id


# ---------------------------------------------------------------------------
# 定时抢注：时段解析与判定（跨天 = start > end，start == end 非法）
# ---------------------------------------------------------------------------

_HHMM_RE = re.compile(r"^([01]?\d|2[0-3]):([0-5]\d)$")

SCHEDULE_DEFAULTS = {
    "enabled": False,
    "windows": [],
    "threads": 10,
    "preempt_minutes": 5,
    "drain_timeout_minutes": 15,
}


def _parse_hhmm(value: object) -> dt_time | None:
    match = _HHMM_RE.match(str(value or "").strip())
    if not match:
        return None
    return dt_time(hour=int(match.group(1)), minute=int(match.group(2)))


def _normalize_window(raw: dict) -> dict | None:
    """规范化单个时段；start==end 视为非法返回 None。start>end 表示跨天。"""
    if not isinstance(raw, dict):
        return None
    start = _parse_hhmm(raw.get("start"))
    end = _parse_hhmm(raw.get("end"))
    if start is None or end is None or start == end:
        return None
    return {"start": f"{start.hour:02d}:{start.minute:02d}", "end": f"{end.hour:02d}:{end.minute:02d}"}


def _normalize_schedule(raw: object) -> dict:
    source = raw if isinstance(raw, dict) else {}
    windows: list[dict] = []
    if isinstance(source.get("windows"), list):
        for item in source["windows"]:
            window = _normalize_window(item)
            if window:
                windows.append(window)
    return {
        "enabled": _safe_bool(source.get("enabled"), False),
        "windows": windows,
        "threads": _clamp_int(source.get("threads"), fallback=SCHEDULE_DEFAULTS["threads"], lower=1, upper=200),
        "preempt_minutes": _clamp_int(source.get("preempt_minutes"), fallback=SCHEDULE_DEFAULTS["preempt_minutes"], lower=0, upper=60),
        "drain_timeout_minutes": _clamp_int(source.get("drain_timeout_minutes"), fallback=SCHEDULE_DEFAULTS["drain_timeout_minutes"], lower=0, upper=360),
    }


def _window_bounds(day, start: dt_time, end: dt_time, tz=BEIJING_TZ) -> tuple[datetime, datetime]:
    """返回某天在某 tz 下的时段起止（跨天 end 落在次日）。"""
    start_dt = datetime.combine(day, start, tzinfo=tz)
    end_dt = datetime.combine(day, end, tzinfo=tz)
    if end_dt <= start_dt:
        end_dt += timedelta(days=1)
    return start_dt, end_dt


def _active_schedule_window(now: datetime, windows: list[dict]) -> dict | None:
    """now 是否落在任一时段内（含跨天：同时检查「今天开始」与「昨天开始跨到今天」）。

    返回 {"start", "end", "start_dt", "end_dt"}，未命中返回 None。
    """
    now = now.astimezone(BEIJING_TZ)
    today = now.date()
    for window in windows:
        start = _parse_hhmm(window.get("start"))
        end = _parse_hhmm(window.get("end"))
        if start is None or end is None or start == end:
            continue
        # 今天开始的时段（start<end 当天；start>end 跨到明天）
        s_today, e_today = _window_bounds(today, start, end)
        if s_today <= now < e_today:
            return {"start": window["start"], "end": window["end"], "start_dt": s_today, "end_dt": e_today}
        # 昨天开始跨到今天的时段（仅当 start>end）
        s_yesterday = s_today - timedelta(days=1)
        e_yesterday = e_today - timedelta(days=1)
        if start > end and s_yesterday <= now < e_yesterday:
            return {"start": window["start"], "end": window["end"], "start_dt": s_yesterday, "end_dt": e_yesterday}
    return None


def _next_schedule_window(now: datetime, windows: list[dict]) -> dict | None:
    """最近的下一时段（未来 8 天内），含正在进行的时段。"""
    now = now.astimezone(BEIJING_TZ)
    best: dict | None = None
    for offset in range(-1, 9):
        day = now.date() + timedelta(days=offset)
        for window in windows:
            start = _parse_hhmm(window.get("start"))
            end = _parse_hhmm(window.get("end"))
            if start is None or end is None or start == end:
                continue
            start_dt, end_dt = _window_bounds(day, start, end)
            if end_dt <= now:
                continue
            if start_dt <= now:
                return {"start": window["start"], "end": window["end"], "start_dt": start_dt, "end_dt": end_dt}
            if best is None or start_dt < best["start_dt"]:
                best = {"start": window["start"], "end": window["end"], "start_dt": start_dt, "end_dt": end_dt}
    return best


def _format_schedule_hint(info: dict | None) -> dict | None:
    if not info:
        return None
    return {
        "start": info["start"],
        "end": info["end"],
        "start_dt": info["start_dt"].isoformat(),
        "end_dt": info["end_dt"].isoformat(),
    }


def _known_register_channel_ids() -> set[str]:
    """已登记的注册机渠道 id；bootstrap 失败时回落静态白名单。"""
    try:
        ids = {entry.id for entry in list_registerable_channels()}
        if ids:
            return ids
    except Exception:
        pass
    return {"chatgpt", "vivify"}


def _resolve_channel_id(channel_id: object) -> str:
    """规范化渠道 id；未知/空回落 chatgpt。"""
    cid = str(channel_id or "chatgpt").strip().lower() or "chatgpt"
    if cid not in _known_register_channel_ids():
        return "chatgpt"
    return cid


# ---------------------------------------------------------------------------
# 配置 schema v2：shared（共享）+ channels（按渠道独立）
# ---------------------------------------------------------------------------

def _default_stats(threads: int = 1) -> dict:
    return {
        "success": 0,
        "fail": 0,
        "done": 0,
        "running": 0,
        "threads": max(1, int(threads or 1)),
        "elapsed_seconds": 0,
        "avg_seconds": 0,
        "success_rate": 0,
        "current_quota": 0,
        "current_available": 0,
    }


def _default_channel_config() -> dict:
    """单渠道默认配置段（enabled/mode/total/threads/schedule/stats）。"""
    return {
        "enabled": False,
        "mode": "total",
        "total": 1,
        "threads": 1,
        "target_quota": 100,
        "target_available": 10,
        "check_interval": 5,
        "schedule": _normalize_schedule({}),
        "stats": _default_stats(1),
        "logs": [],
    }


def _default_shared_config() -> dict:
    """共享段默认（mail/proxy/proxy_pool），取自 openai_register.config。"""
    base = openai_register.config
    return {
        "mail": dict(base.get("mail") or {}),
        "proxy": str(base.get("proxy") or "").strip(),
        "proxy_pool": list(base.get("proxy_pool") or []),
    }


def _normalize_channel_config(raw: object) -> dict:
    """规范化单个渠道段。"""
    source = raw if isinstance(raw, dict) else {}
    cfg = _default_channel_config()
    for key in ("enabled", "mode", "total", "threads", "target_quota", "target_available", "check_interval"):
        if key in source:
            cfg[key] = source[key]
    cfg["enabled"] = bool(cfg.get("enabled"))
    cfg["total"] = max(1, int(cfg.get("total") or 1))
    cfg["threads"] = max(1, int(cfg.get("threads") or 1))
    cfg["mode"] = str(cfg.get("mode") or "total").strip() if str(cfg.get("mode") or "total").strip() in {"total", "quota", "available"} else "total"
    cfg["target_quota"] = max(1, int(cfg.get("target_quota") or 1))
    cfg["target_available"] = max(1, int(cfg.get("target_available") or 1))
    cfg["check_interval"] = max(1, int(cfg.get("check_interval") or 5))
    cfg["schedule"] = _normalize_schedule(source.get("schedule"))
    stats = _default_stats(cfg["threads"])
    raw_stats = source.get("stats")
    if isinstance(raw_stats, dict):
        stats.update(raw_stats)
    stats["threads"] = cfg["threads"]
    cfg["stats"] = stats
    raw_logs = source.get("logs")
    cfg["logs"] = list(raw_logs) if isinstance(raw_logs, list) else []
    return cfg


def _normalize_shared_config(raw: object) -> dict:
    """规范化共享段（mail/proxy/proxy_pool）。"""
    source = raw if isinstance(raw, dict) else {}
    default = _default_shared_config()
    proxy = str(source.get("proxy") or "").strip()
    raw_pool = source.get("proxy_pool")
    proxy_pool = [str(i).strip() for i in raw_pool if str(i or "").strip()] if isinstance(raw_pool, list) else []
    if proxy and not proxy_pool:
        proxy_pool = [proxy]
    merged_mail = dict(default["mail"])
    mail = source.get("mail")
    if isinstance(mail, dict):
        merged_mail.update(mail)
    merged_mail["api_use_register_proxy"] = _safe_bool(merged_mail.get("api_use_register_proxy"), True)
    merged_mail.pop("proxy", None)
    return {"mail": merged_mail, "proxy": proxy, "proxy_pool": proxy_pool}


def _normalize_v2(raw: dict) -> dict:
    """规范化为 schema v2：{version, shared, channels}。兼容 v1 扁平数据自动迁移。"""
    source = raw if isinstance(raw, dict) else {}

    # 共享段：优先取 source.shared；v1 则从顶层 mail/proxy/proxy_pool 迁移
    shared_raw = source.get("shared") if isinstance(source.get("shared"), dict) else None
    if shared_raw is None:
        shared_raw = {
            "mail": source.get("mail"),
            "proxy": source.get("proxy"),
            "proxy_pool": source.get("proxy_pool"),
        }
    shared = _normalize_shared_config(shared_raw)

    # 渠道段
    channels: dict[str, dict] = {}
    channels_raw = source.get("channels") if isinstance(source.get("channels"), dict) else None
    if channels_raw is None:
        # v1 迁移：扁平配置全归 chatgpt（历史数据全是 chatgpt 产出）
        channels["chatgpt"] = _normalize_channel_config(source)
        channels["vivify"] = _default_channel_config()
    else:
        for cid, cconf in channels_raw.items():
            channels[_resolve_channel_id(cid)] = _normalize_channel_config(cconf)
        # 保证已登记渠道都有段
        for cid in _known_register_channel_ids():
            if cid not in channels:
                channels[cid] = _default_channel_config()

    return {"version": 2, "shared": shared, "channels": channels}



class ChannelRegisterTask:
    """单渠道注册任务：独立 runner/scheduler/stats/logs/runtime，多渠道并行互不干扰。"""

    def __init__(self, channel_id: str, owner: "RegisterService") -> None:
        self.channel_id = channel_id
        self._owner = owner  # 编排器（共享段读 + 落盘回调）
        self._lock = threading.RLock()
        self._runner: threading.Thread | None = None
        self._scheduler: threading.Thread | None = None
        self._stop_event = threading.Event()
        self._wake_event = threading.Event()
        self._user_stop = threading.Event()
        self._schedule_active = threading.Event()
        self._drain_event = threading.Event()
        self._phase = "idle"  # idle|daily_running|preempt_drain|schedule_running|post_drain
        self._current_kind: str | None = None  # "daily" | "schedule"
        self._restore_daily_after = False
        # 本渠道 runtime：log 走编排器按渠道分流
        self._runtime = SharedRegisterRuntime(channel_id, log_sink=self._append_log)

    # ---- 配置访问（经编排器读写本渠道段 / 共享段）----

    @property
    def cfg(self) -> dict:
        return self._owner._channel_config(self.channel_id)

    @property
    def shared(self) -> dict:
        return self._owner._shared_config()

    @property
    def runtime(self) -> SharedRegisterRuntime:
        return self._runtime

    def _append_log(self, text: str, color: str = "") -> None:
        with self._lock:
            logs = self.cfg.setdefault("logs", [])
            logs.append({"time": _now(), "text": str(text), "level": str(color or "info")})
            del logs[:-300]

    def _worker(self):
        """取本渠道 worker；bootstrap 失败必须显式失败，禁止跨渠道回落。"""
        entry = get_register_channel(self.channel_id)
        if entry is None:
            raise RuntimeError(
                f"注册渠道 '{self.channel_id}' 未登记或 bootstrap 失败，无法启动注册任务"
            )
        if entry.id != self.channel_id:
            raise RuntimeError(
                f"注册渠道不匹配：期望 '{self.channel_id}'，实际 '{entry.id}'"
            )
        return entry.worker

    def _pool_metrics(self, *, refresh_stale: bool = False, target_quota: int | None = None, target_available: int | None = None) -> dict:
        entry = get_register_channel(self.channel_id)
        source_types = entry.source_types if entry is not None else None
        return account_service.evaluate_account_pool(
            refresh_stale=refresh_stale,
            target_quota=target_quota,
            target_available=target_available,
            source_types=source_types,
        )

    # ---- 运行参数同步（写本渠道 runtime 单份）----

    def _sync_run_params(self, kind: str) -> None:
        if kind == "schedule":
            schedule = self.cfg.get("schedule") or {}
            threads = _clamp_int(schedule.get("threads"), fallback=10, lower=1, upper=200)
        else:
            threads = _clamp_int(self.cfg.get("threads"), fallback=3, lower=1, upper=200)
        shared = self.shared
        payload = {
            "mail": shared.get("mail"),
            "proxy": shared.get("proxy"),
            "proxy_pool": shared.get("proxy_pool"),
            "total": self.cfg.get("total"),
            "threads": threads,
            "mail_purpose": "schedule" if kind == "schedule" else "daily",
            "channel": self.channel_id,
        }
        self._runtime.apply_run_params(payload)
        self._runtime.config["channel"] = self.channel_id

    def _reset_run_state(self, threads: int) -> None:
        with self._lock:
            self.cfg["logs"] = []
            metrics = self._pool_metrics()
            self.cfg["stats"] = {
                "job_id": uuid.uuid4().hex, "success": 0, "fail": 0, "done": 0, "running": 0,
                "threads": threads, **metrics, "started_at": _now(), "updated_at": _now(),
            }
            self._runtime.reset_stats(start=True)
        self._owner._save()

    def _set_phase(self, phase: str, kind: str | None = None) -> None:
        """只改内存状态，不落盘；调用方在锁外统一 _save。"""
        with self._lock:
            self._phase = phase
            if kind is not None:
                self._current_kind = kind
            elif phase == "idle":
                self._current_kind = None
            self.cfg["stats"]["updated_at"] = _now()

    # ---- 启动 / 停止 ----

    def start(self) -> None:
        need_start = False
        with self._lock:
            self._user_stop.clear()
            self.cfg["enabled"] = True
            if self._runner and self._runner.is_alive():
                pass  # 已运行，只需 wake
            else:
                need_start = True
        # 锁外落盘 + 启动线程，避免 task→service 锁顺序
        self._owner._save()
        if not need_start:
            self._wake_event.set()
            return
        self._runner = threading.Thread(target=self._orchestrate, daemon=True, name=f"register-{self.channel_id}")
        self._runner.start()
        self._append_log("注册任务已启动", "yellow")

    def stop(self) -> None:
        with self._lock:
            self._user_stop.set()
            self.cfg["enabled"] = False
            self._restore_daily_after = False
            self.cfg["stats"]["updated_at"] = _now()
        self._owner._save()
        self._append_log("已请求停止注册任务，正在等待当前运行任务结束", "yellow")

    def reset(self) -> None:
        with self._lock:
            self.cfg["logs"] = []
            self.cfg["stats"] = {**_default_stats(self.cfg.get("threads") or 1), **self._pool_metrics(), "updated_at": _now()}
            self._runtime.reset_stats(start=False)
        self._owner._save()

    # ---- 状态快照（供编排器 get）----

    def snapshot(self) -> dict:
        with self._lock:
            cfg = self.cfg
            schedule = dict(cfg.get("schedule") or {})
            windows = schedule.get("windows") if isinstance(schedule.get("windows"), list) else []
            schedule["next_window"] = _format_schedule_hint(_next_schedule_window(beijing_now(), windows)) if windows else None
            return json.loads(json.dumps({
                **cfg,
                "schedule": schedule,
                "phase": self._phase,
                "run_kind": self._current_kind,
                "logs": list(cfg.get("logs") or [])[-300:],
            }, ensure_ascii=False))

    # ---- 目标判定 / 统计 ----

    def _target_reached(self, submitted: int) -> bool:
        cfg = self.cfg
        mode = str(cfg.get("mode") or "total")
        if mode == "quota":
            target_quota = max(1, int(cfg.get("target_quota") or 1))
            metrics = self._pool_metrics(refresh_stale=True, target_quota=target_quota)
            self._bump(**metrics)
            reached = metrics["current_quota"] >= target_quota
            self._append_log(f"检查号池：当前正常账号={metrics['current_available']}，当前剩余额度={metrics['current_quota']}，目标额度={target_quota}，{'跳过注册' if reached else '继续注册'}", "yellow")
            return reached
        if mode == "available":
            target_available = max(1, int(cfg.get("target_available") or 1))
            metrics = self._pool_metrics(refresh_stale=True, target_available=target_available)
            self._bump(**metrics)
            reached = metrics["current_available"] >= target_available
            self._append_log(f"检查号池：当前正常账号={metrics['current_available']}，目标账号={target_available}，当前剩余额度={metrics['current_quota']}，{'跳过注册' if reached else '继续注册'}", "yellow")
            return reached
        return submitted >= int(cfg.get("total") or 1)

    def _bump(self, **updates) -> None:
        with self._lock:
            stats = self.cfg["stats"]
            stats.update(updates)
            started_at = str(stats.get("started_at") or "")
            if started_at:
                try:
                    elapsed = max(0.0, (datetime.now(timezone.utc) - datetime.fromisoformat(started_at)).total_seconds())
                except Exception:
                    elapsed = 0.0
                success = int(stats.get("success") or 0)
                fail = int(stats.get("fail") or 0)
                stats["elapsed_seconds"] = round(elapsed, 1)
                stats["avg_seconds"] = round(elapsed / success, 1) if success else 0
                stats["success_rate"] = round(success * 100 / max(1, success + fail), 1)
            stats["updated_at"] = _now()
        self._owner._save()

    # ---- 单相位运行器 ----

    def _run_batch(self, kind: str) -> dict:
        self._sync_run_params(kind)
        threads = int(self._runtime.threads or self.cfg.get("threads") or 1)
        self._reset_run_state(threads)
        submitted, done, success, fail = 0, 0, 0, 0
        with ThreadPoolExecutor(max_workers=threads) as executor:
            futures = set()
            while True:
                enabled = bool(self.cfg.get("enabled"))
                if kind == "schedule":
                    allow_dispatch = (
                        self._schedule_active.is_set()
                        and not self._user_stop.is_set()
                        and not self._drain_event.is_set()
                    )
                else:
                    allow_dispatch = (
                        enabled
                        and not self._user_stop.is_set()
                        and not self._drain_event.is_set()
                        and not self._schedule_active.is_set()
                    )
                worker_fn = self._worker()
                while allow_dispatch and not self._target_reached(submitted) and len(futures) < threads:
                    submitted += 1
                    futures.add(executor.submit(worker_fn, submitted, self._runtime))
                self._bump(running=len(futures), done=done, success=success, fail=fail, phase=self._phase, run_kind=kind)
                if not futures:
                    if self._drain_event.is_set() or self._user_stop.is_set():
                        break
                    if kind == "schedule" and not self._schedule_active.is_set():
                        break
                    if kind == "daily" and (not enabled or str(self.cfg.get("mode") or "total") == "total"):
                        break
                    if kind == "daily" and self._schedule_active.is_set():
                        break
                    time.sleep(max(1, int(self.cfg.get("check_interval") or 5)))
                    continue
                finished, futures = wait(futures, timeout=1.0, return_when=FIRST_COMPLETED)
                for future in finished:
                    done += 1
                    try:
                        result = future.result()
                        success += 1 if result.get("ok") else 0
                        fail += 0 if result.get("ok") else 1
                    except Exception:
                        fail += 1
        self._bump(running=0, done=done, success=success, fail=fail, finished_at=_now(), phase=self._phase, run_kind=kind)
        return {"success": success, "fail": fail, "done": done}

    # ---- 相位编排器 ----

    def _orchestrate(self) -> None:
        while not self._user_stop.is_set():
            schedule_cfg = self.cfg.get("schedule") or {}
            windows = schedule_cfg.get("windows") if isinstance(schedule_cfg.get("windows"), list) else []
            now = beijing_now()
            active = _active_schedule_window(now, windows) if (schedule_cfg.get("enabled") and windows) else None

            if active:
                self._schedule_active.set()
                self._drain_event.clear()
                self._set_phase("schedule_running", "schedule")
                self._append_log(f"[{self.channel_id}] 进入定时抢注时段 {active['start']}-{active['end']}（Asia/Shanghai），线程={schedule_cfg.get('threads')}", "yellow")
                result = self._run_batch("schedule")
                self._schedule_active.clear()
                self._append_log(f"[{self.channel_id}] 定时抢注结束，成功{result['success']}，失败{result['fail']}", "yellow")
                if self._user_stop.is_set():
                    break
                self._post_drain(schedule_cfg)
                if self._user_stop.is_set():
                    break
                if self._restore_daily_after and self.cfg.get("enabled"):
                    self._append_log(f"[{self.channel_id}] 恢复日常注册", "yellow")
                    continue
                break

            self._schedule_active.clear()
            self._drain_event.clear()
            if not self.cfg.get("enabled"):
                break
            self._set_phase("daily_running", "daily")
            self._append_log(f"[{self.channel_id}] 日常注册运行中，模式={self.cfg['mode']}，线程数={self.cfg['threads']}", "yellow")
            result = self._run_batch("daily")
            if self._user_stop.is_set():
                break
            if self._schedule_active.is_set():
                self._restore_daily_after = bool(self.cfg.get("enabled"))
                self._preempt_drain(schedule_cfg)
                continue
            self._append_log(f"[{self.channel_id}] 日常注册结束，成功{result['success']}，失败{result['fail']}", "yellow")
            break

        with self._lock:
            self._schedule_active.clear()
            self._drain_event.clear()
            if not self._restore_daily_after or self._user_stop.is_set():
                self.cfg["enabled"] = False
            self._set_phase("idle", None)
        self._owner._save()

    def _preempt_drain(self, schedule_cfg: dict) -> None:
        self._set_phase("preempt_drain")
        self._drain_event.set()
        timeout = _clamp_int(schedule_cfg.get("drain_timeout_minutes"), fallback=15, lower=0, upper=360) * 60
        deadline = time.monotonic() + timeout
        self._append_log(f"[{self.channel_id}] 定时抢注即将开始，停止派发日常任务，等待在途归零（最长{timeout // 60}分钟）", "yellow")
        while not self._user_stop.is_set():
            running = int(self.cfg["stats"].get("running") or 0)
            if running <= 0 or time.monotonic() >= deadline:
                break
            time.sleep(0.5)
        self._drain_event.clear()

    def _post_drain(self, schedule_cfg: dict) -> None:
        self._set_phase("post_drain", "schedule")
        self._drain_event.set()
        timeout = _clamp_int(schedule_cfg.get("drain_timeout_minutes"), fallback=15, lower=0, upper=360) * 60
        deadline = time.monotonic() + timeout
        self._append_log(f"[{self.channel_id}] 定时抢注时段结束，等待在途任务归零（最长{timeout // 60}分钟）", "yellow")
        while not self._user_stop.is_set():
            running = int(self.cfg["stats"].get("running") or 0)
            if running <= 0 or time.monotonic() >= deadline:
                break
            time.sleep(0.5)
        self._drain_event.clear()

    # ---- 常驻调度器 ----

    def ensure_scheduler(self) -> None:
        schedule_cfg = self.cfg.get("schedule") or {}
        if schedule_cfg.get("enabled") and schedule_cfg.get("windows"):
            if not (self._scheduler and self._scheduler.is_alive()):
                self._stop_event.clear()
                self._scheduler = threading.Thread(target=self._scheduler_loop, daemon=True, name=f"register-scheduler-{self.channel_id}")
                self._scheduler.start()

    def _scheduler_loop(self) -> None:
        while not self._stop_event.is_set():
            schedule_cfg = self.cfg.get("schedule") or {}
            windows = schedule_cfg.get("windows") if isinstance(schedule_cfg.get("windows"), list) else []
            if not (schedule_cfg.get("enabled") and windows):
                time.sleep(1.0)
                continue
            now = beijing_now()
            active = _active_schedule_window(now, windows)
            if active:
                if self._phase != "schedule_running" and not self._user_stop.is_set():
                    self._schedule_active.set()
                    self._wake_event.set()
                    if not (self._runner and self._runner.is_alive()) and self.cfg.get("enabled"):
                        self._runner = threading.Thread(target=self._orchestrate, daemon=True, name=f"register-{self.channel_id}")
                        self._runner.start()
                time.sleep(1.0)
                continue
            nxt = _next_schedule_window(now, windows)
            if nxt and self._phase == "daily_running":
                preempt = _clamp_int(schedule_cfg.get("preempt_minutes"), fallback=5, lower=0, upper=60)
                seconds_to_start = (nxt["start_dt"] - now).total_seconds()
                if 0 < seconds_to_start <= preempt * 60:
                    self._append_log(f"[{self.channel_id}] 距离定时抢注 {nxt['start']} 还有 {int(seconds_to_start)} 秒，提前收束日常派发", "yellow")
                    self._schedule_active.set()
            self._wake_event.wait(timeout=1.0)
            self._wake_event.clear()


class RegisterService:
    """多渠道注册编排器：管理多个 ChannelRegisterTask，共享 mail/proxy/proxy_pool。"""

    def __init__(self, store_file: Path):
        self._store_file = store_file
        self._lock = threading.RLock()
        self._config = self._load()  # {version, shared, channels}
        self._tasks: dict[str, ChannelRegisterTask] = {}
        # 兼容：openai_register 模块级 sink 指向 chatgpt 任务日志（旧读路径）
        for cid in self._config["channels"]:
            self._tasks[cid] = ChannelRegisterTask(cid, self)
        if "chatgpt" in self._tasks:
            set_default_runtime(self._tasks["chatgpt"].runtime)
            openai_register.register_log_sink = self._tasks["chatgpt"]._append_log
        # 恢复：开定时 / 已启用的渠道
        for cid, task in self._tasks.items():
            task.ensure_scheduler()
            if task.cfg.get("enabled"):
                task.start()

    # ---- 配置访问 ----

    def _load(self) -> dict:
        return _normalize_v2(read_json_object(self._store_file, name="register.json"))

    def _save(self) -> None:
        with self._lock:
            write_json_file(self._store_file, self._config)

    def _shared_config(self) -> dict:
        return self._config["shared"]

    def _channel_config(self, channel_id: str) -> dict:
        cid = _resolve_channel_id(channel_id)
        channels = self._config["channels"]
        if cid not in channels:
            channels[cid] = _default_channel_config()
        return channels[cid]

    def _task(self, channel_id: str) -> ChannelRegisterTask:
        cid = _resolve_channel_id(channel_id)
        if cid not in self._tasks:
            self._tasks[cid] = ChannelRegisterTask(cid, self)
        return self._tasks[cid]

    # ---- 对外快照 ----

    def get(self) -> dict:
        """全量快照：{shared, channels: {cid: 快照}, phase: {cid: phase}}。"""
        # 先拿 service lock 复制 shared，再释放后逐 task 取快照（避免 service→task 锁顺序）
        with self._lock:
            shared = json.loads(json.dumps(self._config["shared"], ensure_ascii=False))
            task_ids = list(self._tasks.keys())
        channels: dict[str, dict] = {}
        phase: dict[str, str] = {}
        for cid in task_ids:
            snap = self._tasks[cid].snapshot()
            phase[cid] = snap.get("phase") or "idle"
            channels[cid] = snap
        snapshot = {"version": 2, "shared": shared, "channels": channels, "phase": phase}
        self._redact_outlook_pools(snapshot)
        return snapshot

    def get_legacy(self, channel_id: str = "chatgpt") -> dict:
        """旧前端兼容投影：v2 → 扁平 v1 结构。

        shared.mail/proxy/proxy_pool + 指定渠道的 mode/total/threads/schedule/stats/logs
        合并为单渠道扁平配置，供旧前端直接消费。
        """
        full = self.get()
        shared = full.get("shared") or {}
        channels = full.get("channels") or {}
        cid = _resolve_channel_id(channel_id)
        channel_cfg = channels.get(cid) or {}
        # 扁平合并：shared 的 mail/proxy/proxy_pool + 渠道段的任务字段
        legacy = {
            **{k: v for k, v in shared.items() if k in ("mail", "proxy", "proxy_pool")},
            **{k: v for k, v in channel_cfg.items() if k not in ("logs",)},
            "channel": cid,
            "logs": channel_cfg.get("logs") or [],
        }
        return legacy

    @staticmethod
    def _mask_email(email: str) -> str:
        local, sep, domain = str(email or "").partition("@")
        if not sep:
            return "***"
        masked = (local[:2] + "***" + local[-1:]) if len(local) > 2 else (local[:1] + "***")
        return f"{masked}@{domain}"

    def _redact_outlook_pools(self, snapshot: dict) -> None:
        """抹掉 outlook_token 邮箱池里的密码/refresh_token，仅保留脱敏预览与统计。"""
        shared = snapshot.get("shared")
        mail = shared.get("mail") if isinstance(shared, dict) else None
        if not isinstance(mail, dict):
            return
        providers = mail.get("providers")
        if not isinstance(providers, list):
            return
        for provider in providers:
            if not isinstance(provider, dict) or provider.get("type") != "outlook_token":
                continue
            pool_text = str(provider.get("mailboxes") or "")
            base_credentials = mail_provider.parse_outlook_credentials(pool_text)
            credentials = mail_provider.expand_outlook_aliases(base_credentials, provider)
            provider["mailboxes"] = ""
            provider["mailboxes_count"] = len(credentials)
            provider["mailboxes_base_count"] = len(base_credentials)
            provider["mailboxes_alias_count"] = max(0, len(credentials) - len(base_credentials))
            provider["mailboxes_preview"] = [self._mask_email(c["email"]) for c in credentials]
            provider["mailboxes_stats"] = mail_provider.outlook_token_pool_stats(credentials)
            provider["mailboxes_parse_stats"] = mail_provider.inspect_outlook_credentials(pool_text)

    # ---- 共享段更新 ----

    def _merge_outlook_pools(self, mail: dict) -> None:
        """outlook_token provider：把前端新导入的 mailboxes 与已存池按邮箱合并去重。"""
        if not isinstance(mail, dict) or not isinstance(mail.get("providers"), list):
            return
        current_mail = self._config["shared"].get("mail")
        old_providers = current_mail.get("providers") if isinstance(current_mail, dict) and isinstance(current_mail.get("providers"), list) else []
        old_outlook_by_id = {
            _provider_id(p): p for p in old_providers
            if isinstance(p, dict) and p.get("type") == "outlook_token" and _provider_id(p)
        }
        old_outlook_by_order = [
            p for p in old_providers if isinstance(p, dict) and p.get("type") == "outlook_token"
        ]
        outlook_index = 0
        for index, provider in enumerate(mail["providers"]):
            if not isinstance(provider, dict):
                continue
            _ensure_provider_id(provider)
            if provider.get("type") != "outlook_token":
                continue
            provider_id = _provider_id(provider)
            old = old_outlook_by_id.get(provider_id) or {}
            if not old and index < len(old_providers) and isinstance(old_providers[index], dict) and old_providers[index].get("type") == "outlook_token":
                old = old_providers[index]
            if not old and outlook_index < len(old_outlook_by_order):
                old = old_outlook_by_order[outlook_index]
            outlook_index += 1
            old_text = str(old.get("mailboxes") or "") if old.get("type") == "outlook_token" else ""
            new_text = str(provider.get("mailboxes") or "")
            old_credentials = {c["email"].strip().lower(): c for c in mail_provider.parse_outlook_credentials(old_text or "")}
            new_credentials = mail_provider.parse_outlook_credentials(new_text or "")
            if new_text.strip():
                provider["mailboxes"] = _merge_outlook_pool(old_text, new_text)
                refreshed = [c for c in new_credentials if _outlook_credential_changed(old_credentials.get(c["email"].strip().lower()), c)]
                if refreshed:
                    addresses = [item["email"] for c in refreshed for item in mail_provider.expand_outlook_aliases([c], provider)]
                    mail_provider.clear_outlook_token_states(addresses, states=mail_provider.OUTLOOK_REFRESHED_CREDENTIAL_RESET_STATES)
            elif old_text:
                provider["mailboxes"] = _merge_outlook_pool(old_text, "")
            else:
                provider["mailboxes"] = ""
            for key in ("mailboxes_count", "mailboxes_base_count", "mailboxes_alias_count", "mailboxes_preview", "mailboxes_stats", "mailboxes_parse_stats"):
                provider.pop(key, None)

    def update_shared(self, payload: dict) -> dict:
        """更新共享段（mail/proxy/proxy_pool）。payload 可含 mail/proxy/proxy_pool。"""
        with self._lock:
            if isinstance(payload.get("mail"), dict):
                self._merge_outlook_pools(payload["mail"])
            merged = _normalize_shared_config({**self._config["shared"], **payload})
            self._config["shared"] = merged
            # 同步 openai_register.config 兼容旧读路径 / _default_shared_config
            openai_register.config.update({
                "mail": merged["mail"], "proxy": merged["proxy"], "proxy_pool": merged["proxy_pool"],
            })
            self._save()
        return self.get()

    def update_channel(self, channel_id: str, payload: dict) -> dict:
        """更新指定渠道段（enabled/mode/total/threads/target_*/check_interval/schedule）。"""
        cid = _resolve_channel_id(channel_id)
        with self._lock:
            current = self._channel_config(cid)
            merged = _normalize_channel_config({**current, **payload})
            # 保留运行期 logs/stats 不被配置更新冲掉
            if "stats" not in payload:
                merged["stats"] = current.get("stats") or merged["stats"]
            if "logs" not in payload:
                merged["logs"] = current.get("logs") or merged["logs"]
            self._config["channels"][cid] = merged
            self._save()
            task = self._task(cid)
            task.ensure_scheduler()
            task._wake_event.set()
        return self.get()

    # ---- 启停（按渠道）----

    def start(self, channel_id: str = "chatgpt") -> dict:
        task = self._task(channel_id)
        task.start()
        return self.get()

    def stop(self, channel_id: str = "chatgpt") -> dict:
        task = self._task(channel_id)
        task.stop()
        return self.get()

    def reset(self, channel_id: str = "chatgpt") -> dict:
        task = self._task(channel_id)
        task.reset()
        return self.get()

    def reset_outlook_pool(self, scope: str = "all") -> dict:
        scope = str(scope or "all").strip().lower()
        if scope == "unused":
            with self._lock:
                removed = self._prune_unused_outlook_pools()
                self._save()
            self._task("chatgpt")._append_log(f"已清空 Outlook 邮箱池未使用邮箱，移除 {removed} 个", "yellow")
            return self.get()
        scope_aliases = {"failed": "retryable", "retryable": "retryable", "invalid": "invalid", "all": "all"}
        scope = scope_aliases.get(scope, "all")
        cleared = mail_provider.reset_outlook_token_pool_state(scope)
        scope_label = {"retryable": "占用/临时失败", "invalid": "异常", "all": "全部"}[scope]
        self._task("chatgpt")._append_log(f"已重置 Outlook 邮箱池状态（范围={scope_label}），清除 {cleared} 条记录", "yellow")
        return self.get()

    def _prune_unused_outlook_pools(self) -> int:
        mail = self._config["shared"].get("mail")
        if not isinstance(mail, dict):
            return 0
        providers = mail.get("providers")
        if not isinstance(providers, list):
            return 0
        total_removed = 0
        for provider in providers:
            if not isinstance(provider, dict) or provider.get("type") != "outlook_token":
                continue
            credentials = mail_provider.parse_outlook_credentials(str(provider.get("mailboxes") or ""))
            kept, removed = mail_provider.prune_outlook_unused_credentials(credentials, provider)
            if removed:
                provider["mailboxes"] = _serialize_outlook_pool(kept)
                total_removed += removed
            for key in ("mailboxes_count", "mailboxes_base_count", "mailboxes_alias_count", "mailboxes_preview", "mailboxes_stats", "mailboxes_parse_stats"):
                provider.pop(key, None)
        return total_removed

    # ---- GPTMail（共享邮箱，与渠道无关）----

    def _mail_config_with_proxy(self) -> dict:
        shared = self._config["shared"]
        mail = json.loads(json.dumps(shared.get("mail") if isinstance(shared.get("mail"), dict) else {}, ensure_ascii=False))
        use_register_proxy = _safe_bool(mail.get("api_use_register_proxy"), True)
        mail["api_use_register_proxy"] = use_register_proxy
        mail["proxy"] = str(shared.get("proxy") or "").strip() if use_register_proxy else ""
        return mail

    def gptmail_status(self, provider: dict | None = None, force: bool = False) -> dict:
        with self._lock:
            mail = self._mail_config_with_proxy()
        return mail_provider.gptmail_status(mail, provider, force=force)

    def refresh_gptmail_public_key(self, provider: dict | None = None, force: bool = True) -> dict:
        with self._lock:
            mail = self._mail_config_with_proxy()
        return mail_provider.refresh_gptmail_public_key(mail, provider, force=force)


register_service = RegisterService(REGISTER_FILE)
