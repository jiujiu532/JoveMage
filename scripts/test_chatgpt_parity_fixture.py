# -*- coding: utf-8 -*-
"""Track D — ChatGPT 非流式/SSE/error Python golden/parity fixture 测试。

本测试启动 `scripts/chatgpt_upstream_fixture.py`（进程内 ThreadingHTTPServer），
用 stdlib `urllib.request` 流式读取各 scenario 的上游响应，冻结 ChatGPT 上游
（`/backend-api/conversation`）的确定性 golden 契约：

* SSE `data:` 帧顺序与 `GOLDEN[scenario]["events"]` 完全一致（含最终 `[DONE]`）；
* error scenario（auth_error/quota_error/upstream_error）返回 golden HTTP status/body；
* `format=json` 返回单一 JSON body（非 SSE 上游形状）；
* `/healthz` 与 sentinel requirements 端点形状；
* 鉴权（缺失/空 Bearer -> 401）与请求体校验（非法 JSON -> 400）。

**parity 契约**：本测试冻结的是**上游**契约。Go 侧 `internal/channels/chatgpt`
的 parity 测试（`fixture_parity_test.go`，需放入主仓库 Go module）以同一 golden
payload 驱动 Go client，断言下游 ChatEvent/错误/取消与下列期望一致：

    text_ok  -> 单个 EventDelta(text="Hello from ChatGPT fixture") + EventDone
    sse_ok   -> Go parser 按当前行为产出 EventDelta("Hello,") -> EventDelta("from the SSE fixture")
                -> EventEvent(server_ste_metadata) -> EventDone
                已知 parity 分歧（Track A 需修）：Go `asString` 对 patch value 做 TrimSpace，
                把 "Hello, " 裁成 "Hello,"，最终文本 "Hello,from the SSE fixture"；Python
                baseline（apply_patch_op）保留空格，产出 "Hello, from the SSE fixture"。
                ConversationID="conv-fixture-sse"
    blocked  -> client 返回 *Error{Kind: KindBlocked}
    slow     -> 外层 context deadline 后返回 context.DeadlineExceeded
    auth_error / quota_error / upstream_error
             -> 当前 Go client 将 transport stream 错误包装为 KindTemporary/503。
                这是已知分歧：Python baseline 会把 401 映射 invalid token、429 映射
                insufficient_quota；Go client 目前未在 conversation stream 路径按
                HTTP status 分类（Track A 需补齐）。

约束：仅使用 stdlib + 本 fixture；只绑定 loopback；不访问真实外网；不运行
Docker/数据库；不修改产品代码；不打开任何 Go flag。

运行（仓库根）：

    python -m unittest scripts.test_chatgpt_parity_fixture -v

或按 implement.md 的 scripts discovery：

    python -m unittest discover -s scripts -p '*test*.py' -v
"""
from __future__ import annotations

import importlib.util
import json
import pathlib
import threading
import time
import unittest
import urllib.error
import urllib.request
from typing import Any

ROOT = pathlib.Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location("chatgpt_fixture", ROOT / "scripts" / "chatgpt_upstream_fixture.py")
fixture = importlib.util.module_from_spec(SPEC)
assert SPEC.loader is not None
SPEC.loader.exec_module(fixture)


def _parse_frame(frame: str) -> Any:
    """把 SSE `data:` 帧解析回 golden 元素：`[DONE]` 保持字符串，其余 JSON 解码。"""
    if frame == "[DONE]":
        return frame
    return json.loads(frame)


