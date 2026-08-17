from __future__ import annotations

import asyncio
import json
from typing import Any, Literal

from fastapi import APIRouter, Body, Header, HTTPException, Query
from fastapi.responses import StreamingResponse
from pydantic import BaseModel

from api.support import require_admin
from services.config import config
from services.register import domain_blacklist
from services.register.mail_provider import _entries
from services.register_service import register_service


class RegisterConfigRequest(BaseModel):
    channel: str | None = None  # 目标渠道；缺省 chatgpt（兼容旧前端）
    shared: dict | None = None  # 共享段更新（mail/proxy/proxy_pool）
    # 以下为渠道段字段（写入 channel 指定渠道）
    mail: dict | None = None
    proxy: str | None = None
    proxy_pool: list[str] | None = None
    total: int | None = None
    threads: int | None = None
    mode: str | None = None
    target_quota: int | None = None
    target_available: int | None = None
    check_interval: int | None = None
    enabled: bool | None = None
    schedule: dict | None = None


class ChannelActionRequest(BaseModel):
    channel: str | None = None  # 缺省 chatgpt


class OutlookPoolResetRequest(BaseModel):
    scope: str | None = None


class GptMailStatusRequest(BaseModel):
    provider: dict | None = None
    force: bool | None = None


class DomainBlacklistBanRequest(BaseModel):
    provider_ref: str
    domain: str
    reason: str | None = None
    channel_id: str | None = None  # 缺省 chatgpt；"global" = 公用


class DomainBlacklistUnbanRequest(BaseModel):
    provider_ref: str
    domain: str
    channel_id: str | None = None


class DomainBlacklistImportRequest(BaseModel):
    payload: dict | list
    mode: Literal["merge", "replace"] = "merge"
    provider_ref: str | None = None
    channel_id: str | None = None


def _provider_list_for_blacklist() -> list[dict[str, Any]]:
    """构建非 excluded 的 provider 列表，供前端分组展示。"""
    register = register_service.get() or {}
    shared = register.get("shared") if isinstance(register, dict) else None
    mail = shared.get("mail") if isinstance(shared, dict) else None
    mail_config = mail if isinstance(mail, dict) else {}
    providers_raw = mail_config.get("providers")
    if not isinstance(providers_raw, list):
        mail_config = {**mail_config, "providers": []}
    result: list[dict[str, Any]] = []
    for item in _entries(mail_config if isinstance(mail_config.get("providers"), list) else {"providers": []}):
        ptype = str(item.get("type") or "").strip()
        excluded = domain_blacklist.is_excluded_provider(ptype, str(item.get("provider_ref") or ""))
        if excluded:
            continue
        result.append(
            {
                "provider_ref": str(item.get("provider_ref") or ""),
                "id": item.get("id") or item.get("provider_id") or "",
                "type": ptype,
                "label": item.get("label") or "",
                "enable": (
                    any(bool(v) for v in item["enable"].values())
                    if isinstance(item.get("enable"), dict)
                    else bool(item.get("enable"))
                ),
                "excluded": False,
            }
        )
    return result


