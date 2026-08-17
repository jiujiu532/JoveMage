"""new-api 控制面认证（ELSS / ToksHub 共享方言）。

站点事实（对照 grok-fireworks-reg `internal/newapi/endpoints.go`）：
- 控制面 base：`https://elss.ai/api` / `https://tokshub.com/api`（含 /api）
- 推理 base：`https://api.elss.ai` / `https://api.tokshub.com`（仅 /v1 中继）
- 注册链：GET /verification?email&purpose=registration →
          POST /user/register?turnstile →
          POST /user/login?turnstile →
          GET /user/self →
          POST /token（TokenKeyInline：响应 data.key 直接给明文 sk-）
- 控制面认证以 cookie session + `New-Api-User` 头为主；Bearer/JWT 仅兼容辅助，
  不要假定 JWT 必然存在。
- Turnstile 由 config 控制：none(默认)/detect/manual/flaresolverr，禁止硬编码无 CF。

稳定 API（供编排/注册机/客户端调用，勿改名）：
- channel_config(channel_id)
- detect_turnstile(...) / resolve_turnstile_token(...)
- verification / register / login / self_quota / create_token
"""

from __future__ import annotations

import os
from typing import Any
from urllib.parse import urlencode

from curl_cffi import requests as curl_requests

from services.backends.newapi_errors import (
    NewApiAuthError,
    NewApiCreditsExhausted,
    NewApiNeedTurnstile,
    NewApiRequestError,
    NewApiUpstreamTemporary,
    classify_biz_message,
    is_retryable_status,
)
from utils.diagnostics import redact_auth_diagnostic
from utils.log import logger

IMPERSONATE = "chrome124"
DEFAULT_USER_AGENT = (
    "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 "
    "(KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"
)
DEFAULT_QUOTA_PER_UNIT = 500_000
TURNSTILE_MODES = {"none", "detect", "manual", "flaresolverr"}

# 已知 new-api 站点（DevToks/elss 血统）。与 grok-fireworks-reg endpoints.go 对齐。
_KNOWN_SITES: dict[str, dict[str, Any]] = {
    "elss": {
        "id": "elss",
        "name": "ELSS",
        "system_name": "elss",
        "control_base": "https://elss.ai/api",
        "api_base": "https://api.elss.ai",
        "site_origin": "https://elss.ai",
        "user_header": "New-Api-User",
        "verification_purpose": "registration",
        "token_path": "/token",
        "token_key_inline": True,
        "skip_token_groups": True,
        "auth_bearer": False,
        "checkin_enabled": False,
        "quota_per_unit": DEFAULT_QUOTA_PER_UNIT,
    },
    "tokshub": {
        "id": "tokshub",
        "name": "ToksHub",
        "system_name": "ToksHub",
        "control_base": "https://tokshub.com/api",
        "api_base": "https://api.tokshub.com",
        "site_origin": "https://tokshub.com",
        "user_header": "New-Api-User",
        "verification_purpose": "registration",
        "token_path": "/token",
        "token_key_inline": True,
        "skip_token_groups": True,
        "auth_bearer": False,
        "checkin_enabled": False,
        "quota_per_unit": DEFAULT_QUOTA_PER_UNIT,
    },
}

_DEFAULT_CHANNEL_CFG: dict[str, Any] = {
    "user_header": "New-Api-User",
    "verification_purpose": "registration",
    "token_path": "/token",
    "token_key_inline": True,
    "skip_token_groups": True,
    "auth_bearer": False,
    "checkin_enabled": False,
    # 额度换算：quota_divisor = 多少原始 quota 点 = $1（默认 500000）。
    # 统一契约：remaining_credits 与 model_prices 均用 integer cents。
    "quota_per_unit": DEFAULT_QUOTA_PER_UNIT,
    "quota_divisor": DEFAULT_QUOTA_PER_UNIT,
    # Turnstile：none(默认)/detect/manual/flaresolverr
    "turnstile": "none",
    "turnstile_site_key": "",
    "turnstile_manual_token": "",
    "turnstile_solver": "",  # detect 命中的求解方式：manual | flaresolverr | local
    "flaresolverr_url": "",
    "proxy": "",
    "timeout": 30.0,
    "token_name": "jovemage",
    "aff_code": "",
}


