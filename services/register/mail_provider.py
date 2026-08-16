from __future__ import annotations

import hashlib
import imaplib
import random
import re
import string
import time
from datetime import datetime, timezone
from email import message_from_bytes, message_from_string, policy
from email.header import decode_header, make_header
from email.utils import parsedate_to_datetime
from threading import Lock
from typing import Any, Callable, TypeVar

from curl_cffi import requests


from services.config import DATA_DIR
from services.json_file import read_json_file, write_json_file
from services.proxy_service import proxy_settings
from utils.diagnostics import redact_auth_diagnostic

DDG_ALIASES_FILE = DATA_DIR / "ddg_aliases.json"
_ddg_aliases_lock = Lock()

OUTLOOK_TOKEN_USED_FILE = DATA_DIR / "outlook_token_used.json"
OUTLOOK_EMAIL_API_STATE_FILE = DATA_DIR / "outlook_email_api_state.json"
_outlook_token_state_lock = Lock()
_outlook_email_api_state_lock = Lock()
# in_use 超过该秒数视为陈旧（注册进程崩溃残留），可被重新领用
OUTLOOK_IN_USE_STALE_SECONDS = 3600
OUTLOOK_RECORDED_STATES = {"used", "in_use", "login_required", "token_invalid", "failed"}
OUTLOOK_UNAVAILABLE_STATES = {"used", "login_required", "token_invalid", "failed"}
OUTLOOK_BUSY_STATES = {"in_use"}
OUTLOOK_RETRYABLE_STATES = {"failed"}
OUTLOOK_INVALID_STATES = {"login_required", "token_invalid"}
OUTLOOK_CREDENTIAL_FATAL_STATES = OUTLOOK_INVALID_STATES
OUTLOOK_REFRESHED_CREDENTIAL_RESET_STATES = OUTLOOK_RETRYABLE_STATES | OUTLOOK_INVALID_STATES

# 多渠道并行时的进程内邮箱互斥：mailbox_key → (channel_id, 占用时间戳)
# 兜底超时：覆盖 wait_timeout + 注册链路余量；Outlook 另有 OUTLOOK_IN_USE_STALE_SECONDS 持久池状态
_in_use_lock = Lock()
_in_use: dict[str, tuple[str, float]] = {}
MAILBOX_IN_USE_STALE_SECONDS = 900


def _load_ddg_aliases() -> set[str]:
    data = read_json_file(
        DDG_ALIASES_FILE,
        name="ddg_aliases.json",
        default_factory=list,
        expected_types=list,
    )
    return {str(item).strip().lower() for item in data if str(item).strip()} if isinstance(data, list) else set()


def _save_ddg_aliases(aliases: set[str]) -> None:
    write_json_file(DDG_ALIASES_FILE, sorted(aliases))


def _is_ddg_alias_duplicate(address: str) -> bool:
    target = str(address or "").strip().lower()
    if not target:
        return False
    with _ddg_aliases_lock:
        used = _load_ddg_aliases()
        return target in used


def _record_ddg_alias(address: str) -> None:
    target = str(address or "").strip().lower()
    if not target:
        return
    with _ddg_aliases_lock:
        used = _load_ddg_aliases()
        used.add(target)
        _save_ddg_aliases(used)


def _load_outlook_token_state() -> dict[str, dict[str, Any]]:
    """读取邮箱池状态文件，返回 {email_lower: {state, reason, updated_at}}。

    兼容旧格式：纯字符串列表（历史的“已用邮箱”）会被解释为 used。
    """
    data = read_json_file(
        OUTLOOK_TOKEN_USED_FILE,
        name="outlook_token_used.json",
        default_factory=dict,
        expected_types=(dict, list),
    )
    state: dict[str, dict[str, Any]] = {}
    if isinstance(data, list):
        for item in data:
            key = str(item).strip().lower()
            if key:
                state[key] = {"state": "used", "reason": "", "updated_at": ""}
    elif isinstance(data, dict):
        for key, value in data.items():
            email = str(key).strip().lower()
            if not email:
                continue
            if isinstance(value, dict):
                state[email] = {
                    "state": str(value.get("state") or "used").strip() or "used",
                    "reason": str(value.get("reason") or ""),
                    "updated_at": str(value.get("updated_at") or ""),
                }
            else:
                state[email] = {"state": str(value or "used").strip() or "used", "reason": "", "updated_at": ""}
    return state


def _save_outlook_token_state(state: dict[str, dict[str, Any]]) -> None:
    OUTLOOK_TOKEN_USED_FILE.parent.mkdir(parents=True, exist_ok=True)
    ordered = {key: state[key] for key in sorted(state)}
    write_json_file(OUTLOOK_TOKEN_USED_FILE, ordered)


def _outlook_entry_available(entry: dict[str, Any] | None) -> bool:
    """该邮箱当前是否可领用：未记录、或 in_use 已陈旧、或非终态时可用。"""
    if not isinstance(entry, dict):
        return True
    current = str(entry.get("state") or "")
    if current in OUTLOOK_UNAVAILABLE_STATES:
        return False
    if current == "in_use":
        updated_at = str(entry.get("updated_at") or "")
        try:
            ts = datetime.fromisoformat(updated_at)
            age = (datetime.now(timezone.utc) - (ts if ts.tzinfo else ts.replace(tzinfo=timezone.utc))).total_seconds()
            return age >= OUTLOOK_IN_USE_STALE_SECONDS
        except Exception:
            return True
    return True


def _outlook_credential_state(store: dict[str, dict[str, Any]], credential: dict[str, Any]) -> str:
    """返回地址自身状态；如果原登录邮箱 token 已失效，则别名也继承该致命状态。"""
    key = str(credential.get("email") or "").strip().lower()
    entry = store.get(key) if key else None
    state = str(entry.get("state") or "") if isinstance(entry, dict) else ""
    if state:
        return state
    login_email = str(credential.get("login_email") or credential.get("alias_of") or "").strip().lower()
    if login_email and login_email != key:
        parent = store.get(login_email)
        parent_state = str(parent.get("state") or "") if isinstance(parent, dict) else ""
        if parent_state in OUTLOOK_CREDENTIAL_FATAL_STATES:
            return parent_state
    return ""


def _outlook_credential_available(store: dict[str, dict[str, Any]], credential: dict[str, Any]) -> bool:
    key = str(credential.get("email") or "").strip().lower()
    entry = store.get(key) if key else None
    if not _outlook_entry_available(entry):
        return False
    state = _outlook_credential_state(store, credential)
    return state not in OUTLOOK_CREDENTIAL_FATAL_STATES


def _set_outlook_token_state(address: str, state: str, reason: str = "") -> None:
    target = str(address or "").strip().lower()
    if not target:
        return
    with _outlook_token_state_lock:
        store = _load_outlook_token_state()
        store[target] = {"state": str(state), "reason": str(reason or ""), "updated_at": datetime.now(timezone.utc).isoformat()}
        _save_outlook_token_state(store)


def _load_outlook_email_api_state() -> dict[str, dict[str, Any]]:
    data = read_json_file(
        OUTLOOK_EMAIL_API_STATE_FILE,
        name="outlook_email_api_state.json",
        default_factory=dict,
        expected_types=(dict, list),
    )
    state: dict[str, dict[str, Any]] = {}
    if isinstance(data, list):
        for item in data:
            key = str(item).strip().lower()
            if key:
                state[key] = {"state": "used", "reason": "", "updated_at": ""}
    elif isinstance(data, dict):
        for key, value in data.items():
            email = str(key).strip().lower()
            if not email:
                continue
            if isinstance(value, dict):
                state[email] = {
                    "state": str(value.get("state") or "used").strip() or "used",
                    "reason": str(value.get("reason") or ""),
                    "updated_at": str(value.get("updated_at") or ""),
                }
            else:
                state[email] = {"state": str(value or "used").strip() or "used", "reason": "", "updated_at": ""}
    return state


def _save_outlook_email_api_state(state: dict[str, dict[str, Any]]) -> None:
    OUTLOOK_EMAIL_API_STATE_FILE.parent.mkdir(parents=True, exist_ok=True)
    ordered = {key: state[key] for key in sorted(state)}
    write_json_file(OUTLOOK_EMAIL_API_STATE_FILE, ordered)


def _set_outlook_email_api_state(address: str, state: str, reason: str = "") -> None:
    target = str(address or "").strip().lower()
    if not target:
        return
    with _outlook_email_api_state_lock:
        store = _load_outlook_email_api_state()
        store[target] = {"state": str(state), "reason": str(reason or ""), "updated_at": datetime.now(timezone.utc).isoformat()}
        _save_outlook_email_api_state(store)


def _release_outlook_email_api_state(address: str) -> None:
    target = str(address or "").strip().lower()
    if not target:
        return
    with _outlook_email_api_state_lock:
        store = _load_outlook_email_api_state()
        entry = store.get(target)
        if not isinstance(entry, dict):
            return
        if str(entry.get("state") or "") != "in_use":
            return
        del store[target]
        _save_outlook_email_api_state(store)


def _release_outlook_token_state(address: str) -> None:
    """把 in_use 释放回未使用（仅当当前确实是 in_use 时）。"""
    target = str(address or "").strip().lower()
    if not target:
        return
    with _outlook_token_state_lock:
        store = _load_outlook_token_state()
        entry = store.get(target)
        if isinstance(entry, dict) and str(entry.get("state") or "") == "in_use":
            store.pop(target, None)
            _save_outlook_token_state(store)


def clear_outlook_token_states(addresses: list[str] | set[str], states: set[str] | None = None) -> int:
    """清除指定邮箱的状态记录。

    states 为空时清除任意状态；否则只清除指定状态。用于重新导入新凭据后释放旧失败标记，
    不应清除 used，避免已经成功消费的邮箱被误用。
    """
    targets = {str(item or "").strip().lower() for item in addresses}
    targets.discard("")
    if not targets:
        return 0
    with _outlook_token_state_lock:
        store = _load_outlook_token_state()
        remove: set[str] = set()
        for key in targets:
            entry = store.get(key)
            if not isinstance(entry, dict):
                continue
            current = str(entry.get("state") or "")
            if states is None or current in states:
                remove.add(key)
        for key in remove:
            store.pop(key, None)
        if remove:
            _save_outlook_token_state(store)
        return len(remove)


def reset_outlook_token_pool_state(scope: str = "all") -> int:
    """重置邮箱池状态文件。

    scope=all 清空所有记录；
    scope=retryable/failed 仅释放 in_use 与 failed（保留 used 和凭据失效状态）；
    scope=invalid 仅释放 login_required/token_invalid，用于重新授权或重新导入 refresh_token 后手动恢复。
    返回被清除的条目数。
    """
    with _outlook_token_state_lock:
        store = _load_outlook_token_state()
        if not store:
            return 0
        normalized = str(scope or "all").strip().lower()
        if normalized in {"failed", "retryable"}:
            target_states = OUTLOOK_RETRYABLE_STATES | OUTLOOK_BUSY_STATES
        elif normalized in {"invalid", "reauth"}:
            target_states = OUTLOOK_INVALID_STATES
        elif normalized in {"busy", "in_use"}:
            target_states = OUTLOOK_BUSY_STATES
        else:
            target_states = set()
        if target_states:
            remove = {key for key, value in store.items() if str(value.get("state") or "") in target_states}
            for key in remove:
                store.pop(key, None)
            _save_outlook_token_state(store)
            return len(remove)
        count = len(store)
        _save_outlook_token_state({})
        return count


def prune_outlook_unused_credentials(credentials: list[dict[str, str]], entry: dict | None = None) -> tuple[list[dict[str, str]], int]:
    """Return credentials with recorded state, plus the number pruned as unused."""
    with _outlook_token_state_lock:
        store = _load_outlook_token_state()
    kept: list[dict[str, str]] = []
    removed = 0
    for credential in credentials:
        expanded = expand_outlook_aliases([credential], entry)
        has_recorded = False
        for item in expanded:
            key = str(item.get("email") or "").strip().lower()
            state_entry = store.get(key) if key else None
            state = str(state_entry.get("state") or "") if isinstance(state_entry, dict) else ""
            if state in OUTLOOK_RECORDED_STATES:
                has_recorded = True
                break
        if has_recorded:
            kept.append(credential)
        else:
            removed += 1
    return kept, removed


def outlook_token_pool_stats(pool: list[dict[str, str]] | None = None) -> dict[str, int]:
    """统计邮箱池各状态数量。pool 为该 provider 当前导入的邮箱列表（用于算 unused）。"""
    store = _load_outlook_token_state()
    counts = {"unused": 0, "in_use": 0, "used": 0, "login_required": 0, "token_invalid": 0, "failed": 0}
    if pool:
        for credential in pool:
            state = _outlook_credential_state(store, credential)
            if state in counts:
                counts[state] += 1
            else:
                counts["unused"] += 1
    else:
        for entry in store.values():
            state = str(entry.get("state") or "") if isinstance(entry, dict) else ""
            if state in counts:
                counts[state] += 1
    counts["available"] = counts["unused"]
    counts["busy"] = counts["in_use"]
    counts["retryable"] = counts["failed"]
    counts["invalid"] = counts["login_required"] + counts["token_invalid"]
    counts["abnormal"] = counts["retryable"] + counts["invalid"]
    return counts


ResultT = TypeVar("ResultT")
domain_lock = Lock()
provider_lock = Lock()
domain_index = 0
provider_index = 0
cloudmail_token_lock = Lock()
cloudmail_token_cache: dict[str, tuple[str, float]] = {}
gptmail_status_lock = Lock()
gptmail_status_cache: dict[str, tuple[float, dict[str, Any]]] = {}

GPTMAIL_DEFAULT_API_BASE = "https://mail.chatgpt.org.uk"
GPTMAIL_PUBLIC_STATUS_CACHE_SECONDS = 60
GPTMAIL_CUSTOM_STATUS_CACHE_SECONDS = 30


def _config(mail_config: dict) -> dict:
    return {
        "request_timeout": float(mail_config.get("request_timeout") or 30),
        "wait_timeout": float(mail_config.get("wait_timeout") or 30),
        "wait_interval": float(mail_config.get("wait_interval") or 2),
        "user_agent": str(mail_config.get("user_agent") or "Mozilla/5.0"),
        "proxy": str(mail_config.get("proxy") or "").strip(),
    }


def _random_mailbox_name() -> str:
    return f"{''.join(random.choices(string.ascii_lowercase, k=5))}{''.join(random.choices(string.digits, k=random.randint(1, 3)))}{''.join(random.choices(string.ascii_lowercase, k=random.randint(1, 3)))}"


def _random_subdomain_label() -> str:
    return "".join(random.choices(string.ascii_lowercase + string.digits, k=random.randint(4, 10)))


def _next_domain(domains: list[str], provider_ref: str = "", channel_id: str = "chatgpt") -> str:
    global domain_index
    domains = [str(item).strip() for item in domains if str(item).strip()]
    if provider_ref:
        try:
            from services.register.domain_blacklist import filter_domains

            domains = filter_domains(provider_ref, domains, channel_id=channel_id)
        except RuntimeError:
            raise
        except Exception as exc:
            # 黑名单不可用时 fail-closed：本 provider 跳过，交给上层换号
            raise RuntimeError(f"域名已拉黑: 黑名单检查失败 ({exc})") from exc
    if not domains:
        # 文案含「域名已拉黑」，供 create_mailbox 软切换下一 provider
        raise RuntimeError("域名已拉黑: mail.domain 为空或该服务域名均已拉黑")
    if len(domains) == 1:
        return domains[0]
    with domain_lock:
        value = domains[domain_index % len(domains)]
        domain_index = (domain_index + 1) % len(domains)
        return value


def _assert_domain_not_banned(provider_ref: str, domain: str, provider_type: str = "", channel_id: str = "chatgpt") -> None:
    """单域名 provider 在建箱前检查黑名单；拉黑则 raise，让上层轮询其它 provider。"""
    pref = str(provider_ref or "").strip()
    dom = str(domain or "").strip()
    if not pref or not dom:
        return
    try:
        from services.register.domain_blacklist import is_banned, is_excluded_provider

        if is_excluded_provider(provider_type=provider_type, provider_ref=pref):
            return
        if is_banned(pref, dom, channel_id=channel_id):
            raise RuntimeError(f"域名已拉黑: {dom}")
    except RuntimeError:
        raise
    except Exception as exc:
        raise RuntimeError(f"域名已拉黑: 黑名单检查失败 ({exc})") from exc