def create_router() -> APIRouter:
    router = APIRouter()

    @router.get("/api/register")
    async def get_register_config(
        channel: str | None = Query(default=None),
        legacy: bool = Query(default=False),
        authorization: str | None = Header(default=None),
    ):
        require_admin(authorization)
        if legacy:
            # 旧前端兼容：返回扁平 v1 结构（shared + 指定渠道合并）
            return {"register": register_service.get_legacy(channel or "chatgpt")}
        return {"register": register_service.get()}

    @router.post("/api/register")
    async def update_register_config(body: RegisterConfigRequest, authorization: str | None = Header(default=None)):
        require_admin(authorization)
        data = body.model_dump(exclude_none=True)
        channel = str(data.pop("channel", None) or "chatgpt").strip().lower() or "chatgpt"
        shared_payload = data.pop("shared", None)
        # 共享段：显式 shared 段，或旧前端的顶层 mail/proxy/proxy_pool
        shared_keys = {k: data.pop(k) for k in ("mail", "proxy", "proxy_pool") if k in data}
        if shared_payload is not None or shared_keys:
            merged_shared = {**(shared_payload or {}), **shared_keys}
            register_service.update_shared(merged_shared)
        # 渠道段：剩余字段写入指定渠道
        if data:
            register_service.update_channel(channel, data)
        # 返回 legacy 投影（旧前端直接可用）
        return {"register": register_service.get_legacy(channel)}

    @router.post("/api/register/start")
    async def start_register(body: ChannelActionRequest | None = None, authorization: str | None = Header(default=None)):
        require_admin(authorization)
        channel = (body.channel if body else None) or "chatgpt"
        register_service.start(channel)
        # 注册页按渠道消费 legacy 快照；不能返回全量 {shared, channels}，
        # 否则刚点击启动会先把当前 Tab 的 stats/logs 解析为空，只能等 SSE/轮询纠正。
        return {"register": register_service.get_legacy(channel)}

    @router.post("/api/register/stop")
    async def stop_register(body: ChannelActionRequest | None = None, authorization: str | None = Header(default=None)):
        require_admin(authorization)
        channel = (body.channel if body else None) or "chatgpt"
        register_service.stop(channel)
        return {"register": register_service.get_legacy(channel)}

    @router.post("/api/register/reset")
    async def reset_register(body: ChannelActionRequest | None = None, authorization: str | None = Header(default=None)):
        require_admin(authorization)
        channel = (body.channel if body else None) or "chatgpt"
        register_service.reset(channel)
        return {"register": register_service.get_legacy(channel)}

    @router.post("/api/register/outlook-pool/reset")
    async def reset_outlook_pool(body: OutlookPoolResetRequest, authorization: str | None = Header(default=None)):
        require_admin(authorization)
        return {"register": register_service.reset_outlook_pool(body.scope or "all")}

    @router.post("/api/register/gptmail/status")
    async def get_gptmail_status(body: GptMailStatusRequest, authorization: str | None = Header(default=None)):
        require_admin(authorization)
        try:
            return {"status": register_service.gptmail_status(body.provider, force=bool(body.force))}
        except Exception as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc

    @router.post("/api/register/gptmail/refresh-key")
    async def refresh_gptmail_public_key(body: GptMailStatusRequest, authorization: str | None = Header(default=None)):
        require_admin(authorization)
        try:
            return {"status": register_service.refresh_gptmail_public_key(body.provider, force=body.force is not False)}
        except Exception as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc

    @router.get("/api/register/domain-blacklist")
    async def get_domain_blacklist(
        channel_id: str | None = Query(default=None),
        authorization: str | None = Header(default=None),
    ):
        require_admin(authorization)
        chan = str(channel_id or "").strip().lower() or None
        try:
            return {
                "entries": domain_blacklist.list_entries(channel_id=chan, include_inactive=True),
                "providers": _provider_list_for_blacklist(),
                "builtin_rules": domain_blacklist.BUILTIN_BAN_RULES,
                "custom_rules": config.get_domain_ban_rules(),
            }
        except Exception as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc

    @router.post("/api/register/domain-blacklist")
    async def ban_domain_blacklist(
        body: DomainBlacklistBanRequest,
        authorization: str | None = Header(default=None),
    ):
        require_admin(authorization)
        try:
            entry = domain_blacklist.ban(
                body.provider_ref,
                body.domain,
                channel_id=str(body.channel_id or "chatgpt").strip().lower() or "chatgpt",
                reason=str(body.reason or "").strip(),
                source="manual",
            )
            if entry.get("skipped"):
                raise HTTPException(status_code=400, detail=str(entry.get("reason") or "excluded_provider"))
            return {"entry": entry}
        except HTTPException:
            raise
        except ValueError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc
        except Exception as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc

    @router.delete("/api/register/domain-blacklist")
    async def unban_domain_blacklist(
        body: DomainBlacklistUnbanRequest | None = Body(default=None),
        provider_ref: str = Query(default=""),
        domain: str = Query(default=""),
        channel_id: str = Query(default=""),
        authorization: str | None = Header(default=None),
    ):
        require_admin(authorization)
        pref = str((body.provider_ref if body else "") or provider_ref or "").strip()
        dom = str((body.domain if body else "") or domain or "").strip()
        chan = str((body.channel_id if body else "") or channel_id or "chatgpt").strip().lower() or "chatgpt"
        if not pref or not dom:
            raise HTTPException(status_code=400, detail="provider_ref and domain are required")
        try:
            removed = domain_blacklist.unban(pref, dom, channel_id=chan)
            return {"removed": bool(removed)}
        except ValueError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc
        except Exception as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc

    @router.get("/api/register/domain-blacklist/export")
    async def export_domain_blacklist(
        provider_ref: str | None = Query(default=None),
        channel_id: str | None = Query(default=None),
        authorization: str | None = Header(default=None),
    ):
        require_admin(authorization)
        try:
            scope = str(provider_ref).strip() if provider_ref else None
            chan = str(channel_id).strip().lower() if channel_id else None
            return domain_blacklist.export_payload(scope, channel_id=chan)
        except ValueError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc
        except Exception as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc

    @router.post("/api/register/domain-blacklist/import")
    async def import_domain_blacklist(
        body: DomainBlacklistImportRequest,
        authorization: str | None = Header(default=None),
    ):
        require_admin(authorization)
        try:
            scope = str(body.provider_ref).strip() if body.provider_ref else None
            chan = str(body.channel_id).strip().lower() if body.channel_id else None
            stats = domain_blacklist.import_payload(body.payload, mode=body.mode, provider_ref=scope, channel_id=chan)
            return {"result": stats}
        except ValueError as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc
        except Exception as exc:
            raise HTTPException(status_code=400, detail=str(exc)) from exc

    @router.get("/api/register/events")
    async def register_events(token: str = "", channel: str = "", legacy: bool = False):
        require_admin(f"Bearer {token}")

        async def stream():
            last = ""
            while True:
                if legacy:
                    payload = json.dumps(register_service.get_legacy(channel or "chatgpt"), ensure_ascii=False)
                else:
                    payload = json.dumps(register_service.get(), ensure_ascii=False)
                if payload != last:
                    last = payload
                    yield f"data: {payload}\n\n"
                await asyncio.sleep(0.5)

        return StreamingResponse(stream(), media_type="text/event-stream")

    return router
