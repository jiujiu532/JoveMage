"""piccreator.ai 注册机：signup-policy → sign-up/email → get-session → 落库 source_type=piccreator。

与 vivify/igly 差异：
  - 无 OTP / 无邮箱验证，注册即得 session（better-auth）。
  - Turnstile 为自适应闸门：``GET /api/auth/signup-policy`` 返回
    ``turnstileRequired=false``（curl/curl_cffi 当前放行）时直接
    curl_cffi 调 ``POST /api/auth/sign-up/email``；翻转为 true 时用
    solver ``execute`` 兜底（token 经 **header** ``X-Turnstile-Token`` 注入）。
  - 新号 credits=0（导航栏 "20" 是未登录营销默认值），签到被 REWARD_BLOCKED 拦截。

依赖 SharedRegisterRuntime / mail_provider / account_service，与 vivify/igly 一致。
"""

from __future__ import annotations

import json
import secrets
import time
from datetime import datetime, timezone
from typing import Any
from urllib.parse import urlparse

from curl_cffi import requests as curl_requests

from services.account_service import account_service
from services.backends.piccreator_auth import (
    extract_session_token_from_cookie_jar,
    get_session,
    sign_up_with_email,
)
from services.backends.piccreator_client import get_credits
from services.backends.piccreator_constants import (
    DEFAULT_BASE_URL,
    IMPERSONATE,
    INITIAL_CREDITS,
)
from services.backends.piccreator_errors import PicCreatorAuthError
from services.config import config as app_config
from services.register import mail_provider
from services.register.runtime import SharedRegisterRuntime, bind_runtime, get_runtime
from utils.diagnostics import redact_auth_diagnostic
from utils.log import logger

# 兼容旧路径：config.update 仍可用；实际以 runtime 为准
config: dict[str, Any] = {}

# Turnstile 参数（research/turnstile-config.md 已双源实测；signup-policy 强制时才用）
TURNSTILE_SITEKEY = "0x4AAAAAADzSCIP_MZPfySr2"
TURNSTILE_ACTION = "signup"
TURNSTILE_PAGE_URL = "https://piccreator.ai/auth/signup"
# piccreator 的 token 注入是 **请求头**（非 better-auth 默认的 x-captcha-response body）
TURNSTILE_TOKEN_FIELD = "X-Turnstile-Token"


def step(index: int, message: str, color: str = "cyan") -> None:
    try:
        get_runtime().step(index, message, color)
    except Exception:
        logger.info("[piccreator-reg %s] %s", index, message)


def log(message: str, color: str = "white") -> None:
    try:
        get_runtime().log(message, color)
    except Exception:
        logger.info("[piccreator-reg] %s", message)


def _base_url() -> str:
    try:
        return str(getattr(app_config, "piccreator_base_url", None) or DEFAULT_BASE_URL).rstrip("/")
    except Exception:
        return DEFAULT_BASE_URL


def _gen_password() -> str:
    return "Aa1!" + secrets.token_urlsafe(10)


def _display_name(email: str) -> str:
    local = str(email or "").split("@", 1)[0]
    return (local or "Piccreator User")[:32]


def _proxy_kwargs(proxy: str | None) -> dict[str, Any]:
    text = str(proxy or "").strip()
    if not text:
        return {}
    return {"proxies": {"http": text, "https": text}}


def _maybe_ban_domain_from_error(mailbox: dict | None, error: Exception | str | None, *, index: int) -> None:
    """piccreator 注册失败时按错误文案自动拉黑邮箱域名（channel_id=piccreator，不污染 chatgpt）。

    内置 ChatGPT 风控短语不会在 piccreator 命中（should_ban_from_error 按渠道隔离）；
    只有公用规则 / piccreator 自定义规则命中才会拉黑。
    """
    if not mailbox or error is None:
        return
    try:
        from services.register.domain_blacklist import (
            ban,
            is_excluded_provider,
            should_ban_from_error,
        )
    except Exception:
        return
    provider_ref = str(mailbox.get("provider_ref") or "").strip()
    provider_type = str(mailbox.get("provider") or "").strip()
    email = str(mailbox.get("address") or mailbox.get("email") or "").strip()
    if not provider_ref or not email or "@" not in email:
        return
    if is_excluded_provider(provider_type=provider_type, provider_ref=provider_ref):
        return
    domain = email.rsplit("@", 1)[-1].strip()
    if not domain:
        return
    try:
        error_text = redact_auth_diagnostic(error)
    except Exception:
        error_text = str(error or "")
    custom_rules = _load_domain_ban_rules("piccreator")
    ok, reason = should_ban_from_error(error_text, custom_rules, channel_id="piccreator")
    if not ok:
        return
    try:
        ban(
            provider_ref,
            domain,
            channel_id="piccreator",
            reason=reason or "auto",
            source="auto",
            sample_email=email,
            raw_hint=error_text[:500],
            provider_type=provider_type,
            provider_label=str(mailbox.get("label") or ""),
        )
    except Exception as ban_exc:
        step(index, f"自动拉黑失败: {domain} ({ban_exc})", "yellow")
        return
    step(index, f"域名已拉黑: {domain} ({reason})", "yellow")