def normalize_channel_id(channel_id: object) -> str:
    return str(channel_id or "").strip().lower() or "elss"


def channel_config(channel_id: object) -> dict[str, Any]:
    """返回某 new-api 渠道的生效配置：已知站点默认 + config.json `channels.<id>.*` + env 覆盖。

    返回 dict 中的 key 固定（见 _DEFAULT_CHANNEL_CFG / _KNOWN_SITES），
    下游模块统一从这里取 base/turnstile/quota_per_unit 等，不要各自写死。
    """
    cid = normalize_channel_id(channel_id)
    site = dict(_KNOWN_SITES.get(cid, {}))
    merged: dict[str, Any] = {**_DEFAULT_CHANNEL_CFG, **site, "id": cid}

    # config.json channels.<id>.* 覆盖（不存在返回空 dict）。
    # 走 ConfigStore 公开 channel_config（会 reload_if_changed，改盘即时生效），
    # 不用私有 _channel_section（读到的是上次加载的旧 data）。
    section: dict[str, Any] = {}
    try:
        from services.config import config as app_config

        section = app_config.channel_config(cid)
    except Exception:
        section = {}
    if isinstance(section, dict):
        for key, value in section.items():
            if value is None:
                continue
            merged[str(key)] = value

    # env 覆盖：CHATGPT2API_ELSS_* / CHATGPT2API_TOKSHUB_*
    prefix = f"CHATGPT2API_{cid.upper()}_"
    env_map = {
        "control_base": "CONTROL_BASE",
        "api_base": "API_BASE",
        "site_origin": "SITE_ORIGIN",
        "turnstile": "TURNSTILE",
        "turnstile_site_key": "TURNSTILE_SITE_KEY",
        "turnstile_manual_token": "TURNSTILE_MANUAL_TOKEN",
        "flaresolverr_url": "FLARESOLVERR_URL",
        "proxy": "PROXY",
        "quota_per_unit": "QUOTA_PER_UNIT",
        "token_name": "TOKEN_NAME",
        "aff_code": "AFF_CODE",
    }
    for key, env_suffix in env_map.items():
        env_key = f"{prefix}{env_suffix}"
        value = os.getenv(env_key)
        if value is None or str(value).strip() == "":
            continue
        if key == "quota_per_unit":
            try:
                merged[key] = int(value)
            except (TypeError, ValueError):
                pass
        elif key in {"turnstile", "turnstile_site_key", "turnstile_manual_token", "flaresolverr_url"}:
            merged[key] = str(value).strip()
        else:
            merged[key] = value

    merged["control_base"] = str(merged.get("control_base") or "").rstrip("/")
    merged["api_base"] = str(merged.get("api_base") or "").rstrip("/")
    merged["site_origin"] = str(merged.get("site_origin") or "").rstrip("/")
    turnstile = str(merged.get("turnstile") or "none").strip().lower()
    merged["turnstile"] = turnstile if turnstile in TURNSTILE_MODES else "none"
    try:
        merged["quota_per_unit"] = int(merged.get("quota_per_unit") or DEFAULT_QUOTA_PER_UNIT)
    except (TypeError, ValueError):
        merged["quota_per_unit"] = DEFAULT_QUOTA_PER_UNIT
    # quota_divisor 与 quota_per_unit 同义（统一契约键名），以配置为准
    try:
        merged["quota_divisor"] = int(merged.get("quota_divisor") or merged["quota_per_unit"] or DEFAULT_QUOTA_PER_UNIT)
    except (TypeError, ValueError):
        merged["quota_divisor"] = merged.get("quota_per_unit") or DEFAULT_QUOTA_PER_UNIT
    return merged