def _normalize_string_list(value: Any) -> list[str]:
    if isinstance(value, list):
        return [str(item).strip() for item in value if str(item).strip()]
    text = str(value or "").strip()
    return [text] if text else []


def _create_session(conf: dict):
    proxy = str(conf.get("proxy") or "").strip()
    profile = proxy_settings.get_profile(proxy=proxy, upstream=True)
    return requests.Session(
        proxy=profile.proxy_url or None,
        impersonate="chrome",
        verify=not profile.skip_ssl_verify,
    )


def _gptmail_proxy_hint(conf: dict) -> str:
    proxy = str(conf.get("proxy") or "").strip()
    return f"（当前注册代理：{proxy}）" if proxy else "（当前未配置注册代理，可能使用稳定代理运行时）"


def _is_proxy_tunnel_error(exc: Exception) -> bool:
    text = str(exc).lower()
    return "connect tunnel failed" in text or "curl: (56)" in text


def _gptmail_api_base(entry: dict) -> str:
    value = str(entry.get("api_base") or "").strip()
    return (value or GPTMAIL_DEFAULT_API_BASE).rstrip("/")


def _gptmail_key_mode(entry: dict) -> str:
    mode = str(entry.get("key_mode") or entry.get("api_key_mode") or "").strip().lower()
    if mode in {"public", "custom"}:
        return mode
    return "custom" if str(entry.get("api_key") or "").strip() else "public"


def _gptmail_cache_key(api_base: str, key_mode: str, api_key: str = "", reveal_public_key: bool = False, proxy: str = "") -> str:
    digest = hashlib.sha256(f"{api_base}|{key_mode}|{api_key}|{int(reveal_public_key)}|{proxy}".encode()).hexdigest()[:16]
    return f"{api_base}|{key_mode}|{digest}"


def _gptmail_mask_key(value: str) -> str:
    key = str(value or "").strip()
    if len(key) <= 8:
        return "*" * len(key) if key else ""
    return f"{key[:5]}...{key[-4:]}"


def _gptmail_int(value: Any) -> int | None:
    try:
        if value is None or value == "":
            return None
        return int(float(value))
    except Exception:
        return None


def _gptmail_status_cache_expiry(data: dict[str, Any], now: float, ttl: int) -> float:
    seconds_until_reset = _gptmail_int(data.get("seconds_until_reset"))
    if seconds_until_reset and seconds_until_reset > 0:
        return now + max(1, seconds_until_reset)
    reset_at = str(data.get("reset_at") or "").strip()
    if reset_at:
        try:
            reset_date = datetime.fromisoformat(reset_at[:-1] + "+00:00" if reset_at.endswith("Z") else reset_at)
            if reset_date.tzinfo is None:
                reset_date = reset_date.replace(tzinfo=timezone.utc)
            seconds_from_reset_at = int(reset_date.timestamp() - now)
            if seconds_from_reset_at > 0:
                return now + max(1, seconds_from_reset_at)
        except Exception:
            pass
    return now + ttl


def _gptmail_status_payload(entry: dict, conf: dict, *, reveal_public_key: bool = False) -> dict[str, Any]:
    api_base = _gptmail_api_base(entry)
    key_mode = _gptmail_key_mode(entry)
    api_key = str(entry.get("api_key") or "").strip()
    session = _create_session(conf)
    try:
        if key_mode == "public":
            headers = {"User-Agent": conf["user_agent"], "Accept": "application/json"}
            params = {"reveal": "1"} if reveal_public_key else None
            if reveal_public_key:
                headers["X-Public-Key-Reveal"] = "click"
            resp = session.request("GET", f"{api_base}/api/public-key-status", headers=headers, params=params, timeout=conf["request_timeout"])
            if resp.status_code != 200:
                raise RuntimeError(f"GPTMail 公共 Key 状态请求失败: HTTP {resp.status_code}, body={resp.text[:300]}")
            body = resp.json()
            if not isinstance(body, dict) or not body.get("success"):
                raise RuntimeError(str((body or {}).get("error") or "GPTMail 公共 Key 状态返回异常"))
            data = body.get("data") if isinstance(body.get("data"), dict) else {}
            return {
                "ok": True,
                "key_mode": key_mode,
                "api_base": api_base,
                "source": "public-key-status",
                "is_active": bool(data.get("is_active", True)),
                "daily_limit": _gptmail_int(data.get("daily_limit")),
                "used_today": _gptmail_int(data.get("used_today")),
                "remaining_today": _gptmail_int(data.get("remaining_today")),
                "reset_at": data.get("reset_at") or "",
                "seconds_until_reset": _gptmail_int(data.get("seconds_until_reset")),
                "api_key": str(data.get("key") or "").strip(),
                "checked_at": datetime.now(timezone.utc).isoformat(),
            }

        if not api_key:
            raise RuntimeError("GPTMail 自定义模式需要配置 API Key")
        resp = session.request(
            "GET",
            f"{api_base}/api/stats",
            headers={"User-Agent": conf["user_agent"], "Accept": "application/json", "X-API-Key": api_key},
            timeout=conf["request_timeout"],
        )
        if resp.status_code != 200:
            raise RuntimeError(f"GPTMail 自定义 Key 状态请求失败: HTTP {resp.status_code}, body={resp.text[:300]}")
        body = resp.json()
        if not isinstance(body, dict) or not body.get("success"):
            raise RuntimeError(str((body or {}).get("error") or "GPTMail 自定义 Key 状态返回异常"))
        usage = body.get("usage") if isinstance(body.get("usage"), dict) else {}
        return {
            "ok": True,
            "key_mode": key_mode,
            "api_base": api_base,
            "source": "stats",
            "is_active": True,
            "daily_limit": _gptmail_int(usage.get("daily_limit")),
            "used_today": _gptmail_int(usage.get("used_today")),
            "remaining_today": _gptmail_int(usage.get("remaining_today")),
            "total_limit": _gptmail_int(usage.get("total_limit")),
            "total_usage": _gptmail_int(usage.get("total_usage")),
            "remaining_total": _gptmail_int(usage.get("remaining_total")),
            "reset_at": usage.get("reset_at") or body.get("reset_at") or "",
            "seconds_until_reset": _gptmail_int(usage.get("seconds_until_reset") or body.get("seconds_until_reset")),
            "checked_at": datetime.now(timezone.utc).isoformat(),
        }
    except RuntimeError:
        raise
    except Exception as exc:
        if _is_proxy_tunnel_error(exc):
            raise RuntimeError(f"GPTMail 检测失败：代理 CONNECT 隧道返回 503，无法连接 {api_base}{_gptmail_proxy_hint(conf)}。请切换直连或更换注册代理后重试。原始错误: {exc}") from exc
        raise RuntimeError(f"GPTMail 检测失败{_gptmail_proxy_hint(conf)}: {exc}") from exc
    finally:
        session.close()


def _gptmail_cached_status(entry: dict, conf: dict, *, reveal_public_key: bool = False, force: bool = False) -> dict[str, Any]:
    api_base = _gptmail_api_base(entry)
    key_mode = _gptmail_key_mode(entry)
    api_key = str(entry.get("api_key") or "").strip()
    ttl = GPTMAIL_PUBLIC_STATUS_CACHE_SECONDS if key_mode == "public" else GPTMAIL_CUSTOM_STATUS_CACHE_SECONDS
    cache_key = _gptmail_cache_key(api_base, key_mode, api_key, reveal_public_key, str(conf.get("proxy") or "").strip())
    now = time.time()
    if not force:
        with gptmail_status_lock:
            cached = gptmail_status_cache.get(cache_key)
            if cached and now < cached[0]:
                return dict(cached[1])
    data = _gptmail_status_payload(entry, conf, reveal_public_key=reveal_public_key)
    expires_at = _gptmail_status_cache_expiry(data, now, ttl)
    with gptmail_status_lock:
        gptmail_status_cache[cache_key] = (expires_at, dict(data))
    return data


def _gptmail_api_key(entry: dict, conf: dict) -> str:
    if _gptmail_key_mode(entry) == "custom":
        api_key = str(entry.get("api_key") or "").strip()
        if not api_key:
            raise RuntimeError("GPTMail 自定义模式需要配置 API Key")
        return api_key
    status = _gptmail_cached_status(entry, conf, reveal_public_key=True)
    api_key = str(status.get("api_key") or "").strip()
    if not api_key:
        raise RuntimeError("GPTMail 公共 Key 获取失败")
    return api_key


def gptmail_status(mail_config: dict, entry: dict | None = None, *, force: bool = False) -> dict[str, Any]:
    provider_entry = dict(entry or {})
    if not provider_entry:
        provider_entry = next((dict(item) for item in _entries(mail_config) if item.get("type") == "gptmail"), {})
    if not provider_entry:
        raise RuntimeError("未找到 GPTMail 邮箱来源")
    provider_entry["type"] = "gptmail"
    conf = _config(mail_config)
    reveal_public_key = _gptmail_key_mode(provider_entry) == "public"
    data = _gptmail_cached_status(provider_entry, conf, reveal_public_key=reveal_public_key, force=force)
    public_key = str(data.pop("api_key", "") or "").strip()
    key_hint = _gptmail_mask_key(public_key if data.get("key_mode") == "public" else str(provider_entry.get("api_key") or ""))
    return {**data, "key_hint": key_hint, "local_compose": bool(provider_entry.get("local_compose")), "default_domain": str(provider_entry.get("default_domain") or "").strip()}


def refresh_gptmail_public_key(mail_config: dict, entry: dict | None = None, *, force: bool = True) -> dict[str, Any]:
    provider_entry = dict(entry or {})
    if not provider_entry:
        provider_entry = next((dict(item) for item in _entries(mail_config) if item.get("type") == "gptmail"), {})
    if not provider_entry:
        raise RuntimeError("未找到 GPTMail 邮箱来源")
    provider_entry["type"] = "gptmail"
    if _gptmail_key_mode(provider_entry) != "public":
        raise RuntimeError("只有 GPTMail 公共 Key 模式需要自动刷新 Key")
    conf = _config(mail_config)
    data = _gptmail_cached_status(provider_entry, conf, reveal_public_key=True, force=force)
    public_key = str(data.pop("api_key", "") or "").strip()
    if not public_key:
        raise RuntimeError("GPTMail 公共 Key 获取失败")
    return {
        **data,
        "key_hint": _gptmail_mask_key(public_key),
        "local_compose": bool(provider_entry.get("local_compose")),
        "default_domain": str(provider_entry.get("default_domain") or "").strip(),
        "refreshed_at": datetime.now(timezone.utc).isoformat(),
    }


def _parse_received_at(value: Any) -> datetime | None:
    if isinstance(value, (int, float)):
        try:
            return datetime.fromtimestamp(float(value), tz=timezone.utc)
        except Exception:
            return None
    text = str(value or "").strip()
    if not text:
        return None
    try:
        date = datetime.fromisoformat(text[:-1] + "+00:00" if text.endswith("Z") else text)
        return date if date.tzinfo else date.replace(tzinfo=timezone.utc)
    except Exception:
        pass
    try:
        date = parsedate_to_datetime(text)
        return date if date.tzinfo else date.replace(tzinfo=timezone.utc)
    except Exception:
        return None


def _extract_content(data: dict[str, Any]) -> tuple[str, str]:
    text_content = str(data.get("text_content") or data.get("text") or data.get("body") or data.get("content") or "")
    html_content = str(data.get("html_content") or data.get("html") or data.get("html_body") or data.get("body_html") or "")
    if text_content or html_content:
        return text_content, html_content
    raw = data.get("raw")
    if not isinstance(raw, str) or not raw.strip():
        return "", ""
    try:
        parsed = message_from_string(raw, policy=policy.default)
    except Exception:
        return raw, ""
    plain: list[str] = []
    html: list[str] = []
    for part in parsed.walk() if parsed.is_multipart() else [parsed]:
        if part.get_content_maintype() == "multipart":
            continue
        try:
            payload = part.get_content()
        except Exception:
            payload = ""
        if not payload:
            continue
        if part.get_content_type() == "text/html":
            html.append(str(payload))
        else:
            plain.append(str(payload))
    return "\n".join(plain).strip(), "\n".join(html).strip()


def _extract_text_candidates(value: Any) -> list[str]:
    if isinstance(value, str):
        return [value]
    if isinstance(value, dict):
        out: list[str] = []
        for key in ("address", "email", "name", "value"):
            if value.get(key):
                out.extend(_extract_text_candidates(value.get(key)))
        return out
    if isinstance(value, list):
        out: list[str] = []
        for item in value:
            out.extend(_extract_text_candidates(item))
        return out
    return []


def _message_matches_email(data: dict[str, Any], email: str) -> bool:
    target = str(email or "").strip().lower()
    candidates: list[str] = []
    for key in (
        "to",
        "toEmail",
        "mailTo",
        "receiver",
        "receivers",
        "address",
        "email",
        "envelope_to",
        "delivered_to",
        "x_forwarded_to",
        "x_original_to",
    ):
        if key in data:
            candidates.extend(_extract_text_candidates(data.get(key)))
    return not target or not candidates or any(target in str(item).strip().lower() for item in candidates if str(item).strip())


def _extract_code(message: dict[str, Any]) -> str | None:
    content = f"{message.get('subject', '')}\n{message.get('text_content', '')}\n{message.get('html_content', '')}".strip()
    if not content:
        return None
    match = re.search(r"background-color:\s*#F3F3F3[^>]*>[\s\S]*?(\d{6})[\s\S]*?</p>", content, re.I)
    if match:
        return match.group(1)
    match = re.search(r"(?:Verification code|code is|代码为|验证码)[:\s]*(\d{6})", content, re.I)
    if match and match.group(1) != "177010":
        return match.group(1)
    for code in re.findall(r">\s*(\d{6})\s*<|(?<![#&])\b(\d{6})\b", content):
        value = code[0] or code[1]
        if value and value != "177010":
            return value
    return None


def _message_tracking_ref(message: dict[str, Any]) -> str:
    provider = str(message.get("provider") or "").strip()
    mailbox = str(message.get("mailbox") or "").strip()
    message_id = str(message.get("message_id") or "").strip()
    if message_id:
        return f"id:{provider}:{mailbox}:{message_id}"
    received_at = message.get("received_at")
    received_value = received_at.isoformat() if isinstance(received_at, datetime) else str(received_at or "")
    content = "\n".join(str(message.get(key) or "") for key in ("subject", "sender", "text_content", "html_content"))
    digest = hashlib.sha256(content.encode("utf-8", errors="replace")).hexdigest()
    return f"content:{provider}:{mailbox}:{received_value}:{digest}"


def _coerce_message_time_boundary(value: Any) -> datetime | None:
    """把 _code_not_before / _received_after 规范成带 tz 的 datetime；解析失败返回 None。"""
    if isinstance(value, datetime):
        return value if value.tzinfo else value.replace(tzinfo=timezone.utc)
    if value is None or value == "":
        return None
    try:
        # 兼容 openai_register 写入的 isoformat（含 Z 后缀）
        text = str(value).strip().replace("Z", "+00:00")
        parsed = datetime.fromisoformat(text)
    except Exception:
        return None
    if parsed.tzinfo is None:
        parsed = parsed.replace(tzinfo=timezone.utc)
    return parsed


def _message_before_code_boundary(mailbox: dict[str, Any], message: dict[str, Any]) -> bool:
    """消息 received_at 早于验证码时间边界则应跳过（旧信 / 重发前的码）。

    同时认：
    - `_code_not_before`：建箱时刻（datetime 或 isoformat）
    - `_received_after`：重发验证码等场景（openai_register 写 isoformat）
    received_at 缺失或无法解析时不拦截，避免误杀无取时间的 provider。
    """
    received_at = message.get("received_at")
    if not isinstance(received_at, datetime):
        return False
    if not received_at.tzinfo:
        received_at = received_at.replace(tzinfo=timezone.utc)

    for key in ("_code_not_before", "_received_after"):
        boundary = _coerce_message_time_boundary(mailbox.get(key))
        if boundary is not None and received_at < boundary:
            return True
    return False


