"""vivify.video 注册机：OTP 邮箱验证 → session_token → 落库 source_type=vivify。

复用 mail_provider.create_mailbox / wait_for_code；不走 OpenAI refresh。
依赖 SharedRegisterRuntime，不再寄生 openai_register 的 stats/proxy/mail。
"""

from __future__ import annotations

import secrets
import time
from datetime import datetime, timezone
from typing import Any

from curl_cffi import requests as curl_requests

from services.account_service import account_service
from services.backends.vivify_auth import (
    extract_session_token_from_cookie_jar,
    sign_in,
    sign_up_with_email_otp,
    verify_email_otp,
)
from services.backends.vivify_client import get_credits
from services.backends.vivify_constants import DEFAULT_BASE_URL, IMPERSONATE, INITIAL_CREDITS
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
                step(index, "sign-up-with-email-otp")
                sign_up_with_email_otp(
                    email,
                    password,
                    name=name,
                    base_url=base,
                    proxy=register_proxy or None,
                    session=session,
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