def _load_domain_ban_rules(channel_id: str) -> list | None:
    """取该渠道生效的自定义拉黑规则（公用 + 渠道桶）。"""
    try:
        return app_config.get_domain_ban_rules_for(channel_id)
    except Exception:
        return None


def _pick_solver_url() -> str:
    """选一个本地 solver 节点 URL。

    execute 不参与多节点竞速（竞速会让多个浏览器都发出注册请求，导致同一邮箱
    重复注册），只取配置里第一个健康候选，原样沿用注册代理。
    """
    from services.solver.registry import DEFAULT_SOLVER_URLS

    raw = app_config.turnstile_config_value("solver_urls", DEFAULT_SOLVER_URLS)
    urls: list[str] = []
    if isinstance(raw, str):
        urls = [u.strip().rstrip("/") for u in raw.split(",") if u.strip()]
    elif isinstance(raw, (list, tuple)):
        urls = [str(u).strip().rstrip("/") for u in raw if str(u).strip()]
    if not urls:
        urls = [u.strip().rstrip("/") for u in DEFAULT_SOLVER_URLS if u.strip()]
    if not urls:
        raise RuntimeError("未配置本地 Turnstile solver 地址")
    return urls[0]


def _inject_set_cookie(session: Any, headers: Any, base_url: str) -> None:
    """把 execute 响应头里的 set-cookie 注入主应用 curl_cffi session（若有）。

    solver 浏览器执行 sign-up 时若由响应种下会话 cookie，后续 get-session 请求由
    主应用 curl_cffi 发出，需要把 cookie 灌进 session 才能带上；sign-up 响应通常
    直接返回 token（better-auth），这里只做兜底。
    """
    if session is None or not headers:
        return
    raw = headers.get("set-cookie") or headers.get("Set-Cookie")
    if not raw:
        return
    items = raw if isinstance(raw, (list, tuple)) else [raw]
    host = ""
    try:
        netloc = urlparse(str(base_url or "")).netloc
        if ":" in netloc and not netloc.startswith("["):
            netloc = netloc.rsplit(":", 1)[0]
        host = netloc
    except Exception:
        host = ""
    from http.cookies import SimpleCookie

    for item in items:
        text = str(item or "").strip()
        if not text:
            continue
        try:
            jar = SimpleCookie()
            jar.load(text)
        except Exception:
            continue
        for name, morsel in jar.items():
            domain = str(morsel.get("domain") or "").strip() or host
            path = str(morsel.get("path") or "").strip() or "/"
            secure = bool(morsel.get("secure"))
            try:
                session.cookies.set(name, morsel.value, domain=domain, path=path, secure=secure)
            except Exception:
                try:
                    session.cookies.set(name, morsel.value)
                except Exception:
                    pass


def _get_signup_policy(
    session: Any,
    *,
    base_url: str,
    proxy: str | None = None,
    timeout: float = 30.0,
) -> dict[str, Any]:
    """GET /api/auth/signup-policy → 解析 Turnstile 强制闸门。

    响应：``{"turnstileRequired": bool, "turnstileSiteKey": str|null}``。
    curl/curl_cffi 指纹当前返回 false；真实浏览器 / IP 被标记时返回 true。
    """
    url = f"{str(base_url or _base_url()).rstrip('/')}/api/auth/signup-policy"
    headers = {
        "accept": "application/json",
        "referer": f"{base_url}/auth/signup",
    }
    try:
        resp = session.get(
            url,
            headers=headers,
            timeout=timeout,
            impersonate=IMPERSONATE,
            **_proxy_kwargs(proxy),
        )
    except Exception as exc:
        raise PicCreatorAuthError(
            f"signup-policy network error: {exc}",
            status_code=0,
            error_type="network",
        ) from exc
    if resp.status_code >= 400:
        body = redact_auth_diagnostic((resp.text or "")[:300])
        raise PicCreatorAuthError(
            f"signup-policy failed: {resp.status_code} {body}",
            status_code=resp.status_code,
        )
    try:
        data = resp.json()
    except Exception:
        data = {}
    return data if isinstance(data, dict) else {}


