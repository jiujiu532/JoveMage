"""gptimage2.ai 注册机：OTP 邮箱验证 → session → 建 API key → 落库 source_type=gptimage2。

复用 mail_provider.create_mailbox / wait_for_code；better-auth 流程。
与 vivify 差异：注册后多一步 POST /api/keys 建 key，落库 api_key（同时写 access_token 复用选号）。
"""

from __future__ import annotations

import secrets
import time
from datetime import datetime, timedelta, timezone
from typing import Any

from curl_cffi import requests as curl_requests

from services.account_service import account_service
from services.backends.gptimage2_auth import (
    create_api_key,
    extract_session_token_from_cookie_jar,
    serialize_cookie_jar,
    sign_up_email,
    verify_email_otp,
)
from services.backends.gptimage2_client import get_credits_with_browser_session
from services.backends.gptimage2_constants import (
    DEFAULT_BASE_URL,
    IMPERSONATE,
    INITIAL_CREDITS,
)
from services.config import config as app_config
from services.register import mail_provider
from services.register.runtime import SharedRegisterRuntime, bind_runtime, get_runtime
from utils.diagnostics import redact_auth_diagnostic
from utils.log import logger

# 兼容旧路径：config.update 仍可用；实际以 runtime 为准
config: dict[str, Any] = {}


def step(index: int, message: str, color: str = "cyan") -> None:
    try:
        get_runtime().step(index, message, color)
    except Exception:
        logger.info("[gptimage2-reg %s] %s", index, message)


def log(message: str, color: str = "white") -> None:
    try:
        get_runtime().log(message, color)
    except Exception:
        logger.info("[gptimage2-reg] %s", message)


def _base_url() -> str:
    try:
        return str(getattr(app_config, "gptimage2_base_url", None) or DEFAULT_BASE_URL).rstrip("/")
    except Exception:
        return DEFAULT_BASE_URL


def _gen_password() -> str:
    return "Aa1!" + secrets.token_urlsafe(10)


def _display_name(email: str) -> str:
    local = str(email or "").split("@", 1)[0]
    return (local or "Gptimage2 User")[:32]


def _maybe_ban_domain_from_error(mailbox: dict | None, error: Exception | str | None, *, index: int) -> None:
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
    custom_rules = _load_domain_ban_rules("gptimage2")
    ok, reason = should_ban_from_error(error_text, custom_rules, channel_id="gptimage2")
    if not ok:
        return
    try:
        ban(
            provider_ref,
            domain,
            channel_id="gptimage2",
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
    try:
        return app_config.get_domain_ban_rules_for(channel_id)
    except Exception:
        return None


def worker(index: int, runtime: SharedRegisterRuntime | None = None) -> dict[str, Any]:
    """单任务：建箱 → OTP 注册 → 验邮 → session → 建 key → 落库。"""
    rt = runtime or get_runtime()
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
                channel_id=rt.channel_id or "gptimage2",
            )
            email = str(mailbox.get("address") or mailbox.get("email") or "").strip()
            if not email:
                raise RuntimeError("mailbox missing email")
            password = _gen_password()
            name = _display_name(email)
            base = _base_url()
            step(index, f"邮箱 {email}")

            session = curl_requests.Session(impersonate=IMPERSONATE)
            try:
                step(index, "sign-up/email")
                sign_up_email(
                    email,
                    password,
                    name=name,
                    base_url=base,
                    proxy=register_proxy or None,
                    session=session,
                )
                # sign-up 会自动发第一封 OTP；立即再发只会造出两封，
                # 取到先到的旧码必验证失败。以注册时刻为界只取最新邮件。
                # 预留时钟偏移：AHEM 服务器时间戳可能落后于本地约 30s，
                # 过紧的边界会把刚到的新邮件误判为旧信而永远超时。
                mailbox["_code_not_before"] = datetime.now(timezone.utc) - timedelta(seconds=30)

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
                    raise RuntimeError("no session_token after verify")

                step(index, "创建 API key")
                api_key = create_api_key(
                    token,
                    name="jovemage",
                    base_url=base,
                    proxy=register_proxy or None,
                    session=session,
                )
                if not api_key:
                    raise RuntimeError("create api key returned empty")

                remaining = INITIAL_CREDITS
                try:
                    # 复用注册时的浏览器 session（完整 cookie jar），better-auth 才认
                    remaining = int(get_credits_with_browser_session(session, base_url=base, proxy=register_proxy or None))
                except Exception as credit_exc:
                    step(index, f"查积分失败，用默认 {INITIAL_CREDITS}: {credit_exc}", "yellow")
                    remaining = INITIAL_CREDITS

                account_payload = {
                    "email": email,
                    "password": password,
                    "session_token": token,
                    # 完整 cookie jar（正确名），巡检/刷新余额用它查 /api/me/credits
                    "cookie": serialize_cookie_jar(getattr(session, "cookies", None)),
                    "api_key": api_key,
                    # access_token 复用选号骨架：RR 池以 access_token 为 key
                    "access_token": api_key,
                    "source_type": "gptimage2",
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
                    f"{email} gptimage2 注册成功 credits={remaining} key={api_key[:12]}...，本次{cost:.1f}s，均耗{avg_text}s",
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
                _maybe_ban_domain_from_error(mailbox, exc, index=index)
            rt.bump_done(False)
            log(f"任务{index} gptimage2 注册失败，耗时{cost:.1f}s，原因: {safe_error}", "red")
            return {"ok": False, "index": index, "error": safe_error}


def _register_channel_entry() -> None:
    from services.register.registry import RegisterChannelEntry, register_register_channel

    register_register_channel(
        RegisterChannelEntry(
            id="gptimage2",
            name="GPT Image 2",
            family="otp_apikey",
            worker=worker,
            source_types=("gptimage2",),
            pool_metric="credits",
            domain_ban_on_error=False,
        )
    )


_register_channel_entry()