def quota_to_cents(quota: Any, divisor: Any = DEFAULT_QUOTA_PER_UNIT) -> int:
    """原始 quota 点 → integer cents（US$）。

    quota_divisor 表示多少点 = $1；$1 = 100 cents，故 cents = round(quota / divisor * 100)。
    统一契约：账号 remaining_credits 与模型价格均用 integer cents。
    """
    try:
        quota_int = int(quota or 0)
        divisor_int = int(divisor or DEFAULT_QUOTA_PER_UNIT)
    except (TypeError, ValueError):
        return 0
    if divisor_int <= 0:
        return 0
    return max(0, round(quota_int / divisor_int * 100))


# ---------------------------------------------------------------------------
# 低层 HTTP
# ---------------------------------------------------------------------------


def new_session() -> Any:
    """新建带 cookiejar 的 curl_cffi Session（并发注册互不共享 cookie）。"""
    return curl_requests.Session(impersonate=IMPERSONATE)


def _proxy_kwargs(proxy: str | None, channel_cfg: dict[str, Any] | None = None) -> dict[str, Any]:
    p = str(proxy or "").strip() or str((channel_cfg or {}).get("proxy") or "").strip()
    if not p:
        return {}
    return {"proxies": {"http": p, "https": p}}


def _truncate(text: str, n: int = 300) -> str:
    s = str(text or "")
    return s if len(s) <= n else s[:n] + "..."


def _base_headers(
    channel_cfg: dict[str, Any],
    *,
    user_id: Any = None,
    access_token: str = "",
    content_type: str | None = "application/json",
) -> dict[str, str]:
    """控制面请求头：New-Api-User(未登录 -1) + 可选 Bearer。"""
    origin = str(channel_cfg.get("site_origin") or "").rstrip("/")
    user_header = str(channel_cfg.get("user_header") or "New-Api-User")
    uid = str(user_id) if user_id is not None else "-1"
    headers: dict[str, str] = {
        "user-agent": DEFAULT_USER_AGENT,
        "accept": "application/json, text/plain, */*",
        "accept-language": "en-US,en;q=0.9",
    }
    if origin:
        headers["origin"] = origin
        headers["referer"] = f"{origin}/"
    headers[user_header] = uid
    token = str(access_token or "").strip()
    if token:
        headers["authorization"] = f"Bearer {token}"
    if content_type is not None:
        headers["content-type"] = content_type
    return headers


def _unwrap_data(raw: Any, context: str) -> Any:
    """解 new-api `{success,message,data}` 信封；success=false 即抛分类异常。

    OpenAI 风格 `{error:{...}}` 同样处理。无信封则原样返回。
    """
    if isinstance(raw, dict):
        if "success" in raw:
            if raw.get("success") is False:
                msg = str(raw.get("message") or "business error")
                raise classify_biz_message(msg, code=raw.get("code"))
            return raw.get("data")
        if "error" in raw:
            err = raw.get("error")
            if isinstance(err, dict):
                raise classify_biz_message(
                    str(err.get("message") or "upstream error"),
                    code=err.get("code"),
                )
            raise classify_biz_message(str(err or "upstream error"))
    return raw


def _raise_http(status: int, body: str, context: str) -> None:
    text = redact_auth_diagnostic(_truncate(body))
    low = text.lower()
    exc = classify_biz_message(text, code=status)
    if isinstance(exc, NewApiRequestError):
        if status in {401, 403} or "unauthorized" in low or "no auth" in low or "not logged" in low:
            exc = NewApiAuthError(f"{context} status {status}: {text}", status_code=status)
        elif is_retryable_status(status):
            exc = NewApiUpstreamTemporary(f"{context} status {status}: {text}", status_code=status)
        elif "insufficient" in low and ("quota" in low or "credit" in low):
            exc = NewApiCreditsExhausted(f"{context} status {status}: {text}", status_code=status)
        else:
            exc = NewApiRequestError(
                f"{context} status {status}: {text}",
                status_code=status,
                error_type=exc.error_type,
                code=status,
            )
    raise exc