def _token_from_signup_body(body: Any) -> str:
    """从 sign-up/email 响应体抽 session token（better-auth 返回 ``{"token": ..., "user": ...}``）。"""
    data = body
    if isinstance(data, (str, bytes, bytearray)):
        text = (data if isinstance(data, str) else data.decode("utf-8", "ignore")).strip()
        if not text:
            return ""
        try:
            data = json.loads(text)
        except Exception:
            return ""
    if isinstance(data, dict):
        token = str(data.get("token") or "").strip()
        if token:
            return token
        inner = data.get("data")
        if isinstance(inner, dict):
            token = str(inner.get("token") or "").strip()
            if token:
                return token
    return ""


def _registry_sitekey_fallback() -> str:
    """渠道注册表声明的 sitekey（piccreator ChannelEntry 尚未挂载时返回空）。"""
    try:
        from services.channels.registry import get_turnstile_requirement

        req = get_turnstile_requirement("piccreator") or {}
        return str(req.get("sitekey") or "").strip()
    except Exception:
        return ""


def _extract_session_token(jar: Any, base_url: str) -> str:
    """抽 cookie jar 里的 better-auth session_token（兼容有无 base_url 参数两种签名）。"""
    if jar is None:
        return ""
    try:
        return extract_session_token_from_cookie_jar(jar, base_url)
    except TypeError:
        try:
            return extract_session_token_from_cookie_jar(jar)
        except Exception:
            return ""
    except Exception:
        return ""