class ChatGPTParityFixtureTests(unittest.TestCase):
    """进程内启动 golden fixture，冻结上游契约。"""

    def setUp(self) -> None:
        self.server = fixture.ChatGPTFixtureServer(("127.0.0.1", 0), default_scenario="text_ok")
        # poll_interval 调小，避免每个用例 shutdown 等待 0.5s。
        self.thread = threading.Thread(target=lambda: self.server.serve_forever(poll_interval=0.02), daemon=True)
        self.thread.start()
        # addCleanup 按 LIFO：先 shutdown（等待 serve_forever 退出），再 server_close。
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)
        host, port = self.server.server_address[:2]
        self.base_url = f"http://{host}:{port}"

    # -- helpers -------------------------------------------------------------

    def _request(self, path: str, *, body: Any = None, token: str = "fixture-token", headers: dict[str, str] | None = None):
        data = json.dumps(body).encode("utf-8") if body is not None else None
        req = urllib.request.Request(self.base_url + path, data=data, method="POST")
        if token:
            req.add_header("Authorization", "Bearer " + token)
        req.add_header("Content-Type", "application/json")
        for key, value in (headers or {}).items():
            req.add_header(key, value)
        try:
            resp = urllib.request.urlopen(req, timeout=5)
            return resp.status, resp.headers.get("Content-Type", ""), resp.read()
        except urllib.error.HTTPError as exc:
            return exc.code, exc.headers.get("Content-Type", ""), exc.read()

    def _conversation(self, scenario: str, *, token: str = "fixture-token") -> tuple[int, str, bytes]:
        return self._request(f"/backend-api/conversation?scenario={scenario}", body={"action": "next"}, token=token)

    def _sse_frames(self, scenario: str, *, token: str = "fixture-token") -> list[Any]:
        status, ctype, raw = self._conversation(scenario, token=token)
        self.assertEqual(status, 200, f"{scenario} status")
        self.assertEqual(ctype, "text/event-stream", f"{scenario} content type")
        return [_parse_frame(frame) for frame in fixture.parse_sse_frames(raw)]

    # -- healthz / requirements ----------------------------------------------

    def test_healthz(self) -> None:
        resp = urllib.request.urlopen(self.base_url + "/healthz", timeout=5)
        self.assertEqual(resp.status, 200)
        self.assertEqual(json.loads(resp.read()), {"ok": True})

    def test_sentinel_requirements_req_ok_shape(self) -> None:
        """req_ok 场景：prepare 返回 prepare_token，finalize 返回最终 token。"""
        status, ctype, raw = self._request("/backend-api/sentinel/chat-requirements/prepare?scenario=req_ok", body={"p": "gAAAAACabc"})
        self.assertEqual(status, 200)
        self.assertEqual(ctype, "application/json")
        payload = json.loads(raw)
        self.assertEqual(payload["arkose"]["required"], False)
        self.assertEqual(payload["proofofwork"]["required"], False)
        self.assertEqual(payload["turnstile"]["required"], False)
        self.assertEqual(payload["prepare_token"], "fixture-prepare-token")

        status, _, raw = self._request("/backend-api/sentinel/chat-requirements/finalize?scenario=req_ok", body={"prepare_token": "fixture-prepare-token"})
        self.assertEqual(status, 200)
        payload = json.loads(raw)
        self.assertEqual(payload["token"], "fixture-sentinel-token")
        self.assertEqual(payload["so_token"], "")

    def test_sentinel_requirements_anon_paths(self) -> None:
        for path in (
            "/backend-anon/sentinel/chat-requirements/prepare?scenario=req_ok",
            "/backend-anon/sentinel/chat-requirements/finalize?scenario=req_ok",
        ):
            body = {"p": "gAAAAACabc"} if "prepare" in path else {"prepare_token": "fixture-prepare-token"}
            status, _, raw = self._request(path, body=body)
            self.assertEqual(status, 200, path)

    def test_sentinel_requirements_proof_scenario(self) -> None:
        """req_proof：prepare 返回 PoW 挑战；finalize 校验 SHA3-512 proof token。"""
        status, _, raw = self._request("/backend-api/sentinel/chat-requirements/prepare?scenario=req_proof", body={"p": "gAAAAACabc"})
        self.assertEqual(status, 200)
        prepare = json.loads(raw)
        self.assertEqual(prepare["proofofwork"]["required"], True)
        self.assertEqual(prepare["proofofwork"]["seed"], "fixture-pow-seed")
        self.assertEqual(prepare["proofofwork"]["difficulty"], "00ff")

        # 本地生成合法 proof token，finalize 应 200。
        proof = fixture.generate_proof_token(prepare["proofofwork"]["seed"], prepare["proofofwork"]["difficulty"], "UA-parity")
        ok, _ = fixture.verify_proof_token(proof, prepare["proofofwork"]["seed"], prepare["proofofwork"]["difficulty"])
        self.assertTrue(ok, "fixture-generated proof must verify")
        status, _, raw = self._request(
            "/backend-api/sentinel/chat-requirements/finalize?scenario=req_proof",
            body={"prepare_token": prepare["prepare_token"], "proof_token": proof},
        )
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(raw)["token"], "fixture-sentinel-token-proof")

        # 非法 proof token 必须被 fixture 拒绝。
        status, _, raw = self._request(
            "/backend-api/sentinel/chat-requirements/finalize?scenario=req_proof",
            body={"prepare_token": prepare["prepare_token"], "proof_token": "gAAAAABbad"},
        )
        self.assertEqual(status, 400)
        self.assertIn("invalid proof_token", json.loads(raw)["error"])

    def test_sentinel_requirements_turnstile_scenario(self) -> None:
        status, _, raw = self._request("/backend-api/sentinel/chat-requirements/prepare?scenario=req_turnstile", body={"p": "gAAAAACabc"})
        self.assertEqual(status, 200)
        prepare = json.loads(raw)
        self.assertEqual(prepare["turnstile"]["required"], True)
        self.assertEqual(prepare["turnstile"]["dx"], "fixture-dx")

        # 缺 turnstile_token → 400；带 turnstile_token → 200。
        status, _, _ = self._request(
            "/backend-api/sentinel/chat-requirements/finalize?scenario=req_turnstile",
            body={"prepare_token": prepare["prepare_token"]},
        )
        self.assertEqual(status, 400)
        status, _, raw = self._request(
            "/backend-api/sentinel/chat-requirements/finalize?scenario=req_turnstile",
            body={"prepare_token": prepare["prepare_token"], "turnstile_token": "solved"},
        )
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(raw)["token"], "fixture-sentinel-token-turnstile")

    def test_sentinel_requirements_arkose_scenario(self) -> None:
        status, _, raw = self._request("/backend-api/sentinel/chat-requirements/prepare?scenario=req_arkose", body={"p": "gAAAAACabc"})
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(raw)["arkose"]["required"], True)

    def test_sentinel_requirements_prepare_error_scenarios(self) -> None:
        for scenario, want_status in (("req_prepare_401", 401), ("req_prepare_429", 429), ("req_prepare_500", 500)):
            status, _, raw = self._request(
                f"/backend-api/sentinel/chat-requirements/prepare?scenario={scenario}",
                body={"p": "gAAAAACabc"},
            )
            self.assertEqual(status, want_status, scenario)

    def test_sentinel_requirements_finalize_500(self) -> None:
        status, _, _ = self._request(
            "/backend-api/sentinel/chat-requirements/finalize?scenario=req_finalize_500",
            body={"prepare_token": "fixture-prepare-token"},
        )
        self.assertEqual(status, 500)

    def test_sentinel_requirements_missing_token(self) -> None:
        status, _, raw = self._request(
            "/backend-api/sentinel/chat-requirements/finalize?scenario=req_missing_token",
            body={"prepare_token": "fixture-prepare-missing"},
        )
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(raw)["token"], "")

    def test_sentinel_requirements_malformed_prepare(self) -> None:
        req = urllib.request.Request(
            self.base_url + "/backend-api/sentinel/chat-requirements/prepare?scenario=req_malformed",
            data=b"{}",
            method="POST",
        )
        req.add_header("Content-Type", "application/json")
        resp = urllib.request.urlopen(req, timeout=5)
        self.assertEqual(resp.status, 200)
        self.assertEqual(resp.read(), b"not-valid-json")

    def test_sentinel_requirements_missing_p_token_400(self) -> None:
        status, _, raw = self._request("/backend-api/sentinel/chat-requirements/prepare?scenario=req_ok", body={})
        self.assertEqual(status, 400)
        self.assertIn("missing requirements p token", json.loads(raw)["error"])

    def test_sentinel_requirements_missing_prepare_token_400(self) -> None:
        status, _, raw = self._request("/backend-api/sentinel/chat-requirements/finalize?scenario=req_ok", body={})
        self.assertEqual(status, 400)
        self.assertIn("missing prepare_token", json.loads(raw)["error"])

    # -- text_ok（非流式下游对应单帧上游 + [DONE]）----------------------------

    def test_text_ok_sse_frames_match_golden(self) -> None:
        frames = self._sse_frames("text_ok")
        self.assertEqual(frames, fixture.GOLDEN["text_ok"]["events"])
        self.assertEqual(frames[-1], "[DONE]")

    def test_text_ok_golden_text(self) -> None:
        self.assertEqual(fixture.golden_text("text_ok"), "Hello from ChatGPT fixture")

    def test_text_ok_conversation_id(self) -> None:
        frames = self._sse_frames("text_ok")
        first = frames[0]
        self.assertIsInstance(first, dict)
        self.assertEqual(first.get("conversation_id"), "conv-fixture-text")
        self.assertEqual(first["message"]["author"]["role"], "assistant")
        self.assertEqual(first["message"]["content"]["parts"], ["Hello from ChatGPT fixture"])

    # -- sse_ok（流式多帧顺序）-------------------------------------------------

    def test_sse_ok_frame_order_and_golden_text(self) -> None:
        frames = self._sse_frames("sse_ok")
        self.assertEqual(frames, fixture.GOLDEN["sse_ok"]["events"])
        # 两帧 patch delta，顺序固定：先 "Hello, " 再 "from the SSE fixture"。
        self.assertEqual(frames[0]["o"], "patch")
        self.assertEqual(frames[0]["v"][0]["v"], "Hello, ")
        self.assertEqual(frames[1]["v"][0]["v"], "from the SSE fixture")
        self.assertEqual(frames[2]["type"], "server_ste_metadata")
        self.assertEqual(frames[-1], "[DONE]")
        self.assertEqual(fixture.golden_text("sse_ok"), "Hello, from the SSE fixture")

    # -- blocked（moderation）--------------------------------------------------

    def test_blocked_moderation_frame_order(self) -> None:
        frames = self._sse_frames("blocked")
        self.assertEqual(frames, fixture.GOLDEN["blocked"]["events"])
        self.assertEqual(frames[0]["type"], "moderation")
        self.assertEqual(frames[0]["moderation_response"]["blocked"], True)
        self.assertEqual(frames[-1], "[DONE]")

    # -- slow（取消/超时窗口）--------------------------------------------------

    def test_slow_stream_has_delay_before_done(self) -> None:
        started = time.monotonic()
        frames = self._sse_frames("slow")
        elapsed = time.monotonic() - started
        self.assertEqual(frames[0]["o"], "patch")
        self.assertEqual(frames[-1], "[DONE]")
        # fixture 在最后一帧前固定延迟 600ms；断言至少 0.4s，证明取消窗口存在。
        self.assertGreaterEqual(elapsed, 0.4)

    # -- malformed（Go parser 已知放行）----------------------------------------

    def test_malformed_event_served_as_raw(self) -> None:
        status, ctype, raw = self._conversation("malformed")
        self.assertEqual(status, 200)
        frames = fixture.parse_sse_frames(raw)
        self.assertEqual(frames[0], "{not-valid-json")
        self.assertEqual(frames[-1], "[DONE]")

    # -- error scenarios -------------------------------------------------------

    def test_auth_error_status_and_body(self) -> None:
        status, ctype, raw = self._conversation("auth_error")
        self.assertEqual(status, 401)
        self.assertEqual(ctype, "application/json")
        self.assertEqual(json.loads(raw), {"error": "invalid_token"})

    def test_quota_error_status_and_body(self) -> None:
        status, _, raw = self._conversation("quota_error")
        self.assertEqual(status, 429)
        payload = json.loads(raw)
        self.assertEqual(payload["error"]["type"], "insufficient_quota")
        self.assertEqual(payload["error"]["code"], "insufficient_quota")

    def test_upstream_error_status_and_body(self) -> None:
        status, _, raw = self._conversation("upstream_error")
        self.assertEqual(status, 500)
        self.assertEqual(json.loads(raw), {"error": "internal server error"})

    # -- auth / body validation ------------------------------------------------

    def test_missing_bearer_401(self) -> None:
        status, _, raw = self._request("/backend-api/conversation?scenario=text_ok", token="")
        self.assertEqual(status, 401)
        self.assertEqual(json.loads(raw), {"error": "invalid_token"})

    def test_empty_bearer_401(self) -> None:
        status, _, raw = self._request(
            "/backend-api/conversation?scenario=text_ok",
            token="",
            headers={"Authorization": "Bearer "},
        )
        self.assertEqual(status, 401)

    def test_invalid_json_body_400(self) -> None:
        status, _, raw = self._request("/backend-api/conversation?scenario=text_ok", body="not-json")
        self.assertEqual(status, 400)

    def test_unknown_scenario_404(self) -> None:
        status, _, raw = self._conversation("does-not-exist")
        self.assertEqual(status, 404)
        self.assertEqual(json.loads(raw), {"error": "unknown scenario"})

    # -- non-SSE upstream shape（HTTPBridge.Do 非流式路径）---------------------

    def test_json_format_non_stream_shape(self) -> None:
        status, ctype, raw = self._request(
            "/backend-api/conversation?scenario=text_ok&format=json",
            body={"action": "next"},
        )
        self.assertEqual(status, 200)
        self.assertEqual(ctype, "application/json")
        payload = json.loads(raw)
        self.assertEqual(payload["scenario"], "text_ok")
        self.assertEqual(payload["conversation_id"], "conv-fixture-text")
        self.assertEqual(payload["text"], "Hello from ChatGPT fixture")
        self.assertEqual(payload["events"], fixture.GOLDEN["text_ok"]["events"])

    def test_unsupported_format_400(self) -> None:
        status, _, raw = self._request("/backend-api/conversation?scenario=text_ok&format=xml")
        self.assertEqual(status, 400)

    # -- reusable diff helper --------------------------------------------------

    def test_normalize_value_drops_ignored_keys(self) -> None:
        left = fixture.normalize_value({"id": "x", "created": 1, "a": {"trace_id": "t", "b": 2}})
        self.assertEqual(left, {"a": {"b": 2}})

    def test_diff_values_list_order_is_significant(self) -> None:
        diffs = list(fixture.diff_values(["a", "b"], ["b", "a"]))
        # 两个索引位都不同，list 顺序敏感。
        self.assertEqual(len(diffs), 2)
        self.assertEqual({path for path, _, _ in diffs}, {"$[0]", "$[1]"})

    def test_diff_values_null_vs_missing(self) -> None:
        diffs = list(fixture.diff_values({"a": None}, {}))
        self.assertEqual(len(diffs), 1)
        path, lv, rv = diffs[0]
        self.assertEqual(path, "$.a")
        self.assertIsNone(lv)
        self.assertIs(rv, fixture._MISSING)

    def test_diff_report_no_diff(self) -> None:
        self.assertEqual(fixture.diff_report({"x": [1, 2]}, {"x": [1, 2]}), "no diff")


if __name__ == "__main__":
    unittest.main()
