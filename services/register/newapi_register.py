"""new-api 注册机：邮箱 OTP → 注册 → 登录 → 建 token（ELSS / ToksHub 共享）。

复用 mail_provider.create_mailbox / wait_for_code；控制面协议见 services.backends.newapi_auth。
一个 worker 同时服务 elss / tokshub（由 runtime.channel_id 区分），
注册成功后落库：sk access_token + 可重建控制面身份（email/password/user_id）。
"""

from __future__ import annotations

import secrets
import time
from datetime import datetime, timezone
from typing import Any

from services.account_service import account_service
from services.backends.newapi_auth import (
    channel_config,
    create_token,
    login,
    new_session,
    quota_to_cents,
    register,
    resolve_turnstile_token,
    self_quota,
    verification,
)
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
        logger.info("[newapi-reg %s] %s", index, message)


def log(message: str, color: str = "white") -> None:
    try:
        get_runtime().log(message, color)
    except Exception:
        logger.info("[newapi-reg] %s", message)


def _gen_password() -> str:
    return "Aa1!" + secrets.token_urlsafe(10)


def _display_name(email: str) -> str:
    local = str(email or "").split("@", 1)[0]
    return (local or "NewApi User")[:32]


def _maybe_ban_domain_from_error(
    mailbox: dict | None,
    error: Exception | str | None,
    *,
    channel_id: str,
    index: int,
) -> None:
    """注册失败按错误文案自动拉黑邮箱域名（channel_id=elss/tokshub，不污染 chatgpt）。"""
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
    custom_rules = _load_domain_ban_rules(channel_id)
    ok, reason = should_ban_from_error(error_text, custom_rules, channel_id=channel_id)
    if not ok:
        return
    try:
        ban(
            provider_ref,
            domain,
            channel_id=channel_id,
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
        from services.config import config as app_config

        return app_config.get_domain_ban_rules_for(channel_id)
    except Exception:
        return None


def _run_register_flow(
    channel_id: str,
    email: str,
    password: str,
    *,
    proxy: str,
    otp: str,
    turnstile_token: str = "",
) -> dict[str, Any]:
    """new-api 控制面全流程：register → login → self → create_token（OTP 由调用方收取）。

    返回 {"api_key","token_id","user_id","quota","quota_per_unit","access_token"}。
    使用独立 cookie session（注册完即可丢弃，控制面身份由 email/password/user_id 重建）。
    turnstile_token 由 worker 统一求解一次后透传，避免 verification/register/login
    各自重复探测/求解。
    """
    cfg = channel_config(channel_id)
    session = new_session()
    username = _display_name(email)
    try:
        # 1. 注册（OTP 由调用方 wait_for_code 后传入）
        register(
            email,
            password,
            username,
            otp,
            channel_cfg=cfg,
            proxy=proxy,
            session=session,
            turnstile_token=turnstile_token,
        )
        # 3. 登录 → user_id + 会话（Bearer/JWT 仅辅助，不假设必存在）
        identity = login(
            username,
            password,
            channel_cfg=cfg,
            proxy=proxy,
            session=session,
            turnstile_token=turnstile_token,
        )
        user_id = identity.get("user_id")
        access_token = identity.get("access_token") or ""
        # 4. 查余额
        quota = 0
        try:
            self_data = self_quota(
                user_id=user_id,
                channel_cfg=cfg,
                proxy=proxy,
                session=session,
                access_token=access_token,
            )
            quota = int(self_data.get("quota") or 0)
        except Exception as exc:
            logger.warning(
                "newapi %s self_quota failed (continue): %s",
                channel_id,
                redact_auth_diagnostic(str(exc))[:200],
            )
        # 5. 建 token（TokenKeyInline：data.key 直接明文）
        token_result = create_token(
            channel_cfg=cfg,
            proxy=proxy,
            session=session,
            user_id=user_id,
            access_token=access_token,
        )
        api_key = token_result["key"]
        if not api_key:
            raise RuntimeError("create_token 未返回 sk- key")
        return {
            "api_key": api_key,
            "token_id": token_result.get("token_id") or "",
            "user_id": user_id,
            "quota": quota,
            "quota_divisor": int(cfg.get("quota_divisor") or cfg.get("quota_per_unit") or 500_000),
            "access_token": access_token,
        }
    finally:
        try:
            session.close()
        except Exception:
            pass


def worker(index: int, runtime: SharedRegisterRuntime | None = None) -> dict[str, Any]:
    """单任务：建箱 → OTP 注册 → 登录 → 建 token → 落库。"""
    rt = runtime or get_runtime()
    channel_id = str(rt.channel_id or "").strip().lower() or "elss"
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
                channel_id=channel_id,
            )
            email = str(mailbox.get("address") or mailbox.get("email") or "").strip()
            if not email:
                raise RuntimeError("mailbox missing email")
            password = _gen_password()
            step(index, f"邮箱 {email}")

            # Turnstile 统一求解一次（detect/local 等耗时 solver 只跑一趟），
            # 同一 worker 的 verification/register/login 复用同一 token。
            step(index, "求解 Turnstile")
            cfg = channel_config(channel_id)
            turnstile_token = resolve_turnstile_token(cfg, proxy=register_proxy or None)

            step(index, "发送验证码")
            verification(
                email,
                channel_cfg=cfg,
                proxy=register_proxy or None,
                turnstile_token=turnstile_token,
            )

            step(index, "等待邮箱 OTP")
            otp = mail_provider.wait_for_code(mail_cfg, mailbox)
            if not otp:
                raise RuntimeError("OTP timeout / empty")
            step(index, "注册 + 登录")

            result = _run_register_flow(
                channel_id,
                email,
                password,
                proxy=register_proxy or "",
                otp=otp,
                turnstile_token=turnstile_token,
            )
            api_key = result["api_key"]
            user_id = result.get("user_id")
            quota_points = int(result.get("quota") or 0)
            quota_divisor = int(result.get("quota_divisor") or 500_000)
            # 统一契约：remaining_credits 用 integer cents
            balance_cents = quota_to_cents(quota_points, quota_divisor)

            account_payload = {
                "email": email,
                "password": password,
                "username": _display_name(email),
                "user_id": user_id,
                "access_token": api_key,
                "token_id": result.get("token_id") or "",
                "remaining_credits": balance_cents,
                "credits": {"remaining": balance_cents, "available": balance_cents},
                "quota": quota_points,
                "quota_per_unit": quota_divisor,
                "source_type": channel_id,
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
                f"{email} {channel_id} 注册成功 credits=${balance_cents/100:.2f} ({quota_points}pts)，本次{cost:.1f}s，均耗{avg_text}s",
                "green",
            )
            return {"ok": True, "index": index, "result": account_payload}
        except Exception as exc:
            cost = time.time() - start
            safe_error = redact_auth_diagnostic(exc)
            if mailbox is not None:
                try:
                    mail_provider.mark_mailbox_result(mailbox, success=False, error=exc)
                except Exception:
                    pass
                _maybe_ban_domain_from_error(
                    mailbox,
                    exc,
                    channel_id=channel_id,
                    index=index,
                )
            rt.bump_done(False)
            log(
                f"任务{index} {channel_id} 注册失败，耗时{cost:.1f}s，原因: {safe_error}",
                "red",
            )
            return {"ok": False, "index": index, "error": safe_error}


def _register_channel_entry() -> None:
    """向注册机注册表登记 ELSS / ToksHub（共享同一 worker）。"""
    from services.register.registry import RegisterChannelEntry, register_register_channel

    for cid, display in (("elss", "ELSS"), ("tokshub", "ToksHub")):
        register_register_channel(
            RegisterChannelEntry(
                id=cid,
                name=display,
                family="otp_credits",
                worker=worker,
                source_types=(cid,),
                pool_metric="credits",
                domain_ban_on_error=True,
            )
        )


_register_channel_entry()
