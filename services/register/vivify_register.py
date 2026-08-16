"""vivify.video 注册机：OTP 邮箱验证 → session_token → 落库 source_type=vivify。

复用 mail_provider.create_mailbox / wait_for_code；不走 OpenAI refresh。
依赖 SharedRegisterRuntime，不再寄生 openai_register 的 stats/proxy/mail。
"""

from __future__ import annotations

import secrets
import time
from datetime import datetime, timezone
from typing import Any

from urllib.parse import urlparse

from curl_cffi import requests as curl_requests

from services.account_service import account_service
from services.backends.vivify_auth import (
    extract_session_token_from_cookie_jar,
    sign_in,
    verify_email_otp,
)
from services.backends.vivify_client import get_credits
from services.backends.vivify_constants import DEFAULT_BASE_URL, IMPERSONATE, INITIAL_CREDITS
from services.backends.vivify_errors import VivifyAuthError
from services.channels.registry import get_turnstile_requirement
from services.config import config as app_config
from services.register import mail_provider
from services.register.runtime import SharedRegisterRuntime, bind_runtime, get_runtime
from services.solver.client import execute_one
from utils.diagnostics import redact_auth_diagnostic
from utils.log import logger

# 兼容旧路径：config.update 仍可用；实际以 runtime 为准
config: dict[str, Any] = {}


def step(index: int, message: str, color: str = "cyan") -> None:
    try:
        get_runtime().step(index, message, color)
    except Exception:
        logger.info("[vivify-reg %s] %s", index, message)


def log(message: str, color: str = "white") -> None:
    try:
        get_runtime().log(message, color)
    except Exception:
        logger.info("[vivify-reg] %s", message)


def _base_url() -> str:
    try:
        return str(getattr(app_config, "vivify_base_url", None) or DEFAULT_BASE_URL).rstrip("/")
    except Exception:
        return DEFAULT_BASE_URL


def _gen_password() -> str:
    return "Aa1!" + secrets.token_urlsafe(10)


def _display_name(email: str) -> str:
    local = str(email or "").split("@", 1)[0]
    return (local or "Vivify User")[:32]


def _maybe_ban_domain_from_error(mailbox: dict | None, error: Exception | str | None, *, index: int) -> None:
    """vivify 注册失败时按错误文案自动拉黑邮箱域名（channel_id=vivify，不污染 chatgpt）。

    内置 ChatGPT 风控短语不会在 vivify 命中（should_ban_from_error 按渠道隔离）；
    只有公用规则 / vivify 自定义规则命中才会拉黑。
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
    custom_rules = _load_domain_ban_rules("vivify")
    ok, reason = should_ban_from_error(error_text, custom_rules, channel_id="vivify")
    if not ok:
        return
    try:
        ban(
            provider_ref,
            domain,
            channel_id="vivify",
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

    solver 浏览器执行 sign-up 时若由响应种下会话 cookie，后续验邮/登录请求由主
    应用 curl_cffi 发出，需要把 cookie 灌进 session 才能带上；sign-up 步骤通常
    不种 cookie（OTP 在 verify 步骤），这里只做兜底。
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


def worker(index: int, runtime: SharedRegisterRuntime | None = None) -> dict[str, Any]:
    """单任务：建箱 → OTP 注册 → 验邮 → 积分 → 落库。"""
    # 无 runtime 时用当前默认（编排器应总是传入）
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
                channel_id=rt.channel_id or "vivify",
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
                # vivify 注册被 Cloudflare Turnstile 服务端强校验；execute 在 solver 浏览器
                # 会话内解 token 并直接调 sign-up-with-email-otp，保证 token+指纹/IP 一致。
                req = get_turnstile_requirement("vivify") or {}
                sitekey = str(req.get("sitekey") or "").strip()
                if not sitekey:
                    raise RuntimeError("turnstile sitekey missing")
                page_url = "https://vivify.video/sign-in?mode=sign-up"
                action = str(req.get("action") or "").strip() or None
                token_field = str(req.get("token_field") or "").strip() or "cf-turnstile-response"

                step(index, "execute sign-up-with-email-otp")
                exec_result = execute_one(
                    _pick_solver_url(),
                    page_url=page_url,
                    site_key=sitekey,
                    action=action,
                    proxy=register_proxy or None,
                    request_spec={
                        "url": f"{base}/api/auth/sign-up-with-email-otp",
                        "method": "POST",
                        "headers": {"content-type": "application/json"},
                        "body": {
                            "email": email,
                            "password": password,
                            "name": name,
                        },
                        "body_type": "json",
                        "token_field": token_field,
                        "token_in": "body",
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
                # 响应头若种下会话 cookie，注入主应用 session，后续验邮可复用
                _inject_set_cookie(session, api_headers, base)
                if api_status >= 400:
                    raise VivifyAuthError(
                        f"sign-up-with-email-otp failed: {api_status} "
                        f"{redact_auth_diagnostic(api_body)}",
                        status_code=api_status,
                    )
                # 从 api.body 判断是否进入 OTP 等待：better-auth OTP 成功通常返回
                # {"status": true}；显式 status=false 视为业务失败
                if isinstance(api_body, dict) and api_body.get("status") is False:
                    raise VivifyAuthError(
                        f"sign-up-with-email-otp rejected: {redact_auth_diagnostic(api_body)}",
                        status_code=api_status or 400,
                    )
                step(index, "等待邮箱 OTP")
                otp = mail_provider.wait_for_code(mail_cfg, mailbox)
                if not otp:
                    raise RuntimeError("OTP timeout / empty")
                step(index, f"verify OTP {otp}")
                token = verify_email_otp(
                    email,
                    otp,
                    base_url=base,
                    proxy=register_proxy or None,
                    session=session,
                )
                if not token:
                    token = extract_session_token_from_cookie_jar(getattr(session, "cookies", None), base)
                if not token:
                    step(index, "sign-in 补 session")
                    token = sign_in(
                        email,
                        password,
                        base_url=base,
                        proxy=register_proxy or None,
                        session=session,
                    )
                if not token:
                    raise RuntimeError("no session_token after verify/sign-in")

                remaining = INITIAL_CREDITS
                try:
                    remaining = int(get_credits(token, base_url=base, proxy=register_proxy or None))
                except Exception as credit_exc:
                    step(index, f"查积分失败，用默认 {INITIAL_CREDITS}: {credit_exc}", "yellow")
                    remaining = INITIAL_CREDITS

                account_payload = {
                    "email": email,
                    "password": password,
                    "session_token": token,
                    "access_token": token,
                    "source_type": "vivify",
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
                    f"{email} vivify 注册成功 credits={remaining}，本次{cost:.1f}s，均耗{avg_text}s",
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
                # 注册失败按错误文案自动拉黑域名（channel_id=vivify，独立规则）
                _maybe_ban_domain_from_error(mailbox, exc, index=index)
            rt.bump_done(False)
            log(f"任务{index} vivify 注册失败，耗时{cost:.1f}s，原因: {safe_error}", "red")
            return {"ok": False, "index": index, "error": safe_error}


def _register_channel_entry() -> None:
    """向注册机注册表登记 Vivify 渠道。"""
    from services.register.registry import RegisterChannelEntry, register_register_channel

    register_register_channel(
        RegisterChannelEntry(
            id="vivify",
            name="Vivify",
            family="otp_credits",
            worker=worker,
            source_types=("vivify",),
            pool_metric="credits",
            domain_ban_on_error=False,
        )
    )


_register_channel_entry()