def _request(
    method: str,
    url: str,
    *,
    channel_cfg: dict[str, Any],
    proxy: str | None = None,
    session: Any | None = None,
    headers: dict[str, str] | None = None,
    json_body: dict[str, Any] | None = None,
    params: dict[str, Any] | None = None,
    timeout: float | None = None,
    raw: bool = False,
) -> Any:
    client = session if session is not None else curl_requests
    timeout = float(timeout or channel_cfg.get("timeout") or 30.0)
    kwargs: dict[str, Any] = {
        "headers": headers or {},
        "timeout": timeout,
        "impersonate": IMPERSONATE,
        **_proxy_kwargs(proxy, channel_cfg),
    }
    if json_body is not None:
        kwargs["json"] = json_body
    if params is not None:
        kwargs["params"] = params
    try:
        resp = client.request(method, url, **kwargs)
    except Exception as exc:
        logger.warning(
            "newapi %s %s network error: %s",
            method,
            url,
            redact_auth_diagnostic(str(exc))[:300],
        )
        raise NewApiUpstreamTemporary(
            f"{url} network error: {exc}",
            error_type="network",
        ) from exc
    body_text = resp.text or ""
    if resp.status_code >= 400:
        _raise_http(resp.status_code, body_text, url)
    if not str(body_text).strip():
        return None
    try:
        payload = resp.json()
    except Exception as exc:
        raise NewApiRequestError(
            f"{url} decode: {_truncate(body_text, 200)}",
            status_code=resp.status_code,
        ) from exc
    if raw:
        return payload
    return _unwrap_data(payload, url)


def _get(
    url: str,
    *,
    channel_cfg: dict[str, Any],
    proxy: str | None = None,
    session: Any | None = None,
    headers: dict[str, str] | None = None,
    params: dict[str, Any] | None = None,
    timeout: float | None = None,
    raw: bool = False,
) -> Any:
    return _request(
        "GET",
        url,
        channel_cfg=channel_cfg,
        proxy=proxy,
        session=session,
        headers=headers,
        params=params,
        timeout=timeout,
        raw=raw,
    )


def _post(
    url: str,
    *,
    channel_cfg: dict[str, Any],
    proxy: str | None = None,
    session: Any | None = None,
    headers: dict[str, str] | None = None,
    json_body: dict[str, Any] | None = None,
    params: dict[str, Any] | None = None,
    timeout: float | None = None,
    raw: bool = False,
) -> Any:
    return _request(
        "POST",
        url,
        channel_cfg=channel_cfg,
        proxy=proxy,
        session=session,
        headers=headers,
        json_body=json_body,
        params=params,
        timeout=timeout,
        raw=raw,
    )


# ---------------------------------------------------------------------------
# Turnstile（config 可控：none/detect/manual/flaresolverr，默认 none）
# ---------------------------------------------------------------------------


def detect_turnstile(
    channel_cfg: dict[str, Any],
    *,
    proxy: str | None = None,
    session: Any | None = None,
    timeout: float | None = None,
) -> dict[str, Any]:
    """GET {control}/api/status，探测上游 turnstile_check / sitekey。

    返回 {"enabled": bool, "sitekey": str, "mode": str}。探测失败返回 enabled=False
    （不阻塞注册主流程；若上游真要求 turnstile，后续请求会以 400/429 报错）。
    """
    control = str(channel_cfg.get("control_base") or "").rstrip("/")
    url = f"{control}/status"
    try:
        payload = _get(
            url,
            channel_cfg=channel_cfg,
            proxy=proxy,
            session=session,
            timeout=timeout,
            raw=True,
        )
    except Exception as exc:
        logger.warning("newapi detect_turnstile %s failed: %s", url, redact_auth_diagnostic(str(exc))[:200])
        return {"enabled": False, "sitekey": "", "mode": str(channel_cfg.get("turnstile") or "none")}
    data = payload.get("data") if isinstance(payload, dict) else None
    data = data if isinstance(data, dict) else {}
    enabled = bool(data.get("turnstile_check")) if "turnstile_check" in data else False
    sitekey = str(data.get("turnstile_site_key") or "").strip()
    return {
        "enabled": enabled,
        "sitekey": sitekey,
        "mode": str(channel_cfg.get("turnstile") or "none"),
    }


