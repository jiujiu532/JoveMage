#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""JoveMage Track D — 本地 ChatGPT upstream golden fixture（确定性，离线）。

本模块是一个**可复用的本地 Python HTTP fixture**：它在一台 loopback 端口上模拟
ChatGPT 的 `POST /backend-api/conversation` SSE 端点，并返回确定性（golden）的
非流式/SSE/error 上游样本，供以下场景对照：

- Track A（ChatGPT 对话闭环）：Go `internal/channels/chatgpt` 的 client 经
  `internal/transport.HTTPBridge`（或测试专用 loopback transport）打到本 fixture，
  离线验证非流式/SSE/取消/错误与 Python baseline 的 parity。
- Track D（Python/Vue parity）：`scripts/test_chatgpt_parity_fixture.py` 启动本
  fixture，冻结上游 SSE 帧顺序、error status/body 与下游（OpenAI/Anthropic）预期。
- Python baseline 未来接入：`POST /backend-api/sentinel/chat-requirements/prepare`
  与 `finalize` 返回最小 requirements，可让 `services/openai_backend_api.py` 在
  base_url 指向本 fixture 时完成本地对话，不访问真实外网。

约束：仅使用 stdlib；只绑定 loopback；不访问真实外网；不运行 Docker/数据库；
不修改任何产品代码。Go flag 保持关闭，Python 仍是生产 owner。

用法（直接运行）：

    python scripts/chatgpt_upstream_fixture.py --port 0 --scenario text_ok

启动后向 stdout 打印一行 JSON：`{"host":"127.0.0.1","port":N}`，然后持续服务。

端点：

    GET  /healthz                                          -> {"ok":true}
    POST /backend-api/conversation[?scenario=NAME][&format=json]
    POST /backend-api/sentinel/chat-requirements/prepare   -> requirements prepare 响应
    POST /backend-api/sentinel/chat-requirements/finalize  -> requirements finalize 响应

`/backend-api/conversation` 要求 `Authorization: Bearer <token>`（缺失返回 401），
并校验请求体为合法 JSON（非法返回 400）。`scenario` 决定返回内容：

    text_ok         非流式文本：单条 assistant 消息 + `[DONE]`
    sse_ok          流式文本：两帧 patch delta + server_ste_metadata + `[DONE]`
    blocked         moderation blocked + `[DONE]`（Go client 返回 KindBlocked）
    slow            一帧后延迟再 `[DONE]`（取消/超时测试）
    malformed       非 JSON 载荷 + `[DONE]`（Go parser 目前按 raw 放行，属已知分歧）
    auth_error      HTTP 401 + JSON error body
    quota_error     HTTP 429 + insufficient_quota body
    upstream_error  HTTP 500 + JSON error body

requirements 端点同样读取 `scenario` 查询参数（默认 `req_ok`），覆盖
requirements/sentinel/PoW/Turnstile 边界的 prepare→finalize 闭环：

    req_ok            最小 requirements：无挑战，prepare_token + 最终 token
    req_proof         prepare 要求 proof-of-work（seed + difficulty="00ff"）；
                      finalize 校验 `gAAAAAB` proof token 的 SHA3-512 hashcash
    req_turnstile     prepare 要求 turnstile（dx）；finalize 校验 turnstile_token
    req_arkose        prepare 要求 arkose（Go client 返回 ErrArkoseRequired）
    req_missing_token finalize 返回空 token（Go client 返回 ErrMissingRequirementsToken）
    req_prepare_401    prepare 返回 HTTP 401（Go 分类为 auth）
    req_prepare_429    prepare 返回 HTTP 429（Go 分类为 quota）
    req_prepare_500    prepare 返回 HTTP 500（Go 分类为 temporary）
    req_finalize_500   finalize 返回 HTTP 500
    req_malformed     prepare 返回非 JSON 200 body