def worker(index: int, runtime: SharedRegisterRuntime | None = None) -> dict[str, Any]:
    """单任务：建箱 → signup-policy → curl_cffi 直连 / execute 兜底 → get-session → 落库。"""
    rt = runtime or get_runtime()
    # 兼容旧模块级 config 写入
    if config:
        rt.apply_run_params(config)
    with bind_runtime(rt):
        start = time.time()
        register_proxy = ""
        mailbox: dict[str, Any] | None = None
        try:
            step(index, "任务启动")
            register_proxy = rt.pick_proxy()
            mail_cfg = rt.mail_config(register_proxy)
            purpose = rt.mail_purpose
            mailbox = mail_provider.create_mailbox(
                mail_cfg,
                purpose=purpose,
                channel_id=rt.channel_id or "piccreator",
            )
            # mail_provider 统一返回 address（与 openai_register 一致）
            email = str(mailbox.get("address") or mailbox.get("email") or "").strip()
            if not email:
                raise RuntimeError("mailbox missing email")
            password = _gen_password()
            name = _display_name(email)
            base = _base_url()
            step(index, f"邮箱 {email}")

            session = curl_requests.Session(impersonate=IMPERSONATE)
            try:
                # 1) signup-policy：Turnstile 是否强制（curl/curl_cffi 当前放行）
                step(index, "signup-policy")
                policy = _get_signup_policy(
                    session,
                    base_url=base,
                    proxy=register_proxy or None,
                )
                turnstile_required = bool(policy.get("turnstileRequired"))

                token = ""
                if turnstile_required:
                    # 2a) Turnstile 强制：execute 在 solver 浏览器会话内解 token 并直接调
                    # sign-up/email，保证 token+指纹/IP 一致。token 经 header 注入。
                    from services.solver.client import execute_one

                    step(index, "execute sign-up/email (turnstile forced)")
                    sitekey = str(policy.get("turnstileSiteKey") or "").strip()
                    if not sitekey:
                        sitekey = _registry_sitekey_fallback() or TURNSTILE_SITEKEY
                    exec_result = execute_one(
                        _pick_solver_url(),
                        page_url=TURNSTILE_PAGE_URL,
                        site_key=sitekey,
                        action=TURNSTILE_ACTION,
                        proxy=register_proxy or None,
                        request_spec={
                            "url": f"{base}/api/auth/sign-up/email",
                            "method": "POST",
                            "headers": {"content-type": "application/json"},
                            "body": {
                                "name": name,
                                "email": email,
                                "password": password,
                                "callbackURL": "/",
                            },
                            "body_type": "json",
                            "token_field": TURNSTILE_TOKEN_FIELD,
                            "token_in": "header",
                        },
                        max_polls=100,
                        poll_interval=2.0,
                    )
                    api = exec_result.get("api") if isinstance(exec_result, dict) else None
                    if not isinstance(api, dict):
                        raise RuntimeError("execute 响应缺少 api 结果")
                    api_status = int(api.get("status") or 0)
                    api_headers = api.get("headers") or {}
                    api_body = api.get("body")
                    # 响应头若种下会话 cookie，注入主应用 session，后续 get-session 可复用
                    _inject_set_cookie(session, api_headers, base)
                    if api_status >= 400:
                        raise PicCreatorAuthError(
                            f"sign-up/email failed: {api_status} "
                            f"{redact_auth_diagnostic(api_body)}",
                            status_code=api_status,
                        )
                    token = _token_from_signup_body(api_body)
                else:
                    # 2b) 未强制：curl_cffi 直连 sign-up/email（注册即得 session，无 OTP）
                    step(index, "sign-up/email (direct)")
                    token = sign_up_with_email(
                        email,
                        password,
                        name=name,
                        base_url=base,
                        proxy=register_proxy or None,
                        session=session,
                    )

                # 兜底：从 cookie jar 抽 session（响应 token 字段缺失 / 由 Set-Cookie 种下时）
                if not token:
                    token = _extract_session_token(getattr(session, "cookies", None), base)
                if not token:
                    raise RuntimeError("no session_token after sign-up")

                # 3) get-session：取新号 credits（新号恒为 0，营销 "20" 是未登录默认值）
                step(index, "get-session")
                remaining = INITIAL_CREDITS
                try:
                    session_data = get_session(token, base_url=base, proxy=register_proxy or None)
                    credits_from_session = None
                    if isinstance(session_data, dict):
                        user = session_data.get("user")
                        if isinstance(user, dict) and "credits" in user:
                            try:
                                credits_from_session = max(0, int(user.get("credits") or 0))
                            except (TypeError, ValueError):
                                credits_from_session = None
                    if credits_from_session is not None:
                        remaining = credits_from_session
                    else:
                        # get-session 成功但无 credits 字段 → 尝试 get_credits
                        try:
                            remaining = max(0, int(get_credits(token, base_url=base, proxy=register_proxy or None)))
                        except Exception as credit_exc:
                            step(index, f"查积分失败，用默认 {INITIAL_CREDITS}: {credit_exc}", "yellow")
                            remaining = INITIAL_CREDITS
                except Exception as sess_exc:
                    step(index, f"get-session 失败，尝试 get_credits: {sess_exc}", "yellow")
                    try:
                        remaining = max(0, int(get_credits(token, base_url=base, proxy=register_proxy or None)))
                    except Exception as credit_exc:
                        step(index, f"查积分失败，用默认 {INITIAL_CREDITS}: {credit_exc}", "yellow")
                        remaining = INITIAL_CREDITS

                account_payload = {
                    "email": email,
                    "password": password,
                    "session_token": token,
                    # access_token 复用选号骨架：RR 池以 access_token 为 key
                    "access_token": token,
                    "source_type": "piccreator",
                    "remaining_credits": remaining,
                    "credits": {"remaining": remaining, "available": remaining},
                    "proxy": register_proxy or "",
                    "status": "正常",
                    "created_at": datetime.now(timezone.utc).isoformat(),
                }
                account_service.add_account_items([account_payload])
                try:
                    mail_provider.mark_mailbox_result(mailbox, success=True)
                except Exception:
                    pass

                cost = time.time() - start
                avg = rt.bump_done(True)
                avg_text = f"{avg:.1f}" if avg is not None else "0.0"
                log(
                    f"{email} piccreator 注册成功 credits={remaining}，本次{cost:.1f}s，均耗{avg_text}s",
                    "green",
                )
                return {"ok": True, "index": index, "result": account_payload}
            finally:
                try:
                    session.close()
                except Exception:
                    pass
        except Exception as exc:
            cost = time.time() - start
            safe_error = redact_auth_diagnostic(exc)
            if mailbox is not None:
                try:
                    mail_provider.mark_mailbox_result(mailbox, success=False, error=exc)
                except Exception:
                    pass
                # 注册失败按错误文案自动拉黑域名（channel_id=piccreator，独立规则）
                _maybe_ban_domain_from_error(mailbox, exc, index=index)
            rt.bump_done(False)
            log(f"任务{index} piccreator 注册失败，耗时{cost:.1f}s，原因: {safe_error}", "red")
            return {"ok": False, "index": index, "error": safe_error}


def _register_channel_entry() -> None:
    """向注册机注册表登记 Pic Creator 渠道。"""
    from services.register.registry import RegisterChannelEntry, register_register_channel

    register_register_channel(
        RegisterChannelEntry(
            id="piccreator",
            name="Pic Creator",
            family="direct_credits",
            worker=worker,
            source_types=("piccreator",),
            pool_metric="credits",
            domain_ban_on_error=False,
        )
    )


_register_channel_entry()