def _solve_flaresolverr_turnstile(
    channel_cfg: dict[str, Any],
    *,
    proxy: str | None = None,
    timeout: float | None = None,
) -> str:
    """经 FlareSolverr 求解 Turnstile（best-effort）。

    FlareSolverr 执行页面 JS 后若解出挑战，会在 solution.cookies 里带
    `cf-turnstile-response`。无该 cookie 视为未解出，抛 NewApiNeedTurnstile。
    """
    solver_url = str(channel_cfg.get("flaresolverr_url") or "").strip().rstrip("/")
    if not solver_url:
        raise NewApiNeedTurnstile(
            "turnstile mode=flaresolverr but flaresolverr_url is empty",
            status_code=400,
        )
    sitekey = str(channel_cfg.get("turnstile_site_key") or "").strip()
    control = str(channel_cfg.get("control_base") or "").rstrip("/")
    target = f"{control}/verification?{urlencode({'email': 'probe@example.invalid', 'purpose': channel_cfg.get('verification_purpose') or 'registration'})}"
    body: dict[str, Any] = {
        "cmd": "request.get",
        "url": target,
        "maxTimeout": int(timeout or 25000),
    }
    if sitekey:
        body["turnstile"] = {"sitekey": sitekey}
    try:
        resp = curl_requests.post(
            f"{solver_url}/v1",
            json=body,
            timeout=float(timeout or 30.0),
            impersonate=IMPERSONATE,
            **_proxy_kwargs(proxy, channel_cfg),
        )
    except Exception as exc:
        logger.warning("flaresolverr turnstile request error: %s", redact_auth_diagnostic(str(exc))[:200])
        raise NewApiNeedTurnstile(
            f"flaresolverr turnstile solve error: {exc}",
            status_code=502,
        ) from exc
    if resp.status_code >= 400:
        raise NewApiNeedTurnstile(
            f"flaresolverr status {resp.status_code}: {_truncate(resp.text or '')}",
            status_code=resp.status_code,
        )
    try:
        result = resp.json()
    except Exception:
        result = {}
    solution = result.get("solution") if isinstance(result, dict) else None
    solution = solution if isinstance(solution, dict) else {}
    cookies = solution.get("cookies")
    if isinstance(cookies, list):
        for cookie in cookies:
            if not isinstance(cookie, dict):
                continue
            if str(cookie.get("name") or "").strip() == "cf-turnstile-response":
                value = str(cookie.get("value") or "").strip()
                if value:
                    return value
    raise NewApiNeedTurnstile(
        "flaresolverr did not produce cf-turnstile-response",
        status_code=502,
    )


def _turnstile_local_fallback(
    channel_cfg: dict[str, Any],
    *,
    proxy: str | None = None,
    reason: str = "",
) -> str:
    """detect+solver=local 失败后的兜底：手动 token → FlareSolverr → NewApiNeedTurnstile。

    仅用于显式 `turnstile_solver=local` 命中本地 solver 但未能解出（异常 / 空 token /
    缺 sitekey / 缺 page_url）的场景；none/manual/flaresolverr/空 solver 语义不受影响。
    """
    token = str(channel_cfg.get("turnstile_manual_token") or "").strip()
    if token:
        return token
    if str(channel_cfg.get("flaresolverr_url") or "").strip():
        return _solve_flaresolverr_turnstile(channel_cfg, proxy=proxy)
    hint = f" ({reason})" if reason else ""
    raise NewApiNeedTurnstile(
        f"turnstile detect solver=local failed{hint}: no manual token / flaresolverr fallback",
        status_code=400,
    )