class BaseMailProvider:
    name = "unknown"

    def __init__(self, conf: dict, provider_ref: str = "", channel_id: str = "chatgpt"):
        self.conf = conf
        self.provider_ref = provider_ref
        # 建箱选域/黑名单按渠道隔离；由 _create_provider 注入
        self.channel_id = str(channel_id or "chatgpt").strip().lower() or "chatgpt"

    def wait_for(self, mailbox: dict[str, Any], on_message: Callable[[dict[str, Any]], ResultT | None]) -> ResultT | None:
        deadline = time.monotonic() + self.conf["wait_timeout"]
        while time.monotonic() < deadline:
            message = self.fetch_latest_message(mailbox)
            if message:
                result = on_message(message)
                if result is not None:
                    return result
            time.sleep(max(0.2, self.conf["wait_interval"]))
        return None

    def wait_for_code(self, mailbox: dict[str, Any]) -> str | None:
        seen_value = mailbox.setdefault("_seen_code_message_refs", [])
        if not isinstance(seen_value, list):
            seen_value = []
            mailbox["_seen_code_message_refs"] = seen_value
        seen_refs = {str(item) for item in seen_value}

        def extract_unseen_code(message: dict[str, Any]) -> str | None:
            if _message_before_code_boundary(mailbox, message):
                return None
            ref = _message_tracking_ref(message)
            if ref in seen_refs:
                return None
            code = _extract_code(message)
            if code:
                seen_value.append(ref)
                seen_refs.add(ref)
            return code

        return self.wait_for(mailbox, extract_unseen_code)

    def close(self) -> None:
        pass


class CloudflareTempMailProvider(BaseMailProvider):
    name = "cloudflare_temp_email"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        self.api_base = str(entry["api_base"]).rstrip("/")
        self.admin_password = str(entry["admin_password"]).strip()
        self.domain = entry.get("domain") or []
        self.session = _create_session(conf)

    def _request(self, method: str, path: str, headers: dict | None = None, params: dict | None = None, payload: dict | None = None, expected: tuple[int, ...] = (200,)):
        resp = self.session.request(method.upper(), f"{self.api_base}{path}", headers={"Content-Type": "application/json", "User-Agent": self.conf["user_agent"], **(headers or {})}, params=params, json=payload, timeout=self.conf["request_timeout"])
        if resp.status_code not in expected:
            raise RuntimeError(f"CloudflareTempMail 请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}")
        return {} if resp.status_code == 204 else resp.json()

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        data = self._request("POST", "/admin/new_address", headers={"x-admin-auth": self.admin_password}, payload={"enablePrefix": True, "name": username or _random_mailbox_name(), "domain": _next_domain(self.domain, self.provider_ref, self.channel_id)})
        address = str(data.get("address") or "").strip()
        token = str(data.get("jwt") or "").strip()
        if not address or not token:
            raise RuntimeError("CloudflareTempMail 缺少 address 或 jwt")
        return {"provider": self.name, "provider_ref": self.provider_ref, "address": address, "token": token}

    def get_existing_mailbox(self, email: str) -> dict[str, Any]:
        """通过管理员密码获取已有邮箱地址的 JWT，用于查询邮件。"""
        data = self._request("POST", "/admin/get_address", headers={"x-admin-auth": self.admin_password}, payload={"address": email})
        address = str(data.get("address") or "").strip()
        token = str(data.get("jwt") or "").strip()
        if not address or not token:
            raise RuntimeError(f"CloudflareTempMail 无法获取已有邮箱 {email} 的 JWT")
        return {"provider": self.name, "provider_ref": self.provider_ref, "address": address, "token": token}

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        data = self._request("GET", "/api/mails", headers={"Authorization": f"Bearer {mailbox['token']}"}, params={"limit": 10, "offset": 0})
        raw = list(data.get("results") or []) if isinstance(data, dict) else data if isinstance(data, list) else []
        messages = [item for item in raw if isinstance(item, dict) and _message_matches_email(item, str(mailbox.get("address") or ""))]
        if not messages:
            return None
        item = messages[0]
        text_content, html_content = _extract_content(item)
        sender = item.get("from") or item.get("sender") or ""
        if isinstance(sender, dict):
            sender = sender.get("address") or sender.get("email") or sender.get("name") or ""
        return {"provider": self.name, "mailbox": mailbox["address"], "message_id": str(item.get("id") or item.get("_id") or ""), "subject": str(item.get("subject") or ""), "sender": str(sender), "text_content": text_content, "html_content": html_content, "received_at": _parse_received_at(item.get("createdAt") or item.get("created_at") or item.get("receivedAt") or item.get("date") or item.get("timestamp")), "raw": item}

    def close(self) -> None:
        self.session.close()


class DDGMailProvider(BaseMailProvider):
    name = "ddg_mail"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        self.label = str(entry.get("label") or self.provider_ref)
        self.ddg_token = str(entry["ddg_token"]).strip()
        self.cf_api_base = str(entry.get("api_base") or entry.get("cf_api_base") or "").rstrip("/")
        self.cf_inbox_jwt = str(entry.get("cf_inbox_jwt") or "").strip()
        self.cf_admin_password = str(entry.get("admin_password") or "").strip()
        self.cf_api_key = str(entry.get("cf_api_key") or "").strip()
        self.cf_auth_mode = str(entry.get("cf_auth_mode") or "none").strip().lower()
        self.cf_domain = entry.get("cf_domain") or []
        self.cf_create_path = str(entry.get("cf_create_path") or "/api/new_address").strip()
        self.cf_messages_path = str(entry.get("cf_messages_path") or "/api/mails").strip()
        self.session = _create_session(conf)

    def _cf_build_headers(self, content_type: bool = False) -> dict:
        headers = {"Content-Type": "application/json"} if content_type else {}
        if self.cf_api_key:
            if self.cf_auth_mode == "x-api-key":
                headers["X-API-Key"] = self.cf_api_key
            elif self.cf_auth_mode != "none":
                headers["Authorization"] = f"Bearer {self.cf_api_key}"
        return headers

    def _cf_request(self, method: str, path: str, headers: dict | None = None, params: dict | None = None, payload: dict | None = None, expected: tuple[int, ...] = (200,)) -> dict:
        merged_headers = {**self._cf_build_headers(True), **(headers or {}), "User-Agent": self.conf["user_agent"]}
        if self.cf_admin_password and method.upper() in ("POST",):
            merged_headers["x-admin-auth"] = self.cf_admin_password
        if self.cf_api_key and self.cf_auth_mode == "query-key":
            params = {**(params or {}), "key": self.cf_api_key}
        resp = self.session.request(method.upper(), f"{self.cf_api_base}{path}", headers=merged_headers, params=params, json=payload, timeout=self.conf["request_timeout"])
        if resp.status_code not in expected:
            raise RuntimeError(f"DDGMail CF请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}")
        return {} if resp.status_code == 204 else resp.json()

    def _ddg_request(self, method: str, path: str, payload: dict | None = None) -> dict:
        resp = self.session.request(method.upper(), f"https://quack.duckduckgo.com{path}", headers={"Authorization": f"Bearer {self.ddg_token}", "Content-Type": "application/json", "User-Agent": self.conf["user_agent"]}, json=payload, timeout=self.conf["request_timeout"])
        if resp.status_code not in (200, 201):
            raise RuntimeError(f"DDG API请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}")
        return resp.json()

    def _cf_list_payload(self, data: Any) -> list:
        if isinstance(data, list):
            return data
        if isinstance(data, dict):
            for key in ("results", "hydra:member", "data", "messages"):
                value = data.get(key)
                if isinstance(value, list):
                    return value
                if isinstance(value, dict) and isinstance(value.get("messages"), list):
                    return value["messages"]
        return []

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        ddg_data = self._ddg_request("POST", "/api/email/addresses", payload={})
        ddg_address_part = str(ddg_data.get("address") or "").strip()
        if not ddg_address_part:
            raise RuntimeError("DDG API 返回无 address 字段")
        ddg_address = f"{ddg_address_part}@duck.com"

        if _is_ddg_alias_duplicate(ddg_address):
            raise RuntimeError(f"[{self.label}] DDG日上限已达，别名 {ddg_address} 已存在，自动切换邮箱提供商")

        _record_ddg_alias(ddg_address)

        if not self.cf_inbox_jwt:
            raise RuntimeError("DDGMail 需要 cf_inbox_jwt（DDG 转发目标的固定收件箱 JWT），请在邮箱配置中填写 CF Inbox JWT")

        return {"provider": self.name, "provider_ref": self.provider_ref, "address": ddg_address, "token": self.cf_inbox_jwt, "label": self.label}

    def _parse_raw_recipient(self, raw_text: str) -> str:
        if not raw_text:
            return ""
        match = re.search(r"^To:\s*(.+?)$", raw_text, re.MULTILINE | re.IGNORECASE)
        if match:
            addr = match.group(1).strip()
            addr = re.sub(r"\s*<[^>]*>", "", addr)
            return addr.strip().lower()
        try:
            parsed = message_from_string(raw_text, policy=policy.default)
            return str(parsed.get("To") or "").strip().lower()
        except Exception:
            return ""

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        target_address = str(mailbox.get("address") or "").strip().lower()
        data = self._cf_request("GET", self.cf_messages_path, headers={"Authorization": f"Bearer {mailbox['token']}"}, params={"limit": 30, "offset": 0})
        raw_list = self._cf_list_payload(data)
        messages = [item for item in raw_list if isinstance(item, dict)]
        if not messages:
            return None

        for item in messages:
            message_id = str(item.get("id") or item.get("msgid") or item.get("_id") or "")
            raw_text = str(item.get("raw") or "")
            raw_recipient = self._parse_raw_recipient(raw_text)
            if target_address and raw_recipient and target_address not in raw_recipient:
                continue
            text_content, html_content = _extract_content(item)
            subject = str(item.get("subject") or "")
            sender = item.get("from") or item.get("sender") or item.get("source") or ""
            if isinstance(sender, dict):
                sender = sender.get("address") or sender.get("email") or sender.get("name") or ""
            if raw_text and (not subject or not sender or subject == sender == ""):
                try:
                    parsed = message_from_string(raw_text, policy=policy.default)
                    if not subject:
                        subject = str(parsed.get("Subject") or "")
                    if not sender:
                        sender = str(parsed.get("From") or "")
                except Exception:
                    pass
            return {"provider": self.name, "mailbox": mailbox["address"], "message_id": message_id, "subject": subject, "sender": str(sender), "text_content": text_content, "html_content": html_content, "received_at": _parse_received_at(item.get("createdAt") or item.get("created_at") or item.get("receivedAt") or item.get("date") or item.get("timestamp")), "raw": item}

        return None

    def close(self) -> None:
        self.session.close()


class _NonRetryableCloudMailGenError(RuntimeError):
    pass


class CloudMailGenProvider(BaseMailProvider):
    name = "cloudmail_gen"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        self.api_base = str(entry["api_base"]).rstrip("/")
        self.admin_email = str(entry.get("admin_email") or "").strip()
        self.admin_password = str(entry.get("admin_password") or "").strip()
        self.domain = _normalize_string_list(entry.get("domain"))
        self.subdomain = _normalize_string_list(entry.get("subdomain"))
        self.email_prefix = str(entry.get("email_prefix") or "").strip()
        self.session = _create_session(conf)

    def _clear_token_cache(self) -> None:
        with cloudmail_token_lock:
            cloudmail_token_cache.pop(self._cache_key(), None)

    @staticmethod
    def _is_retryable_status(status_code: int) -> bool:
        return status_code == 429 or status_code >= 500

    def _request(
        self,
        method: str,
        path: str,
        headers: dict | None = None,
        params: dict | None = None,
        payload: dict | None = None,
        expected: tuple[int, ...] = (200,),
    ):
        last_error = ""
        attempts = 3
        for attempt in range(attempts):
            try:
                resp = self.session.request(
                    method.upper(),
                    f"{self.api_base}{path}",
                    headers={
                        "Content-Type": "application/json",
                        "User-Agent": self.conf["user_agent"],
                        **(headers or {}),
                    },
                    params=params,
                    json=payload,
                    timeout=self.conf["request_timeout"],
                )
                if resp.status_code in expected:
                    return {} if resp.status_code == 204 else resp.json()
                message = f"CloudMailGen 请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}"
                if not self._is_retryable_status(int(resp.status_code)):
                    raise _NonRetryableCloudMailGenError(message)
                last_error = message
            except _NonRetryableCloudMailGenError as error:
                raise RuntimeError(str(error)) from error
            except Exception as error:
                last_error = f"CloudMailGen 请求异常: {method} {path}, error={error}"
            if attempt < attempts - 1:
                time.sleep(0.5 * (attempt + 1))
        raise RuntimeError(last_error or f"CloudMailGen 请求失败: {method} {path}")

    def _cache_key(self) -> str:
        return f"{self.api_base}|{self.admin_email}"

    @staticmethod
    def _is_success_payload(data: Any) -> bool:
        return isinstance(data, dict) and data.get("code") == 200

    def _fetch_email_list(self, token: str, address: str) -> dict:
        data = self._request(
            "POST",
            "/api/public/emailList",
            headers={"Authorization": token},
            payload={"toEmail": address, "size": 20, "timeSort": "desc"},
        )
        if not isinstance(data, dict):
            raise RuntimeError(f"CloudMailGen emailList 返回异常: {data}")
        return data

    def _get_token(self) -> str:
        if not self.admin_email or not self.admin_password:
            raise RuntimeError("CloudMailGen 缺少 admin_email 或 admin_password")
        cache_key = self._cache_key()
        now = time.time()
        with cloudmail_token_lock:
            cached = cloudmail_token_cache.get(cache_key)
            if cached and now < cached[1] - 300:
                return cached[0]
        data = self._request(
            "POST",
            "/api/public/genToken",
            payload={"email": self.admin_email, "password": self.admin_password},
        )
        token = ""
        if isinstance(data, dict) and data.get("code") == 200:
            token = str((data.get("data") or {}).get("token") or "").strip()
        if not token:
            raise RuntimeError(f"CloudMailGen genToken 返回异常: {data}")
        with cloudmail_token_lock:
            cloudmail_token_cache[cache_key] = (token, now + 24 * 3600)
        return token

    def _resolve_address(self, username: str | None = None) -> str:
        domain = _next_domain(self.domain, self.provider_ref, self.channel_id)
        if self.subdomain:
            domain = f"{random.choice(self.subdomain)}.{domain}"
        if username:
            local_part = username
        elif self.email_prefix:
            local_part = f"{self.email_prefix}_{''.join(random.choices(string.ascii_lowercase + string.digits, k=6))}"
        else:
            local_part = _random_mailbox_name()
        return f"{local_part}@{domain}"

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        if not self.domain:
            raise RuntimeError("CloudMailGen 需要至少配置一个 domain")
        address = self._resolve_address(username)
        token = self._get_token()
        self._request(
            "POST",
            "/api/public/addUser",
            headers={"Authorization": token},
            payload={"list": [{"email": address}]},
        )
        return {"provider": self.name, "provider_ref": self.provider_ref, "address": address}

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        address = str(mailbox.get("address") or "").strip()
        if not address:
            raise RuntimeError("CloudMailGen 缺少 address")
        token = self._get_token()
        data = self._fetch_email_list(token, address)
        if not self._is_success_payload(data):
            self._clear_token_cache()
            token = self._get_token()
            data = self._fetch_email_list(token, address)
        if not self._is_success_payload(data):
            raise RuntimeError(f"CloudMailGen emailList 返回异常: {data}")
        items = data.get("data") or []
        messages = [item for item in items if isinstance(item, dict) and _message_matches_email(item, address)]
        if not messages:
            return None
        item = messages[0]
        text_content, html_content = _extract_content(item)
        return {
            "provider": self.name,
            "mailbox": address,
            "message_id": str(item.get("id") or item.get("_id") or item.get("messageId") or item.get("emailId") or ""),
            "subject": str(item.get("subject") or ""),
            "sender": str(item.get("from") or item.get("sender") or item.get("sendEmail") or ""),
            "text_content": text_content,
            "html_content": html_content,
            "received_at": _parse_received_at(
                item.get("createdAt") or item.get("created_at") or item.get("createTime") or item.get("receivedAt") or item.get("date") or item.get("timestamp")
            ),
            "to": item.get("to") or item.get("toEmail") or item.get("mailTo"),
            "raw": item,
        }

    def close(self) -> None:
        self.session.close()


