"""igly.ai 注册机：邮箱注册 + 验证邮件链接激活 + 登录 + 查积分 → 落库 source_type=igly。

流程：
  AHEM 建箱 → Turnstile(signup) → POST /api/email-auth/register
  → 收验证邮件提取 /api/email-auth/verify?token=... → GET 激活
  → GET /api/auth/csrf → Turnstile(signin) → POST /api/auth/callback/credentials → session cookie
  → tRPC credits.getBalance → 落库（family=email_link_credits）
"""

from __future__ import annotations

import re
import secrets
import time
from datetime import datetime, timedelta, timezone
from typing import Any

from curl_cffi import requests as curl_requests

from services.account_service import account_service
from services.backends.igly_auth import (
    email_verified_from_location,
    extract_session_token_from_cookie_jar,
    get_csrf,
    login_credentials,
    register_email,
    serialize_cookie_jar,
    verify_email_link,
)
from services.backends.igly_client import get_balance
from services.backends.igly_constants import (
    DEFAULT_BASE_URL,
    IMPERSONATE,
    INITIAL_CREDITS,
    TURNSTILE_ACTION_SIGNIN,
    TURNSTILE_ACTION_SIGNUP,
    TURNSTILE_PAGE_URL,
    TURNSTILE_SITEKEY,
)
from services.channels.registry import get_turnstile_requirement
from services.config import config as app_config
from services.register import mail_provider
from services.register.runtime import SharedRegisterRuntime, bind_runtime, get_runtime
from services.solver import solve_turnstile
from utils.diagnostics import redact_auth_diagnostic
from utils.log import logger

# 兼容旧路径：config.update 仍可用；实际以 runtime 为准
config: dict[str, Any] = {}

# 验证邮件里的激活链接：https://igly.ai/api/email-auth/verify?token=<...>
_VERIFY_LINK_RE = re.compile(
    r"https://[a-z0-9.\-]+/api/email-auth/verify\?token=([^&\s\"'<>]+)",
    re.IGNORECASE,
)


def step(index: int, message: str, color: str = "cyan") -> None:
    try:
        get_runtime().step(index, message, color)
    except Exception:
        logger.info("[igly-reg %s] %s", index, message)


def log(message: str, color: str = "white") -> None:
    try:
        get_runtime().log(message, color)
    except Exception:
        logger.info("[igly-reg] %s", message)


def _base_url() -> str:
    try:
        return str(getattr(app_config, "igly_base_url", None) or DEFAULT_BASE_URL).rstrip("/")
    except Exception:
        return DEFAULT_BASE_URL