def _solve_local_turnstile(
    channel_cfg: dict[str, Any],
    detection: dict[str, Any],
    *,
    proxy: str | None = None,
) -> str:
    """detect + `turnstile_solver=local`：调用公共 ``services.solver.solve_turnstile``。

    - sitekey：/status 探测结果（``detection["sitekey"]``）优先，配置 ``turnstile_site_key`` 兜底
    - page_url：``site_origin`` 优先，``control_base`` 兜底
    - proxy 原样透传（保证解题与后续注册请求同一出口 IP）
    - 60s 墙钟预算 / 2 次尝试（与注册侧 budget_seconds/max_attempts 对齐）
    solver 失败（异常或空 token）回退 手动 token → FlareSolverr → NewApiNeedTurnstile。
    """
    from services.solver import solve_turnstile

    sitekey = str(detection.get("sitekey") or "").strip() or str(
        channel_cfg.get("turnstile_site_key") or ""
    ).strip()
    if not sitekey:
        logger.warning("newapi detect solver=local: no sitekey from /status or config")
        return _turnstile_local_fallback(channel_cfg, proxy=proxy, reason="no sitekey")
    page_url = str(
        channel_cfg.get("site_origin") or channel_cfg.get("control_base") or ""
    ).strip().rstrip("/")
    if not page_url:
        logger.warning("newapi detect solver=local: no site_origin/control_base")
        return _turnstile_local_fallback(channel_cfg, proxy=proxy, reason="no page_url")
    try:
        token = solve_turnstile(
            page_url=page_url,
            site_key=sitekey,
            proxy=proxy,
            max_attempts=2,
            budget_seconds=60.0,
        )
    except Exception as exc:
        logger.warning(
            f"newapi detect solver=local solve failed: {redact_auth_diagnostic(str(exc))[:200]}"
        )
        token = ""
    if token:
        return str(token)
    return _turnstile_local_fallback(channel_cfg, proxy=proxy, reason="solver failed")


def resolve_turnstile_token(
    channel_cfg: dict[str, Any],
    *,
    proxy: str | None = None,
    session: Any | None = None,
) -> str:
    """按配置模式返回要拼到 query 的 turnstile token（默认 "" = 无 CF 假设）。

    - none：返回 ""（不做任何探测）
    - manual：返回配置里的 turnstile_manual_token
    - flaresolverr：调用 FlareSolverr 求解
    - detect：先 GET /api/status；turnstile_check=true 时按 turnstile_solver 求解：
      local→公共本地 solver，manual→手动 token，flaresolverr→FlareSolverr，
      空→无 flaresolverr_url 走 manual、有 flaresolverr_url 走 FlareSolverr；
      否则返回 ""
    """
    mode = str(channel_cfg.get("turnstile") or "none").strip().lower()
    if mode == "manual":
        token = str(channel_cfg.get("turnstile_manual_token") or "").strip()
        if not token:
            raise NewApiNeedTurnstile(
                "turnstile mode=manual but turnstile_manual_token is empty",
                status_code=400,
            )
        return token
    if mode == "flaresolverr":
        return _solve_flaresolverr_turnstile(channel_cfg, proxy=proxy)
    if mode == "detect":
        detection = detect_turnstile(channel_cfg, proxy=proxy, session=session)
        if not detection.get("enabled"):
            return ""
        solver = str(channel_cfg.get("turnstile_solver") or "").strip().lower()
        if solver == "local":
            return _solve_local_turnstile(channel_cfg, detection, proxy=proxy)
        if solver == "manual" or (
            not solver and not str(channel_cfg.get("flaresolverr_url") or "").strip()
        ):
            token = str(channel_cfg.get("turnstile_manual_token") or "").strip()
            if not token:
                raise NewApiNeedTurnstile(
                    "turnstile detected but no manual token / solver configured",
                    status_code=400,
                )
            return token
        return _solve_flaresolverr_turnstile(channel_cfg, proxy=proxy)
    return ""


# ---------------------------------------------------------------------------
# 注册/登录/建 token（稳定 API）
# ---------------------------------------------------------------------------


def _turnstile_param(channel_cfg: dict[str, Any], token: str = "") -> dict[str, Any]:
    """verification/register/login 都带 turnstile query 参数（空也带，与参考实现一致）。"""
    tok = str(token or "").strip()
    if tok:
        return {"turnstile": tok}
    return {"turnstile": ""}