class TempMailLolProvider(BaseMailProvider):
    name = "tempmail_lol"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        self.api_key = str(entry.get("api_key") or "").strip()
        self.domain = [str(item).strip() for item in (entry.get("domain") or []) if str(item).strip()]
        self.session = _create_session(conf)
        self.session.headers.update({"User-Agent": conf["user_agent"], "Accept": "application/json", "Content-Type": "application/json"})
        if self.api_key:
            self.session.headers["Authorization"] = f"Bearer {self.api_key}"

    @staticmethod
    def _resolve_domain(domain: str) -> tuple[str, bool]:
        text = str(domain or "").strip().lower()
        if text.startswith("*.") and len(text) > 2:
            return f"{_random_subdomain_label()}.{text[2:]}", True
        return text, False

    def _request(self, method: str, path: str, params: dict | None = None, payload: dict | None = None, expected: tuple[int, ...] = (200,)):
        resp = self.session.request(method.upper(), f"https://api.tempmail.lol/v2{path}", params=params, json=payload, timeout=self.conf["request_timeout"])
        if resp.status_code not in expected:
            raise RuntimeError(f"TempMail.lol 请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}")
        data = resp.json()
        if not isinstance(data, dict):
            raise RuntimeError(f"TempMail.lol {method} {path} 返回结构不是对象")
        return data

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        payload: dict[str, Any] = {}
        if self.domain:
            # 官方无 list-domains；配置列表走轮询+黑名单（与其它 provider 一致）
            domain, force_random_prefix = self._resolve_domain(
                _next_domain(self.domain, self.provider_ref, self.channel_id)
            )
            payload["domain"] = domain
            if force_random_prefix:
                payload["prefix"] = _random_mailbox_name()
        if username and "prefix" not in payload:
            payload["prefix"] = username
        data = self._request("POST", "/inbox/create", payload=payload, expected=(200, 201))
        address = str(data.get("address") or "").strip()
        token = str(data.get("token") or "").strip()
        if not address or not token:
            raise RuntimeError("TempMail.lol 缺少 address 或 token")
        # 留空时由服务端分配域名：建箱后校验黑名单（无 list API 时的兜底）
        if not self.domain:
            host = address.partition("@")[2].strip()
            if host:
                _assert_domain_not_banned(self.provider_ref, host, provider_type=self.name, channel_id=self.channel_id)
        return {"provider": self.name, "provider_ref": self.provider_ref, "address": address, "token": token}

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        data = self._request("GET", "/inbox", params={"token": mailbox["token"]})
        items = data.get("emails") or data.get("messages") or []
        messages = [item for item in items if isinstance(item, dict)] if isinstance(items, list) else []
        if not messages:
            return None
        item = max(messages, key=lambda value: ((_parse_received_at(value.get("created_at") or value.get("createdAt") or value.get("date") or value.get("received_at") or value.get("timestamp")) or datetime.fromtimestamp(0, tz=timezone.utc)).timestamp(), str(value.get("id") or value.get("token") or "")))
        text_content, html_content = _extract_content(item)
        return {"provider": self.name, "mailbox": mailbox["address"], "message_id": str(item.get("id") or item.get("token") or ""), "subject": str(item.get("subject") or ""), "sender": str(item.get("from") or item.get("from_address") or ""), "text_content": text_content, "html_content": html_content, "received_at": _parse_received_at(item.get("created_at") or item.get("createdAt") or item.get("date") or item.get("received_at") or item.get("timestamp")), "raw": item}

    def close(self) -> None:
        self.session.close()


class DuckMailProvider(BaseMailProvider):
    name = "duckmail"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        self.api_key = str(entry["api_key"]).strip()
        self.default_domain = str(entry.get("default_domain") or "duckmail.sbs").strip() or "duckmail.sbs"
        self.session = _create_session(conf)
        self.session.headers.update({"User-Agent": conf["user_agent"], "Accept": "application/json", "Content-Type": "application/json"})

    def _request(self, method: str, path: str, token: str = "", use_api_key: bool = False, params: dict | None = None, payload: dict | None = None, expected: tuple[int, ...] = (200, 201, 204)):
        headers = {"Authorization": f"Bearer {self.api_key if use_api_key else token}"} if use_api_key or token else {}
        resp = self.session.request(method.upper(), f"https://api.duckmail.sbs{path}", headers=headers, params=params, json=payload, timeout=self.conf["request_timeout"])
        if resp.status_code not in expected:
            raise RuntimeError(f"DuckMail 请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}")
        return {} if resp.status_code == 204 else resp.json()

    @staticmethod
    def _items(data):
        return data if isinstance(data, list) else data.get("hydra:member") or data.get("member") or data.get("data") or []

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        _assert_domain_not_banned(self.provider_ref, self.default_domain, provider_type=self.name, channel_id=self.channel_id)
        password = "".join(random.choices(string.ascii_letters + string.digits, k=12))
        address = f"{username or _random_mailbox_name()}@{self.default_domain}"
        payload = {"address": address, "password": password}
        account = self._request("POST", "/accounts", use_api_key=True, payload=payload)
        token_data = self._request("POST", "/token", use_api_key=True, payload=payload)
        return {"provider": self.name, "provider_ref": self.provider_ref, "address": address, "token": str(token_data.get("token") or ""), "password": password, "account_id": str(account.get("id") or "")}

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        data = self._request("GET", "/messages", token=str(mailbox.get("token") or ""), params={"page": 1})
        items = self._items(data)
        if not items:
            return None
        item = items[0]
        message_id = str(item.get("id") or item.get("@id") or "").replace("/messages/", "")
        if message_id:
            item = self._request("GET", f"/messages/{message_id}", token=str(mailbox.get("token") or ""))
        sender = item.get("from") or ""
        if isinstance(sender, dict):
            sender = sender.get("address") or sender.get("name") or ""
        html_content = item.get("html") or ""
        if isinstance(html_content, list):
            html_content = "".join(str(value) for value in html_content)
        return {"provider": self.name, "mailbox": mailbox["address"], "message_id": message_id, "subject": str(item.get("subject") or ""), "sender": str(sender), "text_content": str(item.get("text") or item.get("text_content") or ""), "html_content": str(html_content), "received_at": _parse_received_at(item.get("createdAt") or item.get("created_at") or item.get("receivedAt") or item.get("date")), "raw": item}

    def close(self) -> None:
        self.session.close()


class GptMailProvider(BaseMailProvider):
    name = "gptmail"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        self.api_base = _gptmail_api_base(entry)
        self.key_mode = _gptmail_key_mode(entry)
        self.api_key = _gptmail_api_key(entry, conf)
        self.default_domain = str(entry.get("default_domain") or "").strip()
        self.local_compose = bool(entry.get("local_compose"))
        self.session = _create_session(conf)
        self.session.headers.update({"User-Agent": conf["user_agent"], "Accept": "application/json", "Content-Type": "application/json", "X-API-Key": self.api_key})

    def _request(self, method: str, path: str, params: dict | None = None, payload: dict | None = None):
        query = dict(params or {})
        resp = self.session.request(method.upper(), f"{self.api_base}{path}", params=query, json=payload, timeout=self.conf["request_timeout"])
        if resp.status_code != 200:
            raise RuntimeError(f"GPTMail 请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}")
        data = resp.json()
        return data["data"] if isinstance(data, dict) and "data" in data else data

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        if self.default_domain:
            _assert_domain_not_banned(self.provider_ref, self.default_domain, provider_type=self.name, channel_id=self.channel_id)
        if self.local_compose:
            if not self.default_domain:
                raise RuntimeError("GPTMail 本地拼接模式需要配置默认域名")
            prefix = username or _random_mailbox_name()
            return {"provider": self.name, "provider_ref": self.provider_ref, "address": f"{prefix}@{self.default_domain}"}
        payload = {key: value for key, value in {"prefix": username, "domain": self.default_domain}.items() if value}
        data = self._request("POST" if payload else "GET", "/api/generate-email", payload=payload or None)
        return {"provider": self.name, "provider_ref": self.provider_ref, "address": str(data["email"])}

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        data = self._request("GET", "/api/emails", params={"email": mailbox["address"]})
        emails = data if isinstance(data, list) else data.get("emails") or []
        if not emails:
            return None
        item = max(emails, key=lambda value: (float(value.get("timestamp") or 0), str(value.get("id") or "")))
        if item.get("id"):
            item = self._request("GET", f"/api/email/{item['id']}")
        return {"provider": self.name, "mailbox": mailbox["address"], "message_id": str(item.get("id") or ""), "subject": str(item.get("subject") or ""), "sender": str(item.get("from_address") or ""), "text_content": str(item.get("content") or ""), "html_content": str(item.get("html_content") or ""), "received_at": _parse_received_at(item.get("timestamp") or item.get("created_at")), "raw": item}

    def close(self) -> None:
        self.session.close()


class MoEmailProvider(BaseMailProvider):
    name = "moemail"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        self.api_base = str(entry["api_base"]).rstrip("/")
        self.api_key = str(entry["api_key"]).strip()
        raw_domains = entry.get("domain") or []
        if isinstance(raw_domains, list):
            self.domain = [str(item).strip() for item in raw_domains if str(item).strip()]
        else:
            self.domain = [str(raw_domains).strip()] if str(raw_domains).strip() else []
        self.expiry_time = int(entry.get("expiry_time") or 0)
        self.session = _create_session(conf)

    def _request(self, method: str, path: str, params: dict | None = None, payload: dict | None = None, expected: tuple[int, ...] = (200,)):
        resp = self.session.request(method.upper(), f"{self.api_base}{path}", headers={"X-API-Key": self.api_key, "Content-Type": "application/json", "User-Agent": self.conf["user_agent"]}, params=params, json=payload, timeout=self.conf["request_timeout"])
        if resp.status_code not in expected:
            raise RuntimeError(f"MoEmail 请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}")
        data = resp.json()
        if not isinstance(data, dict):
            raise RuntimeError(f"MoEmail {method} {path} 返回结构不是对象")
        return data

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        data = self._request("POST", "/api/emails/generate", payload={"name": username or _random_mailbox_name(), "expiryTime": self.expiry_time, "domain": _next_domain(self.domain, self.provider_ref, self.channel_id)}, expected=(200, 201))
        address = str(data.get("email") or "").strip()
        email_id = str(data.get("id") or data.get("email_id") or "").strip()
        if not address or not email_id:
            raise RuntimeError("MoEmail 缺少 email 或 id")
        return {"provider": self.name, "provider_ref": self.provider_ref, "address": address, "email_id": email_id}

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        email_id = str(mailbox.get("email_id") or "").strip()
        if not email_id:
            raise RuntimeError("MoEmail 缺少 email_id")
        data = self._request("GET", f"/api/emails/{email_id}")
        items = data.get("messages") or []
        messages = [item for item in items if isinstance(item, dict)] if isinstance(items, list) else []
        if not messages:
            return None
        _, item = max(enumerate(messages), key=lambda pair: (((_parse_received_at(pair[1].get("createdAt") or pair[1].get("created_at") or pair[1].get("receivedAt") or pair[1].get("date") or pair[1].get("timestamp")) or datetime.fromtimestamp(0, tz=timezone.utc)).timestamp()), pair[0]))
        message_id = str(item.get("id") or item.get("message_id") or item.get("_id") or "").strip()
        detail = self._request("GET", f"/api/emails/{email_id}/{message_id}") if message_id else {"message": item}
        message = detail.get("message") if isinstance(detail.get("message"), dict) else detail
        text_content, html_content = _extract_content(message)
        sender = message.get("from") or message.get("sender") or ""
        if isinstance(sender, dict):
            sender = sender.get("address") or sender.get("email") or sender.get("name") or ""
        return {"provider": self.name, "mailbox": mailbox["address"], "message_id": message_id, "subject": str(message.get("subject") or item.get("subject") or ""), "sender": str(sender), "text_content": text_content, "html_content": html_content, "received_at": _parse_received_at(message.get("createdAt") or message.get("created_at") or message.get("receivedAt") or message.get("date") or message.get("timestamp") or item.get("createdAt") or item.get("created_at") or item.get("receivedAt") or item.get("date") or item.get("timestamp")), "raw": detail}

    def close(self) -> None:
        self.session.close()


class InbucketMailProvider(BaseMailProvider):
    name = "inbucket"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        self.api_base = str(entry["api_base"]).rstrip("/")
        raw_domains = entry.get("domain") or []
        if isinstance(raw_domains, list):
            self.domain = [str(item).strip() for item in raw_domains if str(item).strip()]
        else:
            self.domain = [str(raw_domains).strip()] if str(raw_domains).strip() else []
        self.random_subdomain = bool(entry.get("random_subdomain", True))
        self.session = _create_session(conf)
        self.session.headers.update({
            "User-Agent": conf["user_agent"],
            "Accept": "application/json",
        })

    def _request(self, method: str, path: str, expected: tuple[int, ...] = (200,)):
        resp = self.session.request(
            method.upper(),
            f"{self.api_base}{path}",
            timeout=self.conf["request_timeout"],
        )
        if resp.status_code not in expected:
            raise RuntimeError(f"Inbucket 请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}")
        if resp.status_code == 204:
            return {}
        content_type = str(resp.headers.get("content-type") or "").lower()
        if "application/json" in content_type:
            return resp.json()
        return resp.text

    def _resolve_domain(self) -> str:
        if self.domain:
            return _next_domain(self.domain, self.provider_ref, self.channel_id)
        raise RuntimeError("Inbucket 需要至少配置一个 domain")

    def _mailbox_name(self, address: str) -> str:
        local_part, _, _ = str(address or "").partition("@")
        return local_part.strip()

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        local_part = username or _random_mailbox_name()
        base_domain = self._resolve_domain()
        domain = f"{_random_subdomain_label()}.{base_domain}" if self.random_subdomain else base_domain
        address = f"{local_part}@{domain}"
        mailbox_name = self._mailbox_name(address)
        return {
            "provider": self.name,
            "provider_ref": self.provider_ref,
            "address": address,
            "base_domain": base_domain,
            "mailbox_name": mailbox_name,
        }

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        mailbox_name = str(mailbox.get("mailbox_name") or self._mailbox_name(str(mailbox.get("address") or ""))).strip()
        if not mailbox_name:
            raise RuntimeError("Inbucket 缺少 mailbox_name")
        data = self._request("GET", f"/api/v1/mailbox/{mailbox_name}")
        items = [item for item in data if isinstance(item, dict)] if isinstance(data, list) else []
        if not items:
            return None
        items.sort(
            key=lambda value: (
                (_parse_received_at(value.get("date")) or datetime.fromtimestamp(0, tz=timezone.utc)).timestamp(),
                str(value.get("id") or ""),
            ),
            reverse=True,
        )
        address = str(mailbox.get("address") or "").strip()
        for item in items:
            message_id = str(item.get("id") or "").strip()
            if not message_id:
                continue
            detail = self._request("GET", f"/api/v1/mailbox/{mailbox_name}/{message_id}")
            if not isinstance(detail, dict):
                continue
            header = detail.get("header") if isinstance(detail.get("header"), dict) else {}
            body = detail.get("body") if isinstance(detail.get("body"), dict) else {}
            normalized = {
                "provider": self.name,
                "mailbox": mailbox_name,
                "message_id": message_id,
                "subject": str(detail.get("subject") or item.get("subject") or ""),
                "sender": str(detail.get("from") or item.get("from") or ""),
                "text_content": str(body.get("text") or ""),
                "html_content": str(body.get("html") or ""),
                "received_at": _parse_received_at(detail.get("date") or item.get("date")),
                "to": header.get("To") if isinstance(header, dict) else None,
                "raw": detail,
            }
            if _message_matches_email(normalized, address):
                return normalized
        return None

    def close(self) -> None:
        self.session.close()


def _normalize_ahem_api_base(raw: str) -> str:
    """统一 AHEM API 基址，确保以 /api 结尾。

    接受 https://mail.example.com 或 https://mail.example.com/api。
    真实接口是 /api/properties，缺 /api 时会落到站点根路径，解析不到 allowedDomains。
    """
    base = str(raw or "").strip().rstrip("/")
    if not base:
        return ""
    if not base.lower().endswith("/api"):
        base = f"{base}/api"
    return base


