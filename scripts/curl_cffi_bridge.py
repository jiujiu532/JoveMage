#!/usr/bin/env python3
"""JoveMage 临时 curl_cffi transport helper。

本进程只负责 HTTP 传输，不包含账号选择、协议投影、日志、usage 或渠道业务。
默认仅监听 127.0.0.1；Go 主服务通过 HTTPBridge 调用本 helper。
"""

from __future__ import annotations

import argparse
import base64
import hmac
import ipaddress
import json
import os
import re
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any, Iterator
from urllib.parse import urlparse

from curl_cffi import requests

BRIDGE_TOKEN_HEADER = "X-JoveMage-Bridge-Token"
DEFAULT_MAX_REQUEST_BYTES = 16 * 1024 * 1024
DEFAULT_MAX_RESPONSE_BYTES = 16 * 1024 * 1024
DEFAULT_MAX_CHUNK_BYTES = 2 * 1024 * 1024

_AUTH_RE = re.compile(r"(?i)(authorization\s*[:=]\s*)(?:bearer\s+)?[^\s,;]+")
_BEARER_RE = re.compile(r"(?i)\bBearer\s+[^\s,;]+")
_SECRET_RE = re.compile(
    r"(?i)((?:access_token|refresh_token|id_token|cookie|password|api_key|secret|proxy)\s*[:=]\s*)[^\s,;]+"
)


def _safe_error(exc: BaseException) -> str:
    text = str(exc).strip() or exc.__class__.__name__
    text = _AUTH_RE.sub(r"\1[REDACTED]", text)
    text = _BEARER_RE.sub("Bearer [REDACTED]", text)
    text = _SECRET_RE.sub(r"\1[REDACTED]", text)
    return text[:300]


def _decode_body(value: object, max_bytes: int) -> bytes:
    if not value:
        return b""
    if not isinstance(value, str):
        raise ValueError("body_b64 must be a string")
    try:
        raw = base64.b64decode(value, validate=True)
    except Exception as exc:
        raise ValueError("body_b64 is invalid base64") from exc
    if len(raw) > max_bytes:
        raise ValueError("request body is too large")
    return raw


def _target_is_blocked(target: str) -> bool:
    parsed = urlparse(target)
    host = (parsed.hostname or "").lower().rstrip(".")
    if host in {"metadata.google.internal", "metadata", "instance-data.ec2.internal"}:
        return True
    try:
        address = ipaddress.ip_address(host)
    except ValueError:
        return False
    return address.is_link_local or address.is_unspecified or address.is_multicast


def _headers(value: object) -> dict[str, str]:
    if not isinstance(value, dict):
        return {}
    return {str(key): str(item) for key, item in value.items() if item is not None}


def _form(value: object) -> dict[str, list[str]]:
    if not isinstance(value, dict):
        return {}
    result: dict[str, list[str]] = {}
    for key, raw_values in value.items():
        values = raw_values if isinstance(raw_values, list) else [raw_values]
        result[str(key)] = [str(item) for item in values]
    return result


def _response_headers(response: requests.Response) -> dict[str, str]:
    return {str(key): str(value) for key, value in response.headers.items()}


def _iter_sse_payloads(response: requests.Response, max_chunk_bytes: int) -> Iterator[bytes]:
    pending = b""
    for chunk in response.iter_content():
        if not chunk:
            continue
        pending += bytes(chunk)
        if len(pending) > max_chunk_bytes * 2:
            raise ValueError("upstream SSE frame is too large")
        pending = pending.replace(b"\r\n", b"\n")
        while b"\n\n" in pending:
            block, pending = pending.split(b"\n\n", 1)
            data: list[bytes] = []
            for line in block.split(b"\n"):
                if line.startswith(b":"):
                    continue
                if line.startswith(b"data:"):
                    data.append(line[5:].lstrip(b" "))
            if not data:
                continue
            payload = b"\n".join(data)
            if len(payload) > max_chunk_bytes:
                raise ValueError("upstream SSE payload is too large")
            yield payload
    if pending.strip():
        data = [line[5:].lstrip(b" ") for line in pending.split(b"\n") if line.startswith(b"data:")]
        if data:
            payload = b"\n".join(data)
            if len(payload) > max_chunk_bytes:
                raise ValueError("upstream SSE payload is too large")
            yield payload