def verification(
    email: str,
    *,
    channel_cfg: dict[str, Any],
    proxy: str | None = None,
    session: Any | None = None,
    timeout: float | None = None,
    turnstile_token: str = "",
) -> dict[str, Any]:
    """GET {control}/verification?email=&purpose=registration[&turnstile=]。

    返回 {success, message, data} 信封的 data；失败抛分类异常。
    """
    email_text = str(email or "").strip()
    if not email_text or "@" not in email_text:
        raise NewApiRequestError("verification: invalid email", status_code=400)
    control = str(channel_cfg.get("control_base") or "").rstrip("/")
    token = str(turnstile_token or "").strip()
    if not token:
        token = resolve_turnstile_token(channel_cfg, proxy=proxy, session=session)
    params: dict[str, Any] = {
        "email": email_text,
        "purpose": str(channel_cfg.get("verification_purpose") or "registration"),
    }
    params.update(_turnstile_param(channel_cfg, token))
    headers = _base_headers(channel_cfg)
    return _get(
        f"{control}/verification",
        channel_cfg=channel_cfg,
        proxy=proxy,
        session=session,
        headers=headers,
        params=params,
        timeout=timeout,
    )


def register(
    email: str,
    password: str,
    username: str,
    verification_code: str,
    *,
    channel_cfg: dict[str, Any],
    proxy: str | None = None,
    session: Any | None = None,
    timeout: float | None = None,
    turnstile_token: str = "",
    aff_code: str = "",
) -> dict[str, Any]:
    """POST {control}/user/register?turnstile=（classic new-api 全量体）。

    username/password 必填；password2 同 password。返回信封 data。
    """
    email_text = str(email or "").strip()
    password_text = str(password or "")
    username_text = str(username or "").strip()
    code_text = str(verification_code or "").strip()
    if not email_text or not password_text or not username_text or not code_text:
        raise NewApiRequestError(
            "register: email/password/username/verification_code required",
            status_code=400,
        )
    control = str(channel_cfg.get("control_base") or "").rstrip("/")
    token = str(turnstile_token or "").strip()
    if not token:
        token = resolve_turnstile_token(channel_cfg, proxy=proxy, session=session)
    body: dict[str, Any] = {
        "username": username_text,
        "password": password_text,
        "password2": password_text,
        "email": email_text,
        "verification_code": code_text.lower(),
        "wechat_verification_code": "",
        "aff_code": str(aff_code or channel_cfg.get("aff_code") or "").strip(),
    }
    headers = _base_headers(channel_cfg)
    params = _turnstile_param(channel_cfg, token)
    return _post(
        f"{control}/user/register",
        channel_cfg=channel_cfg,
        proxy=proxy,
        session=session,
        headers=headers,
        json_body=body,
        params=params,
        timeout=timeout,
    )


def _parse_login_identity(data: Any) -> dict[str, Any]:
    """从 login/self 响应 data 里取 user_id 与可选 access_token（兼容嵌套）。"""
    if not isinstance(data, dict):
        return {"user_id": None, "access_token": None, "data": data}
    # 兼容 data.user / data.content.user / data.content 嵌套
    nested: dict[str, Any] = data
    for key in ("user", "content"):
        cand = data.get(key)
        if isinstance(cand, dict):
            nested = cand
            break
    user_id: Any = nested.get("user_id")
    if user_id is None:
        user_id = nested.get("id")
    access_token = (
        nested.get("access_token")
        or nested.get("token")
        or nested.get("accessToken")
        or nested.get("id_token")
        or ""
    )
    try:
        user_id_int = int(user_id) if user_id is not None else None
    except (TypeError, ValueError):
        user_id_int = user_id
    return {
        "user_id": user_id_int,
        "access_token": str(access_token or "").strip() or None,
        "data": data,
    }