class AhemMailProvider(BaseMailProvider):
    """AHEM (Ad-Hoc Email Server) 临时邮箱。

    无认证、无需创建邮箱：任意 prefix@allowedDomain 即可收信。
    api_base / domain 均由用户配置，不内置任何部署地址。
    """

    name = "ahem"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        self.api_base = _normalize_ahem_api_base(str(entry.get("api_base") or ""))
        if not self.api_base:
            raise RuntimeError("AHEM 需要配置 api_base")
        raw_domains = entry.get("domain") or []
        if isinstance(raw_domains, list):
            self.domain = [str(item).strip() for item in raw_domains if str(item).strip()]
        else:
            self.domain = [str(raw_domains).strip()] if str(raw_domains).strip() else []
        self._remote_domains: list[str] | None = None
        self.session = _create_session(conf)
        self.session.headers.update({
            "User-Agent": conf["user_agent"],
            "Accept": "application/json",
        })

    def _request(self, method: str, path: str, expected: tuple[int, ...] = (200,)):
        resp = self.session.request(
            method.upper(),
            f"{self.api_base}{path}",
            timeout=self.conf["request_timeout"],
        )
        if resp.status_code not in expected:
            raise RuntimeError(
                f"AHEM 请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}"
            )
        if resp.status_code == 204:
            return {}
        content_type = str(resp.headers.get("content-type") or "").lower()
        if "application/json" in content_type:
            return resp.json()
        text = (resp.text or "").strip()
        if not text:
            return {}
        try:
            return resp.json()
        except Exception:
            return text

    def _fetch_remote_domains(self) -> list[str]:
        if self._remote_domains is not None:
            return self._remote_domains
        data = self._request("GET", "/properties")
        if not isinstance(data, dict):
            preview = str(data)[:200]
            raise RuntimeError(
                "AHEM /properties 响应不是 JSON 对象；"
                f"请确认 api_base 指向 AHEM 的 /api（当前 {self.api_base}），body={preview}"
            )
        raw = data.get("allowedDomains") or data.get("allowed_domains") or []
        domains: list[str] = []
        if isinstance(raw, list):
            domains = [str(item).strip() for item in raw if str(item).strip()]
        elif isinstance(raw, str) and raw.strip():
            domains = [part.strip() for part in raw.replace(";", ",").split(",") if part.strip()]
        # 去重保序
        seen: set[str] = set()
        unique: list[str] = []
        for item in domains:
            key = item.lower()
            if key in seen:
                continue
            seen.add(key)
            unique.append(item)
        if not unique:
            keys = ",".join(sorted(str(k) for k in data.keys()))
            raise RuntimeError(
                "AHEM /properties 未返回可用 allowedDomains；"
                f"api_base={self.api_base}, keys=[{keys}]。"
                "可在「允许域名」手动填写，或检查 AHEM 服务配置"
            )
        self._remote_domains = unique
        return unique

    def _resolve_domain(self) -> str:
        # 配置列表或远端允许域 → 黑名单过滤 + 轮询
        if self.domain:
            return _next_domain(self.domain, self.provider_ref, self.channel_id)
        remote = self._fetch_remote_domains()
        return _next_domain(remote, self.provider_ref, self.channel_id)

    @staticmethod
    def _mailbox_prefix(address: str) -> str:
        local_part, _, _ = str(address or "").partition("@")
        return local_part.strip()

    @staticmethod
    def _parse_timestamp(value: Any) -> datetime | None:
        # AHEM 列表/详情时间戳为毫秒
        if isinstance(value, (int, float)):
            number = float(value)
            if number > 1e12:
                number /= 1000.0
            try:
                return datetime.fromtimestamp(number, tz=timezone.utc)
            except Exception:
                return None
        return _parse_received_at(value)

    @staticmethod
    def _body_text_html(detail: dict[str, Any]) -> tuple[str, str]:
        text = detail.get("text")
        text_content = str(text) if isinstance(text, str) else ""
        html = detail.get("html")
        if isinstance(html, str):
            html_content = html
        else:
            # 无 HTML 时接口返回 false
            html_content = ""
        if not text_content and not html_content:
            text_as_html = detail.get("textAsHtml")
            if isinstance(text_as_html, str) and text_as_html.strip():
                html_content = text_as_html
        return text_content, html_content

    @staticmethod
    def _sender_text(detail: dict[str, Any], item: dict[str, Any] | None = None) -> str:
        from_obj = detail.get("from")
        if isinstance(from_obj, dict):
            text = str(from_obj.get("text") or "").strip()
            if text:
                return text
            value = from_obj.get("value")
            if isinstance(value, list) and value:
                first = value[0]
                if isinstance(first, dict):
                    return str(first.get("address") or first.get("email") or "").strip()
        if item:
            sender = item.get("sender")
            if isinstance(sender, dict):
                return str(sender.get("address") or sender.get("email") or sender.get("name") or "").strip()
            if sender:
                return str(sender).strip()
        return ""

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        prefix = username or _random_mailbox_name()
        domain = self._resolve_domain()
        address = f"{prefix}@{domain}"
        return {
            "provider": self.name,
            "provider_ref": self.provider_ref,
            "address": address,
            "mailbox_name": prefix,
            "domain": domain,
        }

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        prefix = str(mailbox.get("mailbox_name") or self._mailbox_prefix(str(mailbox.get("address") or ""))).strip()
        if not prefix:
            raise RuntimeError("AHEM 缺少 mailbox 前缀")
        # 官方文档空邮箱应返回 []；部分部署（含 mail.jiuuij.de5.net）改成
        # HTTP 404 + {"error":"MAILBOX IS EMPTY!"}，不能当致命错误，否则首轮轮询就整批失败。
        data = self._request("GET", f"/mailbox/{prefix}/email", expected=(200, 404))
        if isinstance(data, dict):
            error_text = str(data.get("error") or data.get("message") or "").strip().upper()
            if not error_text or "EMPTY" in error_text or "NOT FOUND" in error_text:
                return None
            raise RuntimeError(
                f"AHEM 列表邮箱失败: /mailbox/{prefix}/email, error={data.get('error') or data}"
            )
        items = [item for item in data if isinstance(item, dict)] if isinstance(data, list) else []
        if not items:
            return None
        items.sort(
            key=lambda value: (
                (self._parse_timestamp(value.get("timestamp")) or datetime.fromtimestamp(0, tz=timezone.utc)).timestamp(),
                str(value.get("emailId") or value.get("_id") or ""),
            ),
            reverse=True,
        )
        address = str(mailbox.get("address") or "").strip()
        for item in items:
            message_id = str(item.get("emailId") or item.get("_id") or "").strip()
            if not message_id:
                continue
            detail = self._request("GET", f"/mailbox/{prefix}/email/{message_id}")
            if not isinstance(detail, dict):
                continue
            text_content, html_content = self._body_text_html(detail)
            to_obj = detail.get("to")
            to_value = to_obj.get("text") if isinstance(to_obj, dict) else to_obj
            normalized = {
                "provider": self.name,
                "mailbox": address or prefix,
                "message_id": message_id,
                "subject": str(detail.get("subject") or item.get("subject") or ""),
                "sender": self._sender_text(detail, item),
                "text_content": text_content,
                "html_content": html_content,
                "received_at": self._parse_timestamp(detail.get("timestamp") or item.get("timestamp")),
                "to": to_value,
                "raw": detail,
            }
            if not address or _message_matches_email(normalized, address):
                return normalized
        return None

    def close(self) -> None:
        self.session.close()


class JoveMailProvider(BaseMailProvider):
    """JoveMail 第一方临时邮箱。

    - POST /api/generate-email  生成地址（可选 prefix/domain）
    - GET  /api/emails/next     取下一封未读（含 HTML，自动标已读）
    配置项：api_base、api_key；可选 domain 列表。不内置任何部署地址。
    """

    name = "jovemail"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        raw_base = str(entry.get("api_base") or "").strip().rstrip("/")
        if not raw_base:
            raise RuntimeError("JoveMail 需要配置 api_base")
        # 允许用户填根地址或 /api 结尾，统一成根 URL 再拼 /api/...
        if raw_base.lower().endswith("/api"):
            raw_base = raw_base[:-4].rstrip("/")
        if not raw_base:
            raise RuntimeError("JoveMail 需要配置 api_base")
        self.api_base = raw_base
        self.api_key = str(entry.get("api_key") or "").strip()
        if not self.api_key:
            raise RuntimeError("JoveMail 需要配置 api_key")
        raw_domains = entry.get("domain") or []
        if isinstance(raw_domains, list):
            self.domain = [str(item).strip() for item in raw_domains if str(item).strip()]
        else:
            self.domain = [str(raw_domains).strip()] if str(raw_domains).strip() else []
        self._remote_domains: list[str] | None = None
        self.session = _create_session(conf)
        self.session.headers.update({
            "User-Agent": conf["user_agent"],
            "Accept": "application/json",
            "Content-Type": "application/json",
            "X-API-Key": self.api_key,
        })

    def _request(
        self,
        method: str,
        path: str,
        params: dict | None = None,
        payload: dict | None = None,
        expected: tuple[int, ...] = (200,),
    ):
        resp = self.session.request(
            method.upper(),
            f"{self.api_base}{path}",
            params=params,
            json=payload,
            timeout=self.conf["request_timeout"],
        )
        if resp.status_code not in expected:
            raise RuntimeError(
                f"JoveMail 请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}"
            )
        if resp.status_code == 204:
            return {}
        content_type = str(resp.headers.get("content-type") or "").lower()
        if "application/json" not in content_type and not (resp.text or "").strip():
            return {}
        try:
            data = resp.json()
        except Exception as exc:
            raise RuntimeError(f"JoveMail {method} {path} 返回非 JSON: {resp.text[:200]}") from exc
        if isinstance(data, dict):
            if data.get("success") is False:
                error = data.get("error") or data.get("message") or resp.text[:200]
                raise RuntimeError(f"JoveMail {method} {path} 失败: {error}")
            if "data" in data:
                return data["data"]
        return data

    def _fetch_available_domains(self) -> list[str]:
        """GET /api/domains/available：公共+私有可用域，供留空选域。"""
        if self._remote_domains is not None:
            return self._remote_domains
        data = self._request("GET", "/api/domains/available")
        domains: list[str] = []
        if isinstance(data, dict):
            legacy = data.get("domains") or []
            if isinstance(legacy, list):
                for item in legacy:
                    text = str(item).strip() if not isinstance(item, dict) else str(item.get("domain") or "").strip()
                    if text:
                        domains.append(text)
            for key in ("public_domains", "private_domains"):
                items = data.get(key) or []
                if not isinstance(items, list):
                    continue
                for item in items:
                    if isinstance(item, dict):
                        # root_ready=False 时仍可能有 wildcard；注册机默认要根邮箱
                        if item.get("root_ready") is False and "root_mailbox" not in (
                            item.get("capabilities") or []
                        ):
                            continue
                        text = str(item.get("domain") or "").strip()
                    else:
                        text = str(item or "").strip()
                    if text:
                        domains.append(text)
        elif isinstance(data, list):
            for item in data:
                text = str(item.get("domain") if isinstance(item, dict) else item or "").strip()
                if text:
                    domains.append(text)
        seen: set[str] = set()
        unique: list[str] = []
        for item in domains:
            key = item.lower()
            if key in seen:
                continue
            seen.add(key)
            unique.append(item)
        self._remote_domains = unique
        return unique

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        payload: dict[str, Any] = {"share": False}
        if username:
            payload["prefix"] = str(username).strip()
        if self.domain:
            payload["domain"] = _next_domain(self.domain, self.provider_ref, self.channel_id)
        else:
            remote = self._fetch_available_domains()
            if not remote:
                raise RuntimeError(
                    "JoveMail 未配置 domain 且 /api/domains/available 无可用域名"
                )
            payload["domain"] = _next_domain(remote, self.provider_ref, self.channel_id)
        data = self._request("POST", "/api/generate-email", payload=payload, expected=(200, 201))
        if not isinstance(data, dict):
            raise RuntimeError("JoveMail 生成邮箱返回结构异常")
        address = str(data.get("email") or "").strip()
        if not address:
            raise RuntimeError("JoveMail 生成邮箱缺少 email")
        local_part = str(data.get("local_part") or address.partition("@")[0]).strip()
        host = str(data.get("host") or data.get("root_domain") or address.partition("@")[2]).strip()
        return {
            "provider": self.name,
            "provider_ref": self.provider_ref,
            "address": address,
            "mailbox_name": local_part,
            "domain": host,
            "domain_id": data.get("domain_id"),
        }

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        address = str(mailbox.get("address") or "").strip()
        if not address:
            raise RuntimeError("JoveMail 缺少 address")
        data = self._request("GET", "/api/emails/next", params={"email": address})
        if not isinstance(data, dict) or not data.get("has_email"):
            return None
        message = data.get("message")
        if not isinstance(message, dict):
            return None
        text_content = str(message.get("text_content") or "")
        html_content = str(message.get("html_content") or "")
        code = str(message.get("verification_code") or "").strip()
        if code and code not in text_content and code not in html_content:
            text_content = f"{code}\n{text_content}".strip()
        if not text_content and not html_content and code:
            text_content = code
        return {
            "provider": self.name,
            "mailbox": address,
            "message_id": str(message.get("id") or ""),
            "subject": str(message.get("subject") or ""),
            "sender": str(message.get("from_address") or message.get("from_name") or ""),
            "text_content": text_content,
            "html_content": html_content,
            "received_at": _parse_received_at(message.get("created_at") or message.get("timestamp")),
            "to": message.get("recipient"),
            "raw": message,
        }

    def close(self) -> None:
        self.session.close()


class OutlookEmailApiProvider(BaseMailProvider):
    """对接 outlookEmail 管理端的对外 API。

    - GET /api/external/accounts  领取邮箱
    - GET /api/external/emails    拉取邮件（body_preview 足够提取验证码）
    配置项：api_base、api_key；可选 group_id / tag_ids / folder / message_limit。
    不内置任何部署地址。
    """

    name = "outlook_email_api"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        self.label = str(entry.get("label") or self.provider_ref)
        raw_base = str(entry.get("api_base") or "").strip().rstrip("/")
        if not raw_base:
            raise RuntimeError("OutlookEmail API 需要配置 api_base")
        # 允许用户填根地址或 /api 结尾
        if raw_base.lower().endswith("/api"):
            self.api_base = raw_base
        else:
            self.api_base = f"{raw_base}/api"
        self.api_key = str(entry.get("api_key") or "").strip()
        if not self.api_key:
            raise RuntimeError("OutlookEmail API 需要配置 api_key")
        self.group_id = str(entry.get("group_id") or "").strip()
        raw_tags = entry.get("tag_ids")
        if isinstance(raw_tags, list):
            self.tag_ids = [str(item).strip() for item in raw_tags if str(item).strip()]
        else:
            text = str(raw_tags or "").strip()
            self.tag_ids = [part.strip() for part in re.split(r"[\s,]+", text) if part.strip()] if text else []
        self.include_untagged = bool(entry.get("include_untagged"))
        folder = str(entry.get("folder") or "inbox").strip().lower() or "inbox"
        if folder not in {"inbox", "junkemail"}:
            folder = "inbox"
        self.folder = folder
        self.message_limit = max(1, min(50, int(entry.get("message_limit") or 10)))
        self.session = _create_session(conf)
        self.session.headers.update({
            "User-Agent": conf["user_agent"],
            "Accept": "application/json",
            "X-API-Key": self.api_key,
        })
        self._account_cache: list[dict[str, Any]] | None = None

    def _request(self, method: str, path: str, params: dict | None = None, expected: tuple[int, ...] = (200,)):
        resp = self.session.request(
            method.upper(),
            f"{self.api_base}{path}",
            params=params,
            timeout=self.conf["request_timeout"],
        )
        if resp.status_code not in expected:
            raise RuntimeError(
                f"OutlookEmail API 请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}"
            )
        try:
            data = resp.json()
        except Exception as exc:
            raise RuntimeError(f"OutlookEmail API 响应不是 JSON: {method} {path}") from exc
        if isinstance(data, dict) and data.get("success") is False:
            error = data.get("error") or data.get("message") or "unknown"
            if isinstance(error, dict):
                error = error.get("message") or error.get("code") or str(error)
            raise RuntimeError(f"OutlookEmail API 失败: {error}")
        return data

    def _list_accounts(self, *, force: bool = False) -> list[dict[str, Any]]:
        if self._account_cache is not None and not force:
            return self._account_cache
        params: dict[str, Any] = {"limit": 10000, "offset": 0, "sort_by": "created_at", "sort_order": "asc"}
        if self.group_id:
            params["group_id"] = self.group_id
        if self.tag_ids:
            params["tag_ids"] = ",".join(self.tag_ids)
            if self.include_untagged:
                params["include_untagged"] = "true"
        data = self._request("GET", "/external/accounts", params=params)
        accounts = data.get("accounts") if isinstance(data, dict) else None
        items = [item for item in accounts if isinstance(item, dict)] if isinstance(accounts, list) else []
        self._account_cache = items
        return items

    @staticmethod
    def _account_addresses(account: dict[str, Any]) -> list[str]:
        emails: list[str] = []
        primary = str(account.get("email") or "").strip()
        if primary:
            emails.append(primary)
        aliases = account.get("aliases")
        if isinstance(aliases, list):
            for item in aliases:
                text = str(item).strip()
                if text:
                    emails.append(text)
        return emails

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        accounts = self._list_accounts()
        if not accounts:
            raise RuntimeError(f"[{self.label}] OutlookEmail API 账号列表为空，请先在管理端导入邮箱")
        preferred = str(username or "").strip().lower()
        candidates: list[tuple[dict[str, Any], str]] = []
        for account in accounts:
            addresses = self._account_addresses(account)
            if not addresses:
                continue
            if preferred:
                match = next((addr for addr in addresses if addr.lower() == preferred), None)
                if match:
                    candidates.append((account, match))
                continue
            candidates.append((account, addresses[0]))
        if not candidates:
            raise RuntimeError(f"[{self.label}] OutlookEmail API 未找到可用邮箱地址")

        with _outlook_email_api_state_lock:
            store = _load_outlook_email_api_state()
            selected: dict[str, Any] | None = None
            selected_address = ""
            for account, address in candidates:
                if not _outlook_entry_available(store.get(address.lower())):
                    continue
                selected = account
                selected_address = address
                break
            if not selected or not selected_address:
                raise RuntimeError(
                    f"[{self.label}] OutlookEmail API 暂无可用邮箱（远端 {len(accounts)} 个，已用尽或占用），请导入新邮箱或重置池状态"
                )
            store[selected_address.strip().lower()] = {
                "state": "in_use",
                "reason": "",
                "updated_at": datetime.now(timezone.utc).isoformat(),
            }
            _save_outlook_email_api_state(store)
        return {
            "provider": self.name,
            "provider_ref": self.provider_ref,
            "address": selected_address,
            "login_email": str(selected.get("email") or selected_address),
            "account_id": selected.get("id"),
            "label": self.label,
            "aliases": self._account_addresses(selected),
        }

    @staticmethod
    def _normalize_email_item(mailbox: dict[str, Any], item: dict[str, Any]) -> dict[str, Any]:
        body_preview = str(item.get("body_preview") or item.get("bodyPreview") or item.get("preview") or "")
        text_content = str(item.get("text") or item.get("text_content") or item.get("body") or body_preview or "")
        html_raw = item.get("html") or item.get("html_content") or item.get("body_html")
        html_content = str(html_raw) if isinstance(html_raw, str) else ""
        sender = item.get("from") or item.get("sender") or ""
        if isinstance(sender, dict):
            sender = sender.get("address") or sender.get("email") or sender.get("name") or ""
        return {
            "provider": OutlookEmailApiProvider.name,
            "mailbox": str(mailbox.get("address") or ""),
            "message_id": str(item.get("id") or item.get("message_id") or ""),
            "subject": str(item.get("subject") or ""),
            "sender": str(sender or ""),
            "text_content": text_content,
            "html_content": html_content,
            "received_at": _parse_received_at(item.get("date") or item.get("received_at") or item.get("timestamp")),
            "folder": str(item.get("folder") or ""),
            "raw": item,
        }

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        address = str(mailbox.get("address") or mailbox.get("login_email") or "").strip()
        if not address:
            raise RuntimeError("OutlookEmail API 缺少邮箱地址")
        params: dict[str, Any] = {
            "email": address,
            "folder": self.folder,
            "skip": 0,
            "top": self.message_limit,
        }
        data = self._request("GET", "/external/emails", params=params)
        emails = data.get("emails") if isinstance(data, dict) else None
        items = [item for item in emails if isinstance(item, dict)] if isinstance(emails, list) else []
        if not items:
            return None
        items.sort(
            key=lambda value: (
                (_parse_received_at(value.get("date") or value.get("received_at") or value.get("timestamp"))
                 or datetime.fromtimestamp(0, tz=timezone.utc)).timestamp(),
                str(value.get("id") or ""),
            ),
            reverse=True,
        )
        for item in items:
            normalized = self._normalize_email_item(mailbox, item)
            if not normalized["message_id"] and not (normalized["text_content"] or normalized["subject"]):
                continue
            return normalized
        return None

    def close(self) -> None:
        self.session.close()