`format=json` 仅对 `text_ok` 生效：返回单一 JSON body（非 SSE 上游形状），用于
`transport.HTTPBridge.Do` 非流式路径的对照。
"""
from __future__ import annotations

import argparse
import base64
import hashlib
import json
import os
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any, Iterator
from urllib.parse import parse_qs, urlparse

CONVERSATION_PATH = "/backend-api/conversation"
REQUIREMENTS_PATHS = {
    "/backend-api/sentinel/chat-requirements/prepare",
    "/backend-api/sentinel/chat-requirements/finalize",
    "/backend-anon/sentinel/chat-requirements/prepare",
    "/backend-anon/sentinel/chat-requirements/finalize",
}

DEFAULT_REQUIREMENTS_SCENARIO = "req_ok"


def _requirements_prepare(
    *,
    arkose_required: bool = False,
    proofofwork_required: bool = False,
    seed: str = "",
    difficulty: str = "",
    turnstile_required: bool = False,
    dx: str = "",
    prepare_token: str = "fixture-prepare-token",
    uuid: str = "fixture-requirements-uuid",
) -> dict[str, Any]:
    return {
        "arkose": {"required": arkose_required},
        "proofofwork": {"required": proofofwork_required, "seed": seed, "difficulty": difficulty},
        "turnstile": {"required": turnstile_required, "dx": dx},
        "prepare_token": prepare_token,
        "uuid": uuid,
    }


def _requirements_finalize(*, token: str = "fixture-sentinel-token", so_token: str = "", uuid: str = "fixture-requirements-uuid") -> dict[str, Any]:
    return {"token": token, "so_token": so_token, "uuid": uuid}


# requirements 场景：prepare 返回 prepare_token + 挑战字段；finalize 返回最终 token。
REQUIREMENTS_SCENARIOS: dict[str, dict[str, Any]] = {
    "req_ok": {
        "prepare": _requirements_prepare(),
        "finalize": _requirements_finalize(),
    },
    "req_proof": {
        "prepare": _requirements_prepare(
            proofofwork_required=True,
            seed="fixture-pow-seed",
            difficulty="00ff",
            prepare_token="fixture-prepare-proof",
            uuid="fixture-uuid-proof",
        ),
        "finalize": _requirements_finalize(token="fixture-sentinel-token-proof", uuid="fixture-uuid-proof"),
    },
    "req_turnstile": {
        "prepare": _requirements_prepare(
            turnstile_required=True,
            dx="fixture-dx",
            prepare_token="fixture-prepare-turnstile",
            uuid="fixture-uuid-turnstile",
        ),
        "finalize": _requirements_finalize(token="fixture-sentinel-token-turnstile", uuid="fixture-uuid-turnstile"),
    },
    "req_arkose": {
        "prepare": _requirements_prepare(
            arkose_required=True,
            prepare_token="fixture-prepare-arkose",
            uuid="fixture-uuid-arkose",
        ),
        "finalize": _requirements_finalize(uuid="fixture-uuid-arkose"),
    },
    "req_missing_token": {
        "prepare": _requirements_prepare(prepare_token="fixture-prepare-missing", uuid="fixture-uuid-missing"),
        "finalize": _requirements_finalize(token="", uuid="fixture-uuid-missing"),
    },
}

# requirements error 场景：stage 决定哪个端点出错；malformed 返回非 JSON 200。
REQUIREMENTS_ERROR_SCENARIOS: dict[str, dict[str, Any]] = {
    "req_prepare_401": {"stage": "prepare", "status": 401, "payload": {"error": "invalid_token"}},
    "req_prepare_429": {
        "stage": "prepare",
        "status": 429,
        "payload": {"error": {"type": "insufficient_quota", "code": "insufficient_quota", "message": "quota exhausted"}},
    },
    "req_prepare_500": {"stage": "prepare", "status": 500, "payload": {"error": "boom"}},
    "req_finalize_500": {"stage": "finalize", "status": 500, "payload": {"error": "boom"}},
    "req_malformed": {"stage": "prepare", "malformed": True},
}


# ---------------------------------------------------------------------------
# PoW proof 验证/生成（与 Python utils.pow / Go internal/channels/chatgpt/pow.go
# 的 SHA3-512 hashcash 逐字节对齐）。fixture 只读 seed+difficulty 并重算 hash，
# 不解析 config 内容。
# ---------------------------------------------------------------------------


def verify_proof_token(proof_token: str, seed: str, difficulty: str) -> tuple[bool, str]:
    """验证 Go/Python 生成的 `gAAAAAB...` proof token 对给定 seed/difficulty 是否有效。"""
    if not isinstance(proof_token, str) or not proof_token.startswith("gAAAAAB"):
        return False, "missing prefix"
    encoded = proof_token[len("gAAAAAB"):].encode("utf-8")
    try:
        target = bytes.fromhex(difficulty)
    except ValueError:
        return False, "invalid difficulty"
    if not target:
        return False, "empty difficulty"
    diff_len = len(difficulty) // 2
    digest = hashlib.sha3_512(seed.encode("utf-8") + encoded).digest()
    if digest[:diff_len] <= target:
        return True, ""
    return False, "hash mismatch"


def _pow_config(user_agent: str) -> list[Any]:
    """与 Go powConfig 字段结构一致的确定性 config。"""
    return [
        3000,
        "Thu Aug 28 2026 12:00:00 GMT-0500 (Eastern Standard Time)",
        4294705152,
        1,
        user_agent,
        "https://chatgpt.com/backend-api/sentinel/sdk.js",
        "",
        "en-US",
        "en-US,es-US,en,es",
        1,
        "webdriver-false",
        "location",
        "window",
        1000,
        "00000000-0000-4000-8000-000000000000",
        "",
        8,
        0,
        0, 0, 0, 0, 0, 0,
        0,
    ]


def generate_proof_token(seed: str, difficulty: str, user_agent: str, limit: int = 500000) -> str:
    """本地生成合法 proof token，供 Python parity 测试证明 finalize 200 路径。"""
    target = bytes.fromhex(difficulty)
    diff_len = len(difficulty) // 2
    seed_bytes = seed.encode("utf-8")
    config = _pow_config(user_agent)
    static_1 = (json.dumps(config[:3], separators=(",", ":"), ensure_ascii=False)[:-1] + ",").encode()
    static_2 = ("," + json.dumps(config[4:9], separators=(",", ":"), ensure_ascii=False)[1:-1] + ",").encode()
    static_3 = ("," + json.dumps(config[10:], separators=(",", ":"), ensure_ascii=False)[1:]).encode()
    for i in range(limit):
        final_json = static_1 + str(i).encode() + static_2 + str(i >> 1).encode() + static_3
        encoded = base64.b64encode(final_json)
        digest = hashlib.sha3_512(seed_bytes + encoded).digest()
        if digest[:diff_len] <= target:
            return "gAAAAAB" + encoded.decode()
    raise RuntimeError("failed to generate proof token")

# ---------------------------------------------------------------------------
# Golden upstream payloads（单一来源：Python golden 测试与 Go parity 测试共用）
# ---------------------------------------------------------------------------


def _assistant_message(text: str, conversation_id: str) -> dict[str, Any]:
    return {
        "message": {
            "author": {"role": "assistant"},
            "content": {"content_type": "text", "parts": [text]},
        },
        "conversation_id": conversation_id,
    }


def _patch_append(conversation_id: str, text: str) -> dict[str, Any]:
    """ChatGPT 真实 patch 事件：`p` 位于内层 item，指向 assistant parts[0]。

    这是 Python `apply_text_patch` 与 Go `ApplyTextPatch` 都能识别的格式：
    外层 `o:"patch"` + `v:[{p:"/message/content/parts/0", o:"append", v:...}]`。
    """
    return {
        "conversation_id": conversation_id,
        "o": "patch",
        "v": [{"p": "/message/content/parts/0", "o": "append", "v": text}],
    }


# 约定：`[DONE]` 是字符串，其余是 dict（序列化后作为 SSE `data:` 载荷）。
GOLDEN: dict[str, dict[str, Any]] = {
    "text_ok": {
        "conversation_id": "conv-fixture-text",
        "text": "Hello from ChatGPT fixture",
        "events": [
            _assistant_message("Hello from ChatGPT fixture", "conv-fixture-text"),
            "[DONE]",
        ],
    },
    "sse_ok": {
        "conversation_id": "conv-fixture-sse",
        "text": "Hello, from the SSE fixture",
        "events": [
            _patch_append("conv-fixture-sse", "Hello, "),
            _patch_append("conv-fixture-sse", "from the SSE fixture"),
            {
                "conversation_id": "conv-fixture-sse",
                "type": "server_ste_metadata",
                "metadata": {"tool_invoked": False, "turn_use_case": "code_generation"},
            },
            "[DONE]",
        ],
    },
    "blocked": {
        "conversation_id": "conv-fixture-blocked",
        "events": [
            {
                "conversation_id": "conv-fixture-blocked",
                "type": "moderation",
                "moderation_response": {"blocked": True, "flagged": True},
            },
            "[DONE]",
        ],
    },
    "slow": {
        "conversation_id": "conv-fixture-slow",
        "text": "slow",
        "events": [
            _patch_append("conv-fixture-slow", "slow"),
            "[DONE]",
        ],
        "delay_before_done_ms": 600,
    },
    "malformed": {
        "conversation_id": "conv-fixture-malformed",
        "events": [
            "{not-valid-json",
            "[DONE]",
        ],
    },
}

# error scenarios：HTTP status + JSON body
ERROR_SCENARIOS: dict[str, tuple[int, dict[str, Any]]] = {
    "auth_error": (401, {"error": "invalid_token"}),
    "quota_error": (
        429,
        {
            "error": {
                "type": "insufficient_quota",
                "code": "insufficient_quota",
                "message": "quota exhausted",
            }
        },
    ),
    "upstream_error": (500, {"error": "internal server error"}),
}


def golden_sse_frames(scenario: str) -> list[Any]:
    """返回该 scenario 的 SSE data payload 列表（含 `[DONE]` 字符串）。"""
    if scenario not in GOLDEN:
        raise KeyError(f"unknown scenario: {scenario}")
    return list(GOLDEN[scenario]["events"])


def golden_text(scenario: str) -> str:
    """用与 Go parser 相同的累加规则计算该 scenario 的 golden 文本。

    目前规则：assistant 消息的 parts 拼接；patch `append` 顺序追加。
    仅用于测试内断言，不复制 Go 的完整 sanitize 逻辑。
    """
    text = ""
    for event in GOLDEN[scenario]["events"]:
        if not isinstance(event, dict):
            continue
        message = event.get("message")
        if isinstance(message, dict) and (message.get("author") or {}).get("role") == "assistant":
            content = message.get("content") or {}
            parts = content.get("parts") or []
            for part in parts:
                if isinstance(part, str):
                    text += part
            continue
        if event.get("o") == "patch":
            operations = event.get("v")
            if isinstance(operations, list):
                for item in operations:
                    if isinstance(item, dict) and item.get("o") == "append":
                        text += str(item.get("v") or "")
    return text


# ---------------------------------------------------------------------------
# Reusable parity diff helper（最小可复用 diff 工具）
# ---------------------------------------------------------------------------

# 请求/trace/时间/随机 id 在 parity 对照中必须忽略，不能当成差异。
IGNORED_KEYS: frozenset[str] = frozenset(
    {
        "id",
        "created",
        "request_id",
        "trace_id",
        "websocket_request_id",
        "parent_message_id",
        "conversation_id",
        "uuid",
        "token",
    }
)


_MISSING = object()  # 区分「键缺失」与「显式 null」


def normalize_value(value: Any, *, ignore_keys: frozenset[str] = IGNORED_KEYS) -> Any:
    """深拷贝并删除 ignore_keys；保持 dict 插入序与 list 顺序。

    用于把两条响应投影成可逐键比较的规范形状（脱敏/忽略易变字段）。
    """
    if isinstance(value, dict):
        return {
            key: normalize_value(item, ignore_keys=ignore_keys)
            for key, item in value.items()
            if key not in ignore_keys
        }
    if isinstance(value, list):
        return [normalize_value(item, ignore_keys=ignore_keys) for item in value]
    return value


def diff_values(
    left: Any,
    right: Any,
    *,
    ignore_keys: frozenset[str] = IGNORED_KEYS,
    path: str = "$",
) -> Iterator[tuple[str, Any, Any]]:
    """递归结构 diff，产出 `(path, left, right)` 不匹配三元组。

    - dict 按键比较（顺序无关）；list 按索引比较（顺序相关，SSE 顺序必须一致）。
    - 显式 None 与缺失键是不同状态：缺失侧以 `_MISSING` 表示，可与 `null` 区分。
    """
    if isinstance(left, dict) and isinstance(right, dict):
        for key in sorted(set(left) | set(right)):
            if key in ignore_keys:
                continue
            if key not in left:
                yield (f"{path}.{key}", _MISSING, right[key])
                continue
            if key not in right:
                yield (f"{path}.{key}", left[key], _MISSING)
                continue
            lv, rv = left[key], right[key]
            if lv is None and rv is None:
                continue
            yield from diff_values(lv, rv, ignore_keys=ignore_keys, path=f"{path}.{key}")
        return
    if isinstance(left, list) and isinstance(right, list):
        if len(left) != len(right):
            yield (path, left, right)
            return
        for index, (lv, rv) in enumerate(zip(left, right)):
            yield from diff_values(lv, rv, ignore_keys=ignore_keys, path=f"{path}[{index}]")
        return
    if left != right:
        yield (path, left, right)


def _diff_fmt(value: Any) -> str:
    if value is _MISSING:
        return "<missing>"
    return repr(value)


def diff_report(
    left: Any,
    right: Any,
    *,
    ignore_keys: frozenset[str] = IGNORED_KEYS,
    limit: int = 20,
) -> str:
    """把 `diff_values` 结果渲染成可读文本报告；差异数为 0 时返回 `no diff`。"""
    mismatches = list(diff_values(left, right, ignore_keys=ignore_keys))
    if not mismatches:
        return "no diff"
    lines = [f"{len(mismatches)} diff(s):"]
    for index, (path, lv, rv) in enumerate(mismatches[:limit], start=1):
        lines.append(f"  {index}. {path}\n     left:  {_diff_fmt(lv)}\n     right: {_diff_fmt(rv)}")
    if len(mismatches) > limit:
        lines.append(f"  ... and {len(mismatches) - limit} more")
    return "\n".join(lines)


# ---------------------------------------------------------------------------
# HTTP server
# ---------------------------------------------------------------------------


def format_sse(payloads: list[Any]) -> bytes:
    """把 payload 列表格式化为 SSE 文本（`data: <payload>\n\n`）。"""
    parts: list[str] = []
    for payload in payloads:
        if isinstance(payload, str):
            parts.append("data: " + payload + "\n\n")
        else:
            parts.append(
                "data: " + json.dumps(payload, ensure_ascii=False, separators=(",", ":")) + "\n\n"
            )
    return "".join(parts).encode("utf-8")


def parse_sse_frames(raw: bytes) -> list[str]:
    """把 SSE 文本解析回 `data:` payload 列表（供测试断言）。"""
    text = raw.decode("utf-8", errors="replace")
    frames: list[str] = []
    for block in text.split("\n\n"):
        data: list[str] = []
        for line in block.split("\n"):
            if line.startswith(":"):
                continue
            if line.startswith("data:"):
                data.append(line[5:].lstrip(" "))
        if data:
            frames.append("\n".join(data))
    return frames


class ChatGPTFixtureHandler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server: "ChatGPTFixtureServer"

    def log_message(self, _format: str, *args: Any) -> None:
        # 禁止把请求内容输出到 stderr。
        return

    def do_GET(self) -> None:
        parsed = urlparse(self.path)
        if parsed.path == "/healthz":
            self._json(200, {"ok": True})
            return
        self._json(404, {"error": "not found"})

    def do_POST(self) -> None:
        parsed = urlparse(self.path)
        if parsed.path == CONVERSATION_PATH:
            self._handle_conversation(parsed)
            return
        if parsed.path in REQUIREMENTS_PATHS:
            self._handle_requirements(parsed)
            return
        self._json(404, {"error": "not found"})

    # -- sentinel requirements ----------------------------------------------

    def _handle_requirements(self, parsed: urlparse.ParseResult) -> None:
        query = parse_qs(parsed.query)
        scenario = (query.get("scenario") or [self.server.default_requirements_scenario])[0]
        is_finalize = parsed.path.endswith("/finalize")

        # 先消费请求体，避免 Windows 上未读 body 导致连接 RST 中断响应读取。
        raw = self._read_body(self.server.max_request_bytes)
        if raw is None:
            return  # 已写出 400/413
        try:
            body = json.loads(raw) if raw else {}
        except json.JSONDecodeError:
            self._json(400, {"error": "invalid JSON body"})
            return
        if not isinstance(body, dict):
            self._json(400, {"error": "request body must be an object"})
            return

        error_spec = REQUIREMENTS_ERROR_SCENARIOS.get(scenario)
        if error_spec is not None and error_spec.get("stage") == ("finalize" if is_finalize else "prepare"):
            if error_spec.get("malformed"):
                self._raw(200, b"not-valid-json")
                return
            self._json(error_spec["status"], error_spec["payload"])
            return

        spec = REQUIREMENTS_SCENARIOS.get(scenario)
        if spec is None:
            spec = REQUIREMENTS_SCENARIOS["req_ok"]

        if is_finalize:
            if not (body.get("prepare_token") or ""):
                self._json(400, {"error": "missing prepare_token"})
                return
            prepare_spec = spec.get("prepare") or {}
            if (prepare_spec.get("proofofwork") or {}).get("required"):
                proof_token = body.get("proof_token") or ""
                ok, reason = verify_proof_token(
                    proof_token,
                    str((prepare_spec.get("proofofwork") or {}).get("seed") or ""),
                    str((prepare_spec.get("proofofwork") or {}).get("difficulty") or ""),
                )
                if not ok:
                    self._json(400, {"error": "invalid proof_token: " + reason})
                    return
            if (prepare_spec.get("turnstile") or {}).get("required"):
                if not (body.get("turnstile_token") or ""):
                    self._json(400, {"error": "missing turnstile_token"})
                    return
            self._json(200, spec["finalize"])
            return

        # prepare：p 必须是合法 requirements token 前缀。
        p_token = body.get("p") or ""
        if not isinstance(p_token, str) or not p_token.startswith("gAAAAAC"):
            self._json(400, {"error": "missing requirements p token"})
            return
        self._json(200, spec["prepare"])

    def _raw(self, status: int, raw: bytes) -> None:
        try:
            self.send_response(status)
            self.send_header("Content-Type", "text/plain")
            self.send_header("Content-Length", str(len(raw)))
            self.send_header("Connection", "close")
            self.end_headers()
            self.wfile.write(raw)
        except (BrokenPipeError, ConnectionResetError):
            pass
        finally:
            self.close_connection = True

    # -- conversation --------------------------------------------------------

    def _handle_conversation(self, parsed: urlparse.ParseResult) -> None:
        raw = self._read_body(self.server.max_request_bytes)
        if raw is None:
            return  # 已写出 400/413
        try:
            body = json.loads(raw) if raw else {}
        except json.JSONDecodeError:
            self._json(400, {"error": "invalid JSON body"})
            return
        if not isinstance(body, dict):
            self._json(400, {"error": "request body must be an object"})
            return

        auth = self.headers.get("Authorization", "")
        # 必须是非空 Bearer token；空 token 与缺失同样视为 401。
        if not auth.startswith("Bearer ") or len(auth) <= len("Bearer "):
            self._json(401, {"error": "invalid_token"})
            return

        query = parse_qs(parsed.query)
        scenario = (query.get("scenario") or [self.server.default_scenario])[0]
        if scenario in ERROR_SCENARIOS:
            status, payload = ERROR_SCENARIOS[scenario]
            self._json(status, payload)
            return
        if scenario not in GOLDEN:
            self._json(404, {"error": "unknown scenario"})
            return

        format_ = (query.get("format") or ["sse"])[0]
        if format_ == "json":
            golden = GOLDEN[scenario]
            self._json(
                200,
                {
                    "scenario": scenario,
                    "conversation_id": golden.get("conversation_id"),
                    "text": golden_text(scenario),
                    "events": golden["events"],
                },
            )
            return
        if format_ not in {"sse", "event-stream"}:
            self._json(400, {"error": "unsupported format"})
            return

        events = golden_sse_frames(scenario)
        delay_ms = int(GOLDEN[scenario].get("delay_before_done_ms", 0))
        self._stream_sse(events, delay_ms=delay_ms)

    def _stream_sse(self, events: list[Any], *, delay_ms: int) -> None:
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Connection", "close")
        self.end_headers()
        try:
            for index, event in enumerate(events):
                if isinstance(event, str):
                    payload = event
                else:
                    payload = json.dumps(event, ensure_ascii=False, separators=(",", ":"))
                self.wfile.write(("data: " + payload + "\n\n").encode("utf-8"))
                self.wfile.flush()
                # 在最后一个事件（通常是 [DONE]）前延迟，模拟慢上游/取消窗口。
                if delay_ms and index < len(events) - 1:
                    time.sleep(delay_ms / 1000.0)
        except (BrokenPipeError, ConnectionResetError):
            pass
        finally:
            self.close_connection = True

    # -- helpers -------------------------------------------------------------

    def _read_body(self, max_bytes: int) -> bytes | None:
        try:
            length = int(self.headers.get("Content-Length") or "0")
        except ValueError:
            self._json(400, {"error": "invalid Content-Length"})
            return None
        if length < 0:
            self._json(400, {"error": "invalid Content-Length"})
            return None
        if length > max_bytes:
            self._json(413, {"error": "request body too large"})
            return None
        return self.rfile.read(length) if length else b""

    def _json(self, status: int, value: dict[str, Any]) -> None:
        raw = json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        try:
            self.send_response(status)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(raw)))
            self.send_header("Connection", "close")
            self.end_headers()
            self.wfile.write(raw)
        except (BrokenPipeError, ConnectionResetError):
            pass
        finally:
            self.close_connection = True


class ChatGPTFixtureServer(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(
        self,
        address: tuple[str, int],
        *,
        default_scenario: str = "text_ok",
        max_request_bytes: int = 16 * 1024 * 1024,
        default_requirements_scenario: str = DEFAULT_REQUIREMENTS_SCENARIO,
    ) -> None:
        self.default_scenario = default_scenario
        self.max_request_bytes = max_request_bytes
        self.default_requirements_scenario = default_requirements_scenario
        super().__init__(address, ChatGPTFixtureHandler)


def _non_negative_int(value: str) -> int:
    parsed = int(value)
    if parsed < 0:
        raise argparse.ArgumentTypeError("port must be >= 0")
    return parsed


def main() -> None:
    parser = argparse.ArgumentParser(description="JoveMage local ChatGPT upstream golden fixture")
    parser.add_argument("--host", default=os.getenv("CHATGPT2API_FIXTURE_HOST", "127.0.0.1"))
    parser.add_argument("--port", type=_non_negative_int, default=int(os.getenv("CHATGPT2API_FIXTURE_PORT", "0")))
    parser.add_argument("--scenario", default=os.getenv("CHATGPT2API_FIXTURE_SCENARIO", "text_ok"))
    args = parser.parse_args()

    if args.host not in {"127.0.0.1", "localhost", "::1"}:
        parser.error("fixture only binds loopback; refusing non-loopback host")

    server = ChatGPTFixtureServer((args.host, args.port), default_scenario=args.scenario)
    host, port = server.server_address[:2]
    # Go 测试/外部 harness 靠这一行获取实际绑定端口。
    print(json.dumps({"host": host, "port": port}), flush=True)
    try:
        server.serve_forever(poll_interval=0.2)
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