def _gen_password() -> str:
    return "Aa1!" + secrets.token_urlsafe(10)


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
    custom_rules = _load_domain_ban_rules("igly")
    ok, reason = should_ban_from_error(error_text, custom_rules, channel_id="igly")
    if not ok:
        return
    try:
        ban(
            provider_ref,
            domain,
            channel_id="igly",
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


def extract_verify_token(content: str) -> str | None:
    """从邮件正文/HTML 提取激活 token（无链接时返回 None）。"""
    text = (str(content or "")).replace("&amp;", "&")
    match = _VERIFY_LINK_RE.search(text)
    if not match:
        return None
    token = match.group(1).strip()
    # 去掉 HTML/文本解析可能残留的尾部标点
    token = token.rstrip(".,;:!)]")
    return token or None


def _link_from_message(message: dict[str, Any]) -> str | None:
    """wait_for_message 回调：命中激活链接返回 token，否则 None 继续等。"""
    content = "\n".join(
        str(message.get(key) or "")
        for key in ("subject", "text_content", "html_content")
    )
    return extract_verify_token(content)


def worker(index: int, runtime: SharedRegisterRuntime | None = None) -> dict[str, Any]:
    """单任务：建箱 → Turnstile → 注册 → 收验证链接 → 激活 → 登录 → 积分 → 落库。"""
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
                channel_id=rt.channel_id or "igly",
            )
            email = str(mailbox.get("address") or mailbox.get("email") or "").strip()
            if not email:
                raise RuntimeError("mailbox missing email")
            password = _gen_password()
            base = _base_url()
            step(index, f"邮箱 {email}")

            req = get_turnstile_requirement("igly") or {}
            sitekey = str(req.get("sitekey") or "").strip() or TURNSTILE_SITEKEY
            signup_action = str(req.get("action") or "").strip() or TURNSTILE_ACTION_SIGNUP
            # signin 的 action(auth-signin) 与注册不同；registry 的 turnstile_action 单字段
            # 语义是注册用(auth-signup)，不覆盖 signin，故这里保持常量（见 research/auth.md 实测）。
            signin_action = TURNSTILE_ACTION_SIGNIN
            page_url = TURNSTILE_PAGE_URL

            session = curl_requests.Session(impersonate=IMPERSONATE)
            try:
                # 1) 注册前的 Turnstile
                step(index, "solve turnstile (signup)")
                ts_signup = solve_turnstile(
                    page_url=page_url,
                    site_key=sitekey,
                    action=signup_action,
                    proxy=register_proxy or None,
                )
                if not ts_signup:
                    raise RuntimeError("turnstile signup token empty")

                step(index, "register_email")
                register_email(
                    email,
                    password,
                    ts_signup,
                    base_url=base,
                    proxy=register_proxy or None,
                    session=session,
                )
                # register 自动发验证邮件；以注册时刻为界只取新信。
                # 预留时钟偏移：AHEM 服务器时间戳可能落后本地约 30s。
                mailbox["_code_not_before"] = datetime.now(timezone.utc) - timedelta(seconds=30)

                # 2) 等验证邮件，提取激活 token
                step(index, "等待验证邮件")
                verify_token = mail_provider.wait_for_message(mail_cfg, mailbox, _link_from_message)
                if not verify_token:
                    raise RuntimeError("verify link timeout / empty")
                step(index, f"verify email token={verify_token[:8]}...")

                location = verify_email_link(
                    verify_token,
                    base_url=base,
                    proxy=register_proxy or None,
                    session=session,
                )
                if not email_verified_from_location(location):
                    raise RuntimeError(f"verify email failed: {location or '(empty location)'}")

                # 3) 登录
                step(index, "get_csrf")
                csrf = get_csrf(
                    session,
                    base_url=base,
                    proxy=register_proxy or None,
                )
                step(index, "solve turnstile (signin)")
                ts_signin = solve_turnstile(
                    page_url=page_url,
                    site_key=sitekey,
                    action=signin_action,
                    proxy=register_proxy or None,
                )
                if not ts_signin:
                    raise RuntimeError("turnstile signin token empty")

                step(index, "login_credentials")
                token = login_credentials(
                    email,
                    password,
                    ts_signin,
                    csrf,
                    base_url=base,
                    proxy=register_proxy or None,
                    session=session,
                )
                if not token:
                    token = extract_session_token_from_cookie_jar(getattr(session, "cookies", None))
                if not token:
                    raise RuntimeError("no session_token after login")

                # 4) 查积分
                remaining = 0
                try:
                    remaining = int(get_balance(session, base_url=base, proxy=register_proxy or None))
                except Exception as credit_exc:
                    step(index, f"查积分失败，用默认 {INITIAL_CREDITS}: {credit_exc}", "yellow")
                    remaining = INITIAL_CREDITS

                account_payload = {
                    "email": email,
                    "password": password,
                    "session_token": token,
                    # 完整 cookie jar（Auth.js 校验要完整 jar，只拼 token cookie 会 401）
                    "cookie": serialize_cookie_jar(getattr(session, "cookies", None)),
                    # access_token 复用选号骨架：RR 池以 access_token 为 key
                    "access_token": token,
                    "source_type": "igly",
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
                    f"{email} igly 注册成功 credits={remaining}，本次{cost:.1f}s，均耗{avg_text}s",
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
            log(f"任务{index} igly 注册失败，耗时{cost:.1f}s，原因: {safe_error}", "red")
            return {"ok": False, "index": index, "error": safe_error}


def _register_channel_entry() -> None:
    from services.register.registry import RegisterChannelEntry, register_register_channel

    register_register_channel(
        RegisterChannelEntry(
            id="igly",
            name="igly",
            family="email_link_credits",
            worker=worker,
            source_types=("igly",),
            pool_metric="credits",
            # worker 的 except 分支无条件调用 _maybe_ban_domain_from_error（内部还有
            # should_ban_from_error 按 igly 规则过滤），故声明与行为一致为 True。
            domain_ban_on_error=True,
        )
    )


_register_channel_entry()