def _normalize_yyds_api_base(raw: str) -> str:
    """统一 YYDS Mail API 基址，确保以 /v1 结尾。

    接受 https://host 或 https://host/v1。真实接口是 /v1/domains、/v1/accounts；
    只填站点根时会打到前端 HTML，resp.json() 变成 Expecting value...。
    """
    base = str(raw or "").strip().rstrip("/")
    if not base:
        return "https://maliapi.215.im/v1"
    # 去掉重复 /v1 后缀后再补一次，避免 /v1/v1
    while base.lower().endswith("/v1"):
        base = base[:-3].rstrip("/")
    if not base:
        return "https://maliapi.215.im/v1"
    return f"{base}/v1"


class YydsMailProvider(BaseMailProvider):
    name = "yyds_mail"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        self.api_base = _normalize_yyds_api_base(str(entry.get("api_base") or ""))
        self.api_key = str(entry.get("api_key") or "").strip()
        if not self.api_key:
            raise RuntimeError("YYDSMail 需要配置 api_key")
        self.domain = [str(item).strip() for item in (entry.get("domain") or []) if str(item).strip()]
        self.subdomain = str(entry.get("subdomain") or "").strip()
        self.wildcard = bool(entry.get("wildcard"))
        self._remote_domains: list[str] | None = None
        self.session = _create_session(conf)
        self.session.headers.update({"User-Agent": conf["user_agent"], "Accept": "application/json", "Content-Type": "application/json"})

    def _request(self, method: str, path: str, token: str = "", params: dict | None = None, payload: dict | None = None, expected: tuple[int, ...] = (200, 201, 204)):
        headers = {"Authorization": f"Bearer {token}"} if token else {"X-API-Key": self.api_key}
        resp = self.session.request(method.upper(), f"{self.api_base}{path}", headers=headers, params=params, json=payload, timeout=self.conf["request_timeout"])
        if resp.status_code not in expected:
            raise RuntimeError(f"YYDSMail 请求失败: {method} {path}, HTTP {resp.status_code}, body={resp.text[:300]}")
        if resp.status_code == 204:
            return {}
        try:
            data = resp.json()
        except Exception as exc:
            preview = (resp.text or "")[:200].replace("\n", " ")
            raise RuntimeError(
                f"YYDSMail {method} {path} 返回非 JSON；"
                f"请确认类型选 YYDS 且 api_base 指向 YYDS 的 /v1（当前 {self.api_base}），"
                f"body={preview}"
            ) from exc
        if isinstance(data, dict) and data.get("success") is False:
            raise RuntimeError(f"YYDSMail 请求失败: {data.get('errorCode') or data.get('error')}")
        return data.get("data") if isinstance(data, dict) and isinstance(data.get("data"), (dict, list)) else data

    @staticmethod
    def _items(data):
        return data if isinstance(data, list) else data.get("items") or data.get("messages") or data.get("data") or []

    def _fetch_remote_domains(self) -> list[str]:
        """GET /domains：取已验证且 MX 可用的公共域。"""
        if self._remote_domains is not None:
            return self._remote_domains
        data = self._request("GET", "/domains")
        if not isinstance(data, list):
            preview = str(data)[:200]
            raise RuntimeError(
                "YYDSMail /domains 响应不是域名列表；"
                f"请确认 api_base 指向 YYDS 的 /v1（当前 {self.api_base}），body={preview}。"
                "若站点实际是 AHEM，请改用类型 ahem"
            )
        domains: list[str] = []
        for item in data:
            if not isinstance(item, dict):
                continue
            if not item.get("isVerified") or not item.get("isMxValid"):
                continue
            # 有 isPublic 字段时只取公共域（API Key 场景）
            if "isPublic" in item and not item.get("isPublic"):
                continue
            text = str(item.get("domain") or "").strip()
            if text:
                domains.append(text)
        seen: set[str] = set()
        unique: list[str] = []
        for item in domains:
            key = item.lower()
            if key in seen:
                continue
            seen.add(key)
            unique.append(item)
        self._remote_domains = unique
        return unique

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        payload = {"localPart": username or _random_mailbox_name()}
        if self.domain:
            payload["domain"] = _next_domain(self.domain, self.provider_ref, self.channel_id)
        else:
            remote = self._fetch_remote_domains()
            if not remote:
                raise RuntimeError(
                    "YYDSMail 未配置 domain 且 /domains 无可用公共域；"
                    f"api_base={self.api_base}。"
                    "可在「允许域名」手动填写，或检查 API Key / 服务类型是否为 YYDS"
                )
            payload["domain"] = _next_domain(remote, self.provider_ref, self.channel_id)
        if self.subdomain:
            payload["subdomain"] = self.subdomain
        data = self._request("POST", "/accounts/wildcard" if self.wildcard else "/accounts", payload=payload)
        if not isinstance(data, dict):
            raise RuntimeError(f"YYDSMail 建箱返回结构异常: {str(data)[:200]}")
        address = str(data.get("address") or data.get("email") or "").strip()
        token = str(data.get("token") or data.get("temp_token") or data.get("tempToken") or data.get("access_token") or "").strip()
        if not address or not token:
            raise RuntimeError("YYDSMail 缺少 address 或 token")
        return {"provider": self.name, "provider_ref": self.provider_ref, "address": address, "token": token, "account_id": str(data.get("id") or "")}

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        data = self._request("GET", "/messages", token=str(mailbox.get("token") or ""), params={"address": mailbox["address"]})
        messages = [item for item in self._items(data) if isinstance(item, dict)]
        if not messages:
            return None
        item = max(messages, key=lambda value: ((_parse_received_at(value.get("createdAt") or value.get("created_at") or value.get("receivedAt") or value.get("date") or value.get("timestamp")) or datetime.fromtimestamp(0, tz=timezone.utc)).timestamp(), str(value.get("id") or "")))
        message_id = str(item.get("id") or item.get("message_id") or "").strip()
        if message_id:
            item = self._request("GET", f"/messages/{message_id}", token=str(mailbox.get("token") or ""), params={"address": mailbox["address"]})
        text_content, html_content = _extract_content(item)
        sender = item.get("from") or item.get("sender") or ""
        if isinstance(sender, dict):
            sender = sender.get("address") or sender.get("email") or sender.get("name") or ""
        return {"provider": self.name, "mailbox": mailbox["address"], "message_id": message_id, "subject": str(item.get("subject") or ""), "sender": str(sender), "text_content": text_content, "html_content": html_content, "received_at": _parse_received_at(item.get("createdAt") or item.get("created_at") or item.get("receivedAt") or item.get("date") or item.get("timestamp")), "raw": item}

    def close(self) -> None:
        self.session.close()


OUTLOOK_TOKEN_URL = "https://login.microsoftonline.com/common/oauth2/v2.0/token"
OUTLOOK_GRAPH_MESSAGES_URL = "https://graph.microsoft.com/v1.0/me/messages"
OUTLOOK_GRAPH_SCOPE = "offline_access https://graph.microsoft.com/Mail.Read"
OUTLOOK_IMAP_SCOPE = "offline_access https://outlook.office.com/IMAP.AccessAsUser.All"
OUTLOOK_DEFAULT_IMAP_HOST = "outlook.office365.com"


def _is_outlook_scope_denied(error: Exception | str) -> bool:
    text = str(error or "").lower()
    return (
        "aadsts70000" in text
        or ("scope" in text and ("unauthorized" in text or "expired" in text or "grant" in text))
    )


class OutlookTokenError(RuntimeError):
    """refresh_token 换取 access_token 失败（凭据失效/权限不对），与“读邮件失败”区分。"""


class OutlookTokenRateLimitError(OutlookTokenError):
    """Microsoft OAuth 临时限流，不代表 refresh_token 已失效。"""


def _clean_outlook_value(value: str) -> str:
    return str(value or "").replace("﻿", "").replace(" ", " ").strip()


def _mask_outlook_email(email: str) -> str:
    local, sep, domain = str(email or "").partition("@")
    if not sep:
        return "***"
    masked = (local[:2] + "***" + local[-1:]) if len(local) > 2 else (local[:1] + "***")
    return f"{masked}@{domain}"


def _add_outlook_parse_issue(issues: list[dict[str, Any]], line_no: int, reason: str, email: str = "") -> None:
    if len(issues) >= 5:
        return
    issue: dict[str, Any] = {"line": line_no, "reason": reason}
    if email:
        issue["email"] = _mask_outlook_email(email)
    issues.append(issue)


def _parse_outlook_credentials_with_report(text: str) -> tuple[list[dict[str, str]], dict[str, Any]]:
    """解析邮箱池文本，每行格式：email----password----client_id----refresh_token。"""
    credentials: list[dict[str, str]] = []
    seen: set[str] = set()
    report: dict[str, Any] = {
        "raw_lines": 0,
        "non_empty": 0,
        "valid": 0,
        "duplicates": 0,
        "invalid": 0,
        "skipped": 0,
        "issues": [],
    }
    issues = report["issues"]
    for line_no, raw_line in enumerate(str(text or "").splitlines(), start=1):
        report["raw_lines"] += 1
        line = _clean_outlook_value(raw_line)
        if not line:
            continue
        report["non_empty"] += 1
        if "----" not in line:
            report["invalid"] += 1
            _add_outlook_parse_issue(issues, line_no, "缺少 ---- 分隔符")
            continue
        parts = [_clean_outlook_value(part) for part in line.split("----", 3)]
        if len(parts) != 4:
            report["invalid"] += 1
            _add_outlook_parse_issue(issues, line_no, "字段不足")
            continue
        email, password, client_id, refresh_token = parts
        if "@" not in email:
            report["invalid"] += 1
            _add_outlook_parse_issue(issues, line_no, "邮箱格式不正确", email)
            continue
        if not client_id:
            report["invalid"] += 1
            _add_outlook_parse_issue(issues, line_no, "缺少 client_id", email)
            continue
        if not refresh_token:
            report["invalid"] += 1
            _add_outlook_parse_issue(issues, line_no, "缺少 refresh_token", email)
            continue
        key = email.lower()
        if key in seen:
            report["duplicates"] += 1
            _add_outlook_parse_issue(issues, line_no, "重复邮箱，已合并", email)
            continue
        seen.add(key)
        credentials.append({"email": email, "password": password, "client_id": client_id, "refresh_token": refresh_token})
    report["valid"] = len(credentials)
    report["skipped"] = int(report["duplicates"]) + int(report["invalid"])
    return credentials, report


def parse_outlook_credentials(text: str) -> list[dict[str, str]]:
    return _parse_outlook_credentials_with_report(text)[0]


def inspect_outlook_credentials(text: str) -> dict[str, Any]:
    return _parse_outlook_credentials_with_report(text)[1]


def _normalize_bool(value: Any, default: bool = False) -> bool:
    if value is None:
        return default
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return value != 0
    text = str(value).strip().lower()
    if text in {"1", "true", "yes", "on", "y"}:
        return True
    if text in {"0", "false", "no", "off", "n"}:
        return False
    return default


def _normalize_int(value: Any, default: int = 0, minimum: int | None = None, maximum: int | None = None) -> int:
    try:
        result = int(value)
    except (TypeError, ValueError):
        result = default
    if minimum is not None:
        result = max(minimum, result)
    if maximum is not None:
        result = min(maximum, result)
    return result


def outlook_alias_supported(email: str) -> bool:
    _, sep, domain = str(email or "").strip().lower().partition("@")
    if not sep:
        return False
    return (
        domain == "outlook.com"
        or domain == "hotmail.com"
        or domain == "live.com"
        or domain == "msn.com"
        or domain.startswith("hotmail.")
        or domain.startswith("outlook.")
    )


def outlook_alias_address(email: str, tag: str) -> str:
    local, sep, domain = str(email or "").strip().partition("@")
    if not sep:
        return email
    base_local = local.split("+", 1)[0]
    return f"{base_local}+{tag}@{domain}"


def outlook_alias_tag(prefix: str, index: int) -> str:
    clean_prefix = re.sub(r"[^A-Za-z0-9._-]+", "", str(prefix or "").strip()) or "c2api"
    return f"{clean_prefix}{index}"


def expand_outlook_aliases(credentials: list[dict[str, str]], entry: dict | None = None) -> list[dict[str, str]]:
    source = entry if isinstance(entry, dict) else {}
    enabled = _normalize_bool(source.get("alias_enabled"), False)
    per_email = _normalize_int(source.get("alias_per_email"), 0, 0, 200)
    include_original = _normalize_bool(source.get("alias_include_original"), True)
    prefix = str(source.get("alias_prefix") or "c2api").strip() or "c2api"
    if not enabled or per_email <= 0:
        return credentials

    expanded: list[dict[str, str]] = []
    seen: set[str] = set()
    for credential in credentials:
        original = str(credential.get("login_email") or credential.get("email") or "").strip()
        if include_original and credential.get("email"):
            key = str(credential["email"]).strip().lower()
            if key not in seen:
                expanded.append(dict(credential))
                seen.add(key)
        if not outlook_alias_supported(original):
            continue
        for index in range(1, per_email + 1):
            alias_email = outlook_alias_address(original, outlook_alias_tag(prefix, index))
            key = alias_email.lower()
            if key in seen:
                continue
            expanded.append({
                **credential,
                "email": alias_email,
                "login_email": original,
                "alias_of": original,
            })
            seen.add(key)
    return expanded