def login(
    username: str,
    password: str,
    *,
    channel_cfg: dict[str, Any],
    proxy: str | None = None,
    session: Any | None = None,
    timeout: float | None = None,
    turnstile_token: str = "",
) -> dict[str, Any]:
    """POST {control}/user/login?turnstile=。

    body {username, password}。成功写入 session cookie（需保持同一 session 调用后续端点）。
    返回 {"user_id": int|None, "access_token": str|None, "data": ...}。
    """
    username_text = str(username or "").strip()
    password_text = str(password or "")
    if not username_text or not password_text:
        raise NewApiAuthError("login: username and password required", status_code=401)
    control = str(channel_cfg.get("control_base") or "").rstrip("/")
    token = str(turnstile_token or "").strip()
    if not token:
        token = resolve_turnstile_token(channel_cfg, proxy=proxy, session=session)
    body = {"username": username_text, "password": password_text}
    headers = _base_headers(channel_cfg)
    params = _turnstile_param(channel_cfg, token)
    data = _post(
        f"{control}/user/login",
        channel_cfg=channel_cfg,
        proxy=proxy,
        session=session,
        headers=headers,
        json_body=body,
        params=params,
        timeout=timeout,
    )
    identity = _parse_login_identity(data)
    if identity.get("user_id") is None and isinstance(data, dict):
        # 兜底：login 成功但没 id 时，用 data 里的 id 字段
        identity["user_id"] = data.get("id") or data.get("user_id")
    return identity


def self_quota(
    *,
    user_id: Any,
    channel_cfg: dict[str, Any],
    proxy: str | None = None,
    session: Any | None = None,
    access_token: str = "",
    timeout: float | None = None,
) -> dict[str, Any]:
    """GET {control}/user/self → data.quota（原始 quota 点）+ aff_code。

    需要已登录 session（cookie）或 Bearer；未登录会 401 → NewApiAuthError。
    """
    control = str(channel_cfg.get("control_base") or "").rstrip("/")
    headers = _base_headers(channel_cfg, user_id=user_id, access_token=access_token)
    data = _get(
        f"{control}/user/self",
        channel_cfg=channel_cfg,
        proxy=proxy,
        session=session,
        headers=headers,
        timeout=timeout,
    )
    if not isinstance(data, dict):
        data = {}
    try:
        quota = int(data.get("quota") or 0)
    except (TypeError, ValueError):
        quota = 0
    return {
        "quota": quota,
        "aff_code": str(data.get("aff_code") or "").strip(),
        "data": data,
    }


def create_token(
    *,
    channel_cfg: dict[str, Any],
    proxy: str | None = None,
    session: Any | None = None,
    user_id: Any = None,
    access_token: str = "",
    name: str = "",
    models: str = "",
    unlimited_quota: bool = True,
    remain_quota: int = 0,
    expired_time: int = -1,
    subnet: str = "",
    timeout: float | None = None,
) -> dict[str, Any]:
    """POST {control}/token（TokenKeyInline：响应 data.key 直接给明文 sk-）。

    不要走 list→reveal 老流程。返回 {"key": str, "token_id": str, "data": dict}。
    """
    control = str(channel_cfg.get("control_base") or "").rstrip("/")
    path = str(channel_cfg.get("token_path") or "/token")
    token_name = str(name or "").strip() or str(channel_cfg.get("token_name") or "jovemage")
    body: dict[str, Any] = {
        "name": token_name,
        "models": str(models or ""),
        "unlimited_quota": bool(unlimited_quota),
        "remain_quota": int(remain_quota or 0),
        "expired_time": int(expired_time if expired_time is not None else -1),
        "subnet": str(subnet or ""),
    }
    headers = _base_headers(channel_cfg, user_id=user_id, access_token=access_token)
    data = _post(
        f"{control}{path}",
        channel_cfg=channel_cfg,
        proxy=proxy,
        session=session,
        headers=headers,
        json_body=body,
        timeout=timeout,
    )
    if not isinstance(data, dict):
        raise NewApiRequestError("create_token returned no data envelope", status_code=400)
    key = str(data.get("key") or "").strip()
    token_id = str(
        data.get("id") or data.get("token_id") or data.get("token") or data.get("sk") or ""
    ).strip()
    if not key:
        raise NewApiRequestError(
            "create_token response missing data.key (TokenKeyInline expected)",
            status_code=400,
        )
    return {"key": key, "token_id": token_id, "data": data}