class BridgeServer(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(
        self,
        address: tuple[str, int],
        token: str,
        impersonate: str,
        verify: bool,
        max_request_bytes: int,
        max_response_bytes: int,
        max_chunk_bytes: int,
    ) -> None:
        super().__init__(address, BridgeHandler)
        self.bridge_token = token
        self.impersonate = impersonate
        self.verify = verify
        self.max_request_bytes = max_request_bytes
        self.max_response_bytes = max_response_bytes
        self.max_chunk_bytes = max_chunk_bytes


class BridgeHandler(BaseHTTPRequestHandler):
    server: BridgeServer
    protocol_version = "HTTP/1.1"

    def log_message(self, _format: str, *_args: object) -> None:
        # 禁止 BaseHTTPRequestHandler 将请求内容或 header 输出到 stderr。
        return

    def do_POST(self) -> None:
        if self.path not in {"/", "/v1/transport"}:
            self._json_error(404, "not found")
            return
        if not self._authorized():
            self._json_error(401, "bridge authentication failed")
            return
        try:
            request = self._read_request()
            self._transport(request)
        except ValueError as exc:
            self._json_error(400, _safe_error(exc))
        except Exception as exc:
            self._json_error(502, _safe_error(exc))

    def _authorized(self) -> bool:
        expected = self.server.bridge_token
        supplied = self.headers.get(BRIDGE_TOKEN_HEADER, "")
        if not expected or len(expected) != len(supplied):
            return False
        return hmac.compare_digest(expected, supplied)

    def _read_request(self) -> dict[str, Any]:
        length_text = self.headers.get("Content-Length", "0")
        try:
            length = int(length_text)
        except ValueError as exc:
            raise ValueError("invalid Content-Length") from exc
        if length <= 0 or length > self.server.max_request_bytes:
            raise ValueError("bridge request is empty or too large")
        raw = self.rfile.read(length)
        try:
            value = json.loads(raw)
        except Exception as exc:
            raise ValueError("bridge request is invalid JSON") from exc
        if not isinstance(value, dict):
            raise ValueError("bridge request must be an object")
        target = str(value.get("url") or "").strip()
        parsed = urlparse(target)
        if parsed.scheme not in {"http", "https"} or not parsed.netloc:
            raise ValueError("upstream URL must use http or https")
        if _target_is_blocked(target):
            raise ValueError("upstream URL target is blocked")
        return value

    def _transport(self, request: dict[str, Any]) -> None:
        method = str(request.get("method") or "POST").strip().upper()
        target = str(request.get("url") or "").strip()
        headers = _headers(request.get("headers"))
        body = _decode_body(request.get("body_b64"), self.server.max_request_bytes)
        form = _form(request.get("form"))
        proxy = str(request.get("proxy") or "").strip()
        timeout_ms = max(0, int(request.get("timeout_ms") or 0))
        timeout = timeout_ms / 1000 if timeout_ms else 300
        stream = bool(request.get("stream"))

        kwargs: dict[str, Any] = {
            "method": method,
            "url": target,
            "headers": headers,
            "timeout": timeout,
            "stream": True,
        }
        if proxy:
            kwargs["proxy"] = proxy
        if body:
            kwargs["data"] = body
        elif form:
            kwargs["data"] = form

        session = requests.Session(impersonate=self.server.impersonate, verify=self.server.verify)
        response: requests.Response | None = None
        try:
            response = session.request(**kwargs)
            if stream:
                self._write_stream(response)
            else:
                self._write_response(response)
        finally:
            if response is not None:
                try:
                    response.close()
                except Exception:
                    pass
            session.close()

    def _write_response(self, response: requests.Response) -> None:
        chunks: list[bytes] = []
        size = 0
        for chunk in response.iter_content():
            if not chunk:
                continue
            raw = bytes(chunk)
            size += len(raw)
            if size > self.server.max_response_bytes:
                raise ValueError("upstream response is too large")
            chunks.append(raw)
        payload = {
            "status": int(response.status_code),
            "headers": _response_headers(response),
            "body_b64": base64.b64encode(b"".join(chunks)).decode("ascii"),
        }
        self._json(200, payload)

    def _write_stream(self, response: requests.Response) -> None:
        self.send_response(200)
        self.send_header("Content-Type", "application/x-ndjson")
        self.send_header("Cache-Control", "no-cache")
        self.send_header("Connection", "close")
        self.end_headers()
        self._frame({"status": int(response.status_code), "headers": _response_headers(response)})
        try:
            for payload in _iter_sse_payloads(response, self.server.max_chunk_bytes):
                self._frame({"chunk_b64": base64.b64encode(payload).decode("ascii")})
            self._frame({"done": True})
        except Exception as exc:
            self._frame({"error": _safe_error(exc), "done": True})
        self.close_connection = True

    def _frame(self, value: dict[str, Any]) -> None:
        raw = json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode("utf-8") + b"\n"
        self.wfile.write(raw)
        self.wfile.flush()

    def _json_error(self, status: int, message: str) -> None:
        self._json(status, {"error": message})

    def _json(self, status: int, value: dict[str, Any]) -> None:
        raw = json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.send_header("Connection", "close")
        self.end_headers()
        self.wfile.write(raw)
        self.close_connection = True


def _positive_int(value: str) -> int:
    parsed = int(value)
    if parsed <= 0:
        raise argparse.ArgumentTypeError("value must be positive")
    return parsed


def main() -> None:
    parser = argparse.ArgumentParser(description="JoveMage curl_cffi transport helper")
    parser.add_argument("--host", default=os.getenv("CHATGPT2API_CURL_BRIDGE_HOST", "127.0.0.1"))
    parser.add_argument("--port", type=int, default=int(os.getenv("CHATGPT2API_CURL_BRIDGE_PORT", "5073")))
    parser.add_argument("--token", default=os.getenv("CHATGPT2API_CURL_BRIDGE_TOKEN", ""))
    parser.add_argument("--impersonate", default=os.getenv("CHATGPT2API_CURL_BRIDGE_IMPERSONATE", "chrome110"))
    parser.add_argument("--skip-ssl-verify", action="store_true")
    parser.add_argument("--max-request-bytes", type=_positive_int, default=DEFAULT_MAX_REQUEST_BYTES)
    parser.add_argument("--max-response-bytes", type=_positive_int, default=DEFAULT_MAX_RESPONSE_BYTES)
    parser.add_argument("--max-chunk-bytes", type=_positive_int, default=DEFAULT_MAX_CHUNK_BYTES)
    parser.add_argument("--allow-remote-bind", action="store_true")
    args = parser.parse_args()

    if args.host not in {"127.0.0.1", "localhost", "::1"} and not args.allow_remote_bind:
        parser.error("non-loopback bind requires --allow-remote-bind")
    if not args.token:
        parser.error("curl_cffi bridge requires --token")

    server = BridgeServer(
        (args.host, args.port),
        token=args.token,
        impersonate=args.impersonate,
        verify=not args.skip_ssl_verify,
        max_request_bytes=args.max_request_bytes,
        max_response_bytes=args.max_response_bytes,
        max_chunk_bytes=args.max_chunk_bytes,
    )
    print(f"curl_cffi bridge listening on {args.host}:{args.port}", flush=True)
    try:
        server.serve_forever(poll_interval=0.5)
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