def _is_outlook_token_rate_limited(status_code: int, detail: str) -> bool:
    text = str(detail or "").lower()
    return status_code == 429 or "aadsts90055" in text or "excessive request rate" in text


def _retry_after_seconds(resp: Any, fallback: float) -> float:
    value = ""
    try:
        value = str(resp.headers.get("Retry-After") or "").strip()
    except Exception:
        value = ""
    if value:
        try:
            return max(0.5, min(30.0, float(value)))
        except ValueError:
            pass
    return fallback


def _normalize_outlook_pool(value: Any, entry: dict | None = None) -> list[dict[str, str]]:
    """邮箱池既支持纯文本，也支持对象列表；按 provider 配置展开 Outlook 加号别名。"""
    source = entry if isinstance(entry, dict) else {}
    items: list[dict[str, str]] = []
    if isinstance(value, str):
        items = parse_outlook_credentials(value)
    elif isinstance(value, list):
        for item in value:
            if isinstance(item, str):
                items.extend(parse_outlook_credentials(item))
            elif isinstance(item, dict):
                email = _clean_outlook_value(item.get("email") or item.get("address") or "")
                client_id = _clean_outlook_value(item.get("client_id") or "")
                refresh_token = _clean_outlook_value(item.get("refresh_token") or "")
                if "@" in email and client_id and refresh_token:
                    login_email = _clean_outlook_value(item.get("login_email") or item.get("alias_of") or email)
                    payload = {
                        "email": email,
                        "password": _clean_outlook_value(item.get("password") or ""),
                        "client_id": client_id,
                        "refresh_token": refresh_token,
                    }
                    if login_email and login_email != email:
                        payload["login_email"] = login_email
                        payload["alias_of"] = _clean_outlook_value(item.get("alias_of") or login_email)
                    items.append(payload)
    return expand_outlook_aliases(items, source)


class OutlookTokenProvider(BaseMailProvider):
    """使用 refresh_token 读取 Outlook/Hotmail 邮箱验证码。

    邮箱池在应用配置里维护（mailboxes 字段，每行 email----password----client_id----refresh_token），
    create_mailbox() 从池中取下一个未使用的邮箱，wait_for_code() 用 refresh_token 换取 access_token
    后通过 Graph/IMAP 读取最新邮件。
    """

    name = "outlook_token"

    def __init__(self, entry: dict, conf: dict):
        super().__init__(conf, str(entry.get("provider_ref") or ""))
        self.label = str(entry.get("label") or self.provider_ref)
        self.pool = _normalize_outlook_pool(entry.get("mailboxes") or entry.get("pool"), entry)
        self.mode = str(entry.get("mode") or "auto").strip().lower() or "auto"
        if self.mode not in {"graph", "imap", "auto"}:
            self.mode = "auto"
        self.imap_host = str(entry.get("imap_host") or OUTLOOK_DEFAULT_IMAP_HOST).strip() or OUTLOOK_DEFAULT_IMAP_HOST
        self.message_limit = max(1, int(entry.get("message_limit") or 10))
        self.session = _create_session(conf)

    def close(self) -> None:
        self.session.close()

    def _exchange_refresh_token(self, client_id: str, refresh_token: str, scope: str) -> str:
        max_attempts = 3
        last_detail = ""
        last_status = 0
        for attempt in range(max_attempts):
            resp = self.session.post(
                OUTLOOK_TOKEN_URL,
                data={"client_id": client_id, "grant_type": "refresh_token", "refresh_token": refresh_token, "scope": scope},
                headers={"Content-Type": "application/x-www-form-urlencoded", "User-Agent": self.conf["user_agent"]},
                timeout=self.conf["request_timeout"],
            )
            try:
                data = resp.json()
            except Exception:
                data = {}
            if resp.status_code == 200:
                access_token = str(data.get("access_token") or "").strip()
                if not access_token:
                    raise OutlookTokenError("OutlookToken 刷新响应缺少 access_token")
                return access_token

            detail = str(data.get("error_description") or data.get("error") or resp.text[:300])
            last_detail = detail
            last_status = int(resp.status_code)
            if _is_outlook_token_rate_limited(last_status, detail) and attempt < max_attempts - 1:
                delay = _retry_after_seconds(resp, 1.5 * (attempt + 1) + random.uniform(0.5, 1.5))
                time.sleep(delay)
                continue
            if _is_outlook_token_rate_limited(last_status, detail):
                raise OutlookTokenRateLimitError(f"OutlookToken 刷新被 Microsoft 限流: HTTP {last_status}, {detail}")
            raise OutlookTokenError(f"OutlookToken 刷新失败: HTTP {last_status}, {detail}")
        raise OutlookTokenRateLimitError(f"OutlookToken 刷新被 Microsoft 限流: HTTP {last_status}, {last_detail}")

    def _access_token(self, mailbox: dict[str, Any], client_id: str, refresh_token: str, scope: str) -> str:
        """缓存 access_token 复用：避免 wait_for_code 轮询时每次都换 token 触发限流。"""
        cache = mailbox.get("_outlook_token_cache")
        if not isinstance(cache, dict):
            cache = {}
            mailbox["_outlook_token_cache"] = cache
        cached = cache.get(scope)
        if isinstance(cached, tuple) and len(cached) == 2 and time.monotonic() < cached[1]:
            return str(cached[0])
        token = self._exchange_refresh_token(client_id, refresh_token, scope)
        cache[scope] = (token, time.monotonic() + 600)
        return token

    def create_mailbox(self, username: str | None = None) -> dict[str, Any]:
        if not self.pool:
            raise RuntimeError("OutlookToken 邮箱池为空，请在邮箱配置中导入 email----password----client_id----refresh_token")
        with _outlook_token_state_lock:
            store = _load_outlook_token_state()
            credential = next((item for item in self.pool if _outlook_credential_available(store, item)), None)
            if credential is None:
                raise RuntimeError(f"[{self.label}] OutlookToken 邮箱池暂无可用邮箱（共 {len(self.pool)} 个，已用尽或全部占用/失效），请导入新邮箱或重置池状态")
            store[credential["email"].strip().lower()] = {"state": "in_use", "reason": "", "updated_at": datetime.now(timezone.utc).isoformat()}
            _save_outlook_token_state(store)
        return {
            "provider": self.name,
            "provider_ref": self.provider_ref,
            "address": credential["email"],
            "login_email": credential.get("login_email") or credential["email"],
            "alias_of": credential.get("alias_of", ""),
            "label": self.label,
            "password": credential.get("password", ""),
            "client_id": credential["client_id"],
            "refresh_token": credential["refresh_token"],
        }

    def _read_graph(self, access_token: str) -> list[dict[str, Any]]:
        resp = self.session.get(
            OUTLOOK_GRAPH_MESSAGES_URL,
            headers={"Authorization": f"Bearer {access_token}", "Accept": "application/json", "User-Agent": self.conf["user_agent"]},
            params={"$top": self.message_limit, "$orderby": "receivedDateTime desc", "$select": "subject,receivedDateTime,from,toRecipients,ccRecipients,body,bodyPreview"},
            timeout=self.conf["request_timeout"],
        )
        try:
            data = resp.json()
        except Exception:
            data = {}
        if resp.status_code != 200:
            detail = data.get("error", {}).get("message") if isinstance(data.get("error"), dict) else resp.text[:300]
            raise RuntimeError(f"OutlookToken Graph 失败: HTTP {resp.status_code}, {detail}")
        items = data.get("value") if isinstance(data, dict) else None
        return [item for item in items if isinstance(item, dict)] if isinstance(items, list) else []

    @staticmethod
    def _graph_sender(message: dict[str, Any]) -> str:
        sender = message.get("from") or {}
        if isinstance(sender, dict):
            address = sender.get("emailAddress") or {}
            if isinstance(address, dict):
                return str(address.get("address") or address.get("name") or "")
        return ""

    @staticmethod
    def _graph_recipients(message: dict[str, Any]) -> list[str]:
        recipients: list[str] = []
        for key in ("toRecipients", "ccRecipients"):
            values = message.get(key)
            if not isinstance(values, list):
                continue
            for item in values:
                address = item.get("emailAddress") if isinstance(item, dict) and isinstance(item.get("emailAddress"), dict) else {}
                value = str(address.get("address") or address.get("name") or "").strip()
                if value:
                    recipients.append(value)
        return recipients

    def _normalize_graph_item(self, mailbox: dict[str, Any], item: dict[str, Any]) -> dict[str, Any]:
        body = item.get("body") if isinstance(item.get("body"), dict) else {}
        content_type = str(body.get("contentType") or "").lower()
        content = str(body.get("content") or "")
        text_content = content if content_type != "html" else str(item.get("bodyPreview") or "")
        html_content = content if content_type == "html" else ""
        return {
            "provider": self.name,
            "mailbox": mailbox["address"],
            "message_id": str(item.get("id") or ""),
            "subject": str(item.get("subject") or ""),
            "sender": self._graph_sender(item),
            "to": self._graph_recipients(item),
            "text_content": text_content,
            "html_content": html_content,
            "received_at": _parse_received_at(item.get("receivedDateTime")),
            "raw": item,
        }

    def _graph_messages(self, mailbox: dict[str, Any], access_token: str) -> list[dict[str, Any]]:
        """返回最近 N 封邮件（Graph 已按 receivedDateTime desc 排序，最新在前）。"""
        return [self._normalize_graph_item(mailbox, item) for item in self._read_graph(access_token)]

    def _imap_messages(self, mailbox: dict[str, Any], access_token: str) -> list[dict[str, Any]]:
        """返回最近 N 封邮件，最新在前。"""
        auth_string = f"user={mailbox.get('login_email') or mailbox['address']}\x01auth=Bearer {access_token}\x01\x01"
        imap = imaplib.IMAP4_SSL(self.imap_host)
        try:
            imap.authenticate("XOAUTH2", lambda _: auth_string.encode("utf-8"))
            status, _ = imap.select("INBOX", readonly=True)
            if status != "OK":
                raise RuntimeError("OutlookToken IMAP select INBOX 失败")
            status, data = imap.uid("search", None, "ALL")
            if status != "OK" or not data or not data[0]:
                return []
            uids = data[0].split()[-self.message_limit :]
            messages: list[dict[str, Any]] = []
            for uid in reversed(uids):  # 最新在前
                status, fetched = imap.uid("fetch", uid, "(INTERNALDATE RFC822)")
                if status != "OK":
                    continue
                raw_payload = b""
                internal_received = None
                for part in fetched:
                    if not (isinstance(part, tuple) and isinstance(part[1], bytes)):
                        continue
                    meta = part[0].decode("utf-8", "replace") if isinstance(part[0], bytes) else str(part[0])
                    match = re.search(r'INTERNALDATE "([^"]+)"', meta)
                    if match:
                        try:
                            parsed = imaplib.Internaldate2tuple(b'INTERNALDATE "' + match.group(1).encode() + b'"')
                            if parsed:
                                internal_received = datetime.fromtimestamp(time.mktime(parsed), tz=timezone.utc)
                        except Exception:
                            internal_received = None
                    raw_payload = part[1]
                    break
                if raw_payload:
                    messages.append(self._parse_imap_message(mailbox, raw_payload, internal_received))
            return messages
        finally:
            try:
                imap.logout()
            except Exception:
                pass

    def _parse_imap_message(self, mailbox: dict[str, Any], raw: bytes, internal_received: datetime | None = None) -> dict[str, Any]:
        message = message_from_bytes(raw, policy=policy.default)
        try:
            received = internal_received or _parse_received_at(parsedate_to_datetime(str(message.get("Date") or "")))
        except Exception:
            received = internal_received
        plain: list[str] = []
        html: list[str] = []
        for part in (message.walk() if message.is_multipart() else [message]):
            if part.get_content_maintype() == "multipart":
                continue
            try:
                payload = part.get_content()
            except Exception:
                continue
            if not payload:
                continue
            if part.get_content_type() == "text/html":
                html.append(str(payload))
            else:
                plain.append(str(payload))

        def _decode(value: str | None) -> str:
            if not value:
                return ""
            try:
                return str(make_header(decode_header(value)))
            except Exception:
                return value

        return {
            "provider": self.name,
            "mailbox": mailbox["address"],
            "message_id": _decode(str(message.get("Message-ID") or "")),
            "subject": _decode(str(message.get("Subject") or "")),
            "sender": _decode(str(message.get("From") or "")),
            "to": _decode(str(message.get("To") or "")),
            "delivered_to": _decode(str(message.get("Delivered-To") or "")),
            "x_forwarded_to": _decode(str(message.get("X-Forwarded-To") or "")),
            "x_original_to": _decode(str(message.get("X-Original-To") or "")),
            "text_content": "\n".join(plain).strip(),
            "html_content": "\n".join(html).strip(),
            "received_at": received,
            "raw": None,
        }

    def fetch_recent_messages(self, mailbox: dict[str, Any]) -> list[dict[str, Any]]:
        """拉取最近 N 封邮件（最新在前），供 wait_for_code 逐封扫描验证码。"""
        client_id = str(mailbox.get("client_id") or "").strip()
        refresh_token = str(mailbox.get("refresh_token") or "").strip()
        if not client_id or not refresh_token:
            raise RuntimeError("OutlookToken mailbox 缺少 client_id 或 refresh_token")
        errors: list[str] = []
        graph_error: Exception | None = None
        if self.mode in {"graph", "auto"}:
            try:
                access_token = self._access_token(mailbox, client_id, refresh_token, OUTLOOK_GRAPH_SCOPE)
                return self._graph_messages(mailbox, access_token)
            except Exception as error:
                graph_error = error
                if self.mode == "graph" and not _is_outlook_scope_denied(error):
                    raise
                errors.append(f"graph: {error}")
        should_try_imap = self.mode in {"imap", "auto"} or (
            self.mode == "graph" and graph_error is not None and _is_outlook_scope_denied(graph_error)
        )
        if should_try_imap:
            try:
                access_token = self._access_token(mailbox, client_id, refresh_token, OUTLOOK_IMAP_SCOPE)
                return self._imap_messages(mailbox, access_token)
            except Exception as error:
                if self.mode == "imap":
                    raise
                errors.append(f"imap: {error}")
                if self.mode == "graph":
                    raise RuntimeError("; ".join(errors)) from error
        if errors:
            raise RuntimeError("; ".join(errors))
        return []

    def fetch_latest_message(self, mailbox: dict[str, Any]) -> dict[str, Any] | None:
        messages = self.fetch_recent_messages(mailbox)
        return messages[0] if messages else None

    def wait_for_code(self, mailbox: dict[str, Any]) -> str | None:
        """轮询时遍历最近 N 封邮件，逐封提取验证码，避免最新一封是广告/安全提醒时错过验证码。

        时间边界（_code_not_before / _received_after）统一走 _message_before_code_boundary。
        """
        seen_value = mailbox.setdefault("_seen_code_message_refs", [])
        if not isinstance(seen_value, list):
            seen_value = []
            mailbox["_seen_code_message_refs"] = seen_value
        seen_refs = {str(item) for item in seen_value}

        deadline = time.monotonic() + self.conf["wait_timeout"]
        target_address = str(mailbox.get("address") or "").strip()
        while time.monotonic() < deadline:
            for message in self.fetch_recent_messages(mailbox):
                if _message_before_code_boundary(mailbox, message):
                    continue
                if target_address and not _message_matches_email(message, target_address):
                    continue
                ref = _message_tracking_ref(message)
                if ref in seen_refs:
                    continue
                code = _extract_code(message)
                if code:
                    seen_value.append(ref)
                    return code
                seen_refs.add(ref)
            time.sleep(max(0.2, self.conf["wait_interval"]))
        return None


def _provider_content_fingerprint(item: dict) -> str:
    """无稳定 id 时按内容指纹生成 provider_ref，避免列表重排导致 ban 键漂移。"""
    domains = item.get("domain") if item.get("domain") is not None else item.get("cf_domain")
    if isinstance(domains, str):
        domain_list = [domains]
    elif isinstance(domains, list):
        domain_list = domains
    else:
        domain_list = []
    dom_s = ",".join(sorted(str(d).strip().lower() for d in domain_list if str(d).strip()))

    sub = item.get("subdomain")
    if isinstance(sub, str):
        sub_list = [sub]
    elif isinstance(sub, list):
        sub_list = sub
    else:
        sub_list = []
    sub_s = ",".join(sorted(str(s).strip().lower() for s in sub_list if str(s).strip()))

    parts = [
        str(item.get("type") or "").strip().lower(),
        str(item.get("label") or "").strip().lower(),
        str(item.get("api_base") or item.get("cf_api_base") or "").strip().lower().rstrip("/"),
        str(item.get("default_domain") or "").strip().lower(),
        dom_s,
        sub_s,
        str(item.get("admin_email") or "").strip().lower(),
        str(item.get("key_mode") or "").strip().lower(),
        str(item.get("email_prefix") or "").strip().lower(),
        str(item.get("cf_auth_mode") or "").strip().lower(),
    ]
    return hashlib.sha1("\n".join(parts).encode("utf-8")).hexdigest()[:12]


def build_provider_ref(item: dict, idx: int | None = None) -> str:
    """
    构造 provider_ref：
    - 有 id/provider_id → type:id
    - 否则 → type~content_fingerprint（与列表下标无关）
    idx 仅保留兼容旧调用签名，不再参与键生成。
    """
    del idx  # 兼容旧签名，显式不使用下标
    ptype = str(item.get("type") or "").strip() or "unknown"
    stable_id = str(item.get("id") or item.get("provider_id") or "").strip()
    if stable_id:
        return f"{ptype}:{stable_id}"
    return f"{ptype}~{_provider_content_fingerprint(item)}"


def _entries(mail_config: dict) -> list[dict]:
    result: list[dict] = []
    counters: dict[str, int] = {}
    for item in mail_config["providers"]:
        idx = len(result) + 1
        t = item.get("type", "")
        cnt = counters.get(t, 0) + 1
        counters[t] = cnt
        label = f"DDG-{cnt}" if t == "ddg_mail" else f"{t}#{idx}"
        provider_ref = build_provider_ref(item, idx)
        result.append({**item, "provider_ref": provider_ref, "label": label})
    return result


def _normalize_channel_id(channel_id: str | None) -> str:
    value = str(channel_id or "").strip().lower()
    return value or "chatgpt"


def _mailbox_key(mailbox: dict | str | None) -> str:
    if isinstance(mailbox, dict):
        return str(mailbox.get("address") or mailbox.get("email") or "").strip().lower()
    return str(mailbox or "").strip().lower()


def _purge_stale_in_use(now: float | None = None) -> None:
    """回收超时未释放的进程内占用（须在 _in_use_lock 内调用）。"""
    ts_now = time.time() if now is None else now
    stale = [key for key, (_, claimed_at) in _in_use.items() if ts_now - float(claimed_at) > MAILBOX_IN_USE_STALE_SECONDS]
    for key in stale:
        _in_use.pop(key, None)


def _claim_mailbox(mailbox: dict, channel_id: str) -> bool:
    """登记邮箱占用；已被其它任务占用且未超时则返回 False。"""
    key = _mailbox_key(mailbox)
    if not key:
        return True
    cid = _normalize_channel_id(channel_id)
    now = time.time()
    with _in_use_lock:
        _purge_stale_in_use(now)
        if key in _in_use:
            return False
        _in_use[key] = (cid, now)
        mailbox["_in_use_claimed"] = True
        mailbox["_channel_id"] = cid
        return True


def _release_in_use(mailbox: dict | str | None) -> None:
    """释放进程内邮箱占用。

    仅当本任务曾成功 claim（mailbox 带 _in_use_claimed）时才 pop，
    避免建箱后 claim 失败时误清其它渠道的锁。
    """
    key = _mailbox_key(mailbox)
    if not key:
        return
    if isinstance(mailbox, dict) and not mailbox.get("_in_use_claimed"):
        return
    with _in_use_lock:
        _in_use.pop(key, None)
    if isinstance(mailbox, dict):
        mailbox.pop("_in_use_claimed", None)


def _schedule_enabled_for_channel(entry: dict, channel_id: str) -> bool:
    """schedule_enable 支持 bool（全渠道）与 dict[channel]=bool（按渠道）。"""
    se = entry.get("schedule_enable")
    if se is None:
        se = entry.get("enable_scheduled")
    if isinstance(se, dict):
        return bool(se.get(_normalize_channel_id(channel_id), False))
    return bool(se)


def _channel_enabled_for_enable(entry: dict, channel_id: str) -> bool:
    """enable 支持 bool（全渠道）与 dict[channel]=bool（按渠道）。"""
    enable = entry.get("enable")
    if isinstance(enable, dict):
        return bool(enable.get(_normalize_channel_id(channel_id), False))
    return bool(enable)


def _enabled_entries(mail_config: dict, purpose: str = "daily", channel_id: str = "chatgpt") -> list[dict]:
    purpose = "schedule" if str(purpose or "").strip().lower() == "schedule" else "daily"
    entries = _entries(mail_config)
    if purpose == "schedule":
        items = [item for item in entries if _schedule_enabled_for_channel(item, channel_id)]
        if not items:
            raise RuntimeError("mail.providers 没有勾选「定时参与」的 provider")
        return items
    items = [item for item in entries if _channel_enabled_for_enable(item, channel_id)]
    if not items:
        raise RuntimeError("mail.providers 没有启用的 provider")
    return items


def _next_entry(mail_config: dict, purpose: str = "daily", channel_id: str = "chatgpt") -> dict:
    global provider_index
    items = _enabled_entries(mail_config, purpose, channel_id=channel_id)
    if len(items) == 1:
        return dict(items[0])
    with provider_lock:
        value = dict(items[provider_index % len(items)])
        provider_index = (provider_index + 1) % len(items)
        return value


def _create_provider(
    mail_config: dict,
    provider: str = "",
    provider_ref: str = "",
    purpose: str = "daily",
    channel_id: str = "chatgpt",
) -> BaseMailProvider:
    channel = _normalize_channel_id(channel_id)
    entry = next((dict(item) for item in _entries(mail_config) if provider_ref and item["provider_ref"] == provider_ref), None)
    entry = entry or next(
        (
            dict(item)
            for item in _enabled_entries(mail_config, purpose, channel_id=channel)
            if provider and item["type"] == provider
        ),
        None,
    ) or _next_entry(mail_config, purpose, channel_id=channel)
    conf = _config(mail_config)
    if entry["type"] == "cloudmail_gen":
        inst = CloudMailGenProvider(entry, conf)
    elif entry["type"] == "cloudflare_temp_email":
        inst = CloudflareTempMailProvider(entry, conf)
    elif entry["type"] == "ddg_mail":
        inst = DDGMailProvider(entry, conf)
    elif entry["type"] == "tempmail_lol":
        inst = TempMailLolProvider(entry, conf)
    elif entry["type"] == "duckmail":
        inst = DuckMailProvider(entry, conf)
    elif entry["type"] == "gptmail":
        inst = GptMailProvider(entry, conf)
    elif entry["type"] == "moemail":
        inst = MoEmailProvider(entry, conf)
    elif entry["type"] == "inbucket":
        inst = InbucketMailProvider(entry, conf)
    elif entry["type"] == "ahem":
        inst = AhemMailProvider(entry, conf)
    elif entry["type"] == "jovemail":
        inst = JoveMailProvider(entry, conf)
    elif entry["type"] == "outlook_email_api":
        inst = OutlookEmailApiProvider(entry, conf)
    elif entry["type"] == "yyds_mail":
        inst = YydsMailProvider(entry, conf)
    elif entry["type"] == "outlook_token":
        inst = OutlookTokenProvider(entry, conf)
    else:
        raise RuntimeError(f"不支持的 mail.provider: {entry['type']}")
    inst.channel_id = channel
    return inst


def create_mailbox(
    mail_config: dict,
    username: str | None = None,
    purpose: str = "daily",
    *,
    channel_id: str = "chatgpt",
) -> dict:
    channel = _normalize_channel_id(channel_id)
    enabled = _enabled_entries(mail_config, purpose, channel_id=channel)
    # 同 provider 可能多次建出不同邮箱；互斥命中时允许继续重试
    max_attempts = max(len(enabled) * 3, 3)
    tried: set[str] = set()
    last_error = ""
    for _ in range(max_attempts):
        provider = _create_provider(mail_config, purpose=purpose, channel_id=channel)
        provider_key = f"{provider.name}#{provider.provider_ref}"
        # 建箱成功后若因 ban / 异常 / 互斥冲突放弃，必须 release，避免 Outlook 等 in_use 永久占用
        mailbox: dict[str, Any] | None = None
        keep_mailbox = False
        try:
            # 仅在「provider 级硬失败」后跳过；邮箱互斥冲突不计入 tried
            if provider_key in tried:
                continue
            mailbox = provider.create_mailbox(username)
            # 成功建箱后再校验域名是否已拉黑（覆盖远端随机域 / 默认域）
            address = str(mailbox.get("address") or "").strip()
            domain = address.rsplit("@", 1)[-1].strip() if "@" in address else ""
            provider_ref = str(mailbox.get("provider_ref") or provider.provider_ref or "").strip()
            provider_type = str(mailbox.get("provider") or provider.name or "").strip()
            if domain and provider_ref:
                try:
                    from services.register.domain_blacklist import is_banned, is_excluded_provider

                    if not is_excluded_provider(provider_type=provider_type, provider_ref=provider_ref) and is_banned(
                        provider_ref, domain, channel_id=channel
                    ):
                        last_error = f"域名已拉黑: {domain}"
                        tried.add(provider_key)
                        continue
                except RuntimeError as ban_err:
                    last_error = str(ban_err)
                    if "域名已拉黑" in last_error:
                        tried.add(provider_key)
                        continue
                    raise
                except Exception as exc:
                    last_error = f"域名已拉黑: 黑名单检查失败 ({exc})"
                    tried.add(provider_key)
                    continue
            # 进程内互斥：同一邮箱同一时间只服务一个渠道/任务
            if not _claim_mailbox(mailbox, channel):
                last_error = f"邮箱占用中: {address}"
                continue
            mailbox["_code_not_before"] = datetime.now(timezone.utc)
            keep_mailbox = True
            return mailbox
        except RuntimeError as error:
            last_error = str(error)
            # DDG 日上限 / 域名拉黑：换下一个 provider 继续试
            if "DDG日上限已达" not in last_error and "域名已拉黑" not in last_error:
                raise
            tried.add(provider_key)
        finally:
            if mailbox is not None and not keep_mailbox:
                try:
                    release_mailbox(mailbox)
                except Exception:
                    pass
            provider.close()
    raise RuntimeError(last_error or "所有启用的邮箱提供商均无法创建邮箱")


def wait_for_code(mail_config: dict, mailbox: dict) -> str | None:
    channel = str(mailbox.get("_channel_id") or mailbox.get("channel_id") or "chatgpt")
    provider = _create_provider(
        mail_config,
        str(mailbox.get("provider") or ""),
        str(mailbox.get("provider_ref") or ""),
        channel_id=channel,
    )
    try:
        return provider.wait_for_code(mailbox)
    finally:
        provider.close()


def wait_for_message(
    mail_config: dict,
    mailbox: dict,
    on_message: Callable[[dict[str, Any]], ResultT | None],
) -> ResultT | None:
    """等待一封新邮件并交由 ``on_message`` 提取结果。

    ``wait_for_code`` 只认 6 位数字码；需要从邮件正文/链接提取结果
    （如 igly 的邮箱验证链接）时用它。跳过建箱前旧信与已处理过的新信
    （复用 ``_seen_code_message_refs`` 去重），与 wait_for_code 语义一致。
    """
    channel = str(mailbox.get("_channel_id") or mailbox.get("channel_id") or "chatgpt")
    provider = _create_provider(
        mail_config,
        str(mailbox.get("provider") or ""),
        str(mailbox.get("provider_ref") or ""),
        channel_id=channel,
    )
    try:
        seen_value = mailbox.setdefault("_seen_code_message_refs", [])
        if not isinstance(seen_value, list):
            seen_value = []
            mailbox["_seen_code_message_refs"] = seen_value
        seen_refs = {str(item) for item in seen_value}

        def extract_unseen(message: dict[str, Any]) -> ResultT | None:
            if _message_before_code_boundary(mailbox, message):
                return None
            ref = _message_tracking_ref(message)
            if ref in seen_refs:
                return None
            result = on_message(message)
            if result is not None:
                seen_value.append(ref)
                seen_refs.add(ref)
            return result

        return provider.wait_for(mailbox, extract_unseen)
    finally:
        provider.close()


def mark_mailbox_result(mailbox: dict, *, success: bool, error: Exception | str | None = None) -> None:
    """注册流程结束后更新邮箱池状态。

    outlook_token / outlook_email_api：成功标记 used；失败时
    - token 类失效标记 token_invalid
    - 登录态问题标记 login_required
    - 其余失败标记 failed（可重试但不会自动再次领用）
    无论成功失败都释放进程内互斥占用。
    """
    try:
        provider_name = str(mailbox.get("provider") or "")
        address = str(mailbox.get("address") or "").strip()
        if not address:
            return

        if provider_name == OutlookEmailApiProvider.name:
            if success:
                _set_outlook_email_api_state(address, "used")
                return
            reason = redact_auth_diagnostic(error)
            if "401" in reason or "403" in reason or "API Key" in reason or "api key" in reason.lower():
                _set_outlook_email_api_state(address, "token_invalid", reason[:300])
            else:
                _set_outlook_email_api_state(address, "failed", reason[:300])
            return

        if provider_name != OutlookTokenProvider.name:
            return
        if success:
            _set_outlook_token_state(address, "used")
            return
        reason = redact_auth_diagnostic(error)
        if isinstance(error, OutlookTokenRateLimitError) or "AADSTS90055" in reason or "HTTP 429" in reason or "Microsoft 限流" in reason:
            _set_outlook_token_state(address, "failed", reason[:300])
        elif isinstance(error, OutlookTokenError) or "OutlookToken 刷新失败" in reason or "access_token" in reason:
            _set_outlook_token_state(address, "token_invalid", reason[:300])
            login_email = str(mailbox.get("login_email") or mailbox.get("alias_of") or "").strip()
            if login_email and login_email.lower() != address.lower():
                _set_outlook_token_state(login_email, "token_invalid", reason[:300])
        elif "登录流" in reason or "login flow" in reason or "login_required" in reason:
            _set_outlook_token_state(address, "login_required", reason[:300])
            login_email = str(mailbox.get("login_email") or mailbox.get("alias_of") or "").strip()
            if login_email and login_email.lower() != address.lower():
                _set_outlook_token_state(login_email, "login_required", reason[:300])
        else:
            _set_outlook_token_state(address, "failed", reason[:300])
    finally:
        # 成功/失败都释放进程内互斥，避免多渠道抢同一邮箱
        _release_in_use(mailbox)


def release_mailbox(mailbox: dict) -> None:
    """把占用中的邮箱释放回未使用（流程主动放弃且未消费验证码时）。"""
    try:
        provider_name = str(mailbox.get("provider") or "")
        address = str(mailbox.get("address") or "")
        if provider_name == OutlookEmailApiProvider.name:
            _release_outlook_email_api_state(address)
            return
        if provider_name != OutlookTokenProvider.name:
            return
        _release_outlook_token_state(address)
    finally:
        _release_in_use(mailbox)


def get_existing_mailbox(mail_config: dict, email: str) -> dict:
    """通过管理员密码获取已有邮箱地址的 JWT，用于查询邮件。"""
    enabled = _enabled_entries(mail_config)
    tried: set[str] = set()
    last_error = ""
    for _ in range(len(enabled)):
        provider = _create_provider(mail_config)
        provider_key = f"{provider.name}#{provider.provider_ref}"
        try:
            if provider_key in tried:
                continue
            tried.add(provider_key)
            if hasattr(provider, "get_existing_mailbox"):
                mailbox = provider.get_existing_mailbox(email)
                return mailbox
            else:
                raise RuntimeError(f"邮箱提供商 {provider.name} 不支持查询已有邮箱")
        except RuntimeError as error:
            last_error = str(error)
            if "DDG日上限已达" not in last_error:
                raise
        finally:
            provider.close()
    raise RuntimeError(last_error or "所有启用的邮箱提供商均无法查询已有邮箱")
