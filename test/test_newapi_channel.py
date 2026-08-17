"""new-api 共享渠道（ELSS/ToksHub）mock 单测：auth / client / errors / register worker / registry。

全部用 unittest.mock 打桩 curl_cffi，不打真实上游。
"""

from __future__ import annotations

import json
import os
import unittest
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.backends import newapi_auth as na  # noqa: E402
from services.backends import newapi_client as nc  # noqa: E402
from services.backends import newapi_errors as ne  # noqa: E402
from services.register import newapi_register as nr  # noqa: E402
from services.register import registry as reg  # noqa: E402


class _FakeResponse:
    def __init__(
        self,
        *,
        status_code: int = 200,
        text: str = "",
        json_data: object = None,
        headers: dict | None = None,
        content: bytes = b"",
    ) -> None:
        self.status_code = status_code
        self.text = text
        self._json_data = json_data
        self.headers = headers or {}
        self.content = content

    def json(self):
        if self._json_data is not None:
            return self._json_data
        return json.loads(self.text)


def _patch_request(calls: list, *, json_data: object = None):
    """patch newapi_auth / newapi_client 共享的 curl_requests.request / get / post。

    两个模块 import 的是同一个 curl_requests 模块对象，patch 一次即可同时覆盖。
    """
    from contextlib import ExitStack

    request_json = json_data if json_data is not None else {"success": True, "data": {}}

    def _req_side_effect(*args, **kwargs):
        calls.append({"args": args, "kwargs": kwargs})
        return _FakeResponse(text="{}", json_data=request_json)

    def _get_side_effect(*args, **kwargs):
        calls.append({"args": args, "kwargs": kwargs})
        return _FakeResponse(text="{}", json_data=request_json)

    def _post_side_effect(*args, **kwargs):
        calls.append({"args": args, "kwargs": kwargs})
        return _FakeResponse(text="{}", json_data=request_json)

    stack = ExitStack()
    stack.enter_context(
        mock.patch.object(na.curl_requests, "request", side_effect=_req_side_effect)
    )
    stack.enter_context(
        mock.patch.object(na.curl_requests, "get", side_effect=_get_side_effect)
    )
    stack.enter_context(
        mock.patch.object(na.curl_requests, "post", side_effect=_post_side_effect)
    )
    return stack


class NewApiErrorsTests(unittest.TestCase):
    def test_verification_code_error_is_request_error(self) -> None:
        exc = ne.classify_biz_message("Verification code error or expired")
        self.assertIsInstance(exc, ne.NewApiRequestError)
        self.assertFalse(ne.is_rotatable_error(exc))

    def test_bad_login_is_auth_error(self) -> None:
        exc = ne.classify_biz_message(
            "username or password is wrong, or user has been banned: x"
        )
        self.assertIsInstance(exc, ne.NewApiAuthError)
        self.assertTrue(ne.is_rotatable_error(exc))

    def test_insufficient_quota_is_credits_exhausted(self) -> None:
        exc = ne.classify_biz_message("insufficient quota")
        self.assertIsInstance(exc, ne.NewApiCreditsExhausted)
        self.assertTrue(ne.is_rotatable_error(exc))

    def test_rate_limit_is_temporary(self) -> None:
        exc = ne.classify_biz_message("The service is busy right now. Please try again later.")
        self.assertIsInstance(exc, ne.NewApiUpstreamTemporary)
        self.assertTrue(ne.is_rotatable_error(exc))

    def test_retryable_status(self) -> None:
        self.assertTrue(ne.is_retryable_status(429))
        self.assertTrue(ne.is_retryable_status(503))
        self.assertFalse(ne.is_retryable_status(400))


class NewApiChannelConfigTests(unittest.TestCase):
    def test_known_site_defaults(self) -> None:
        cfg = na.channel_config("elss")
        self.assertEqual(cfg["control_base"], "https://elss.ai/api")
        self.assertEqual(cfg["api_base"], "https://api.elss.ai")
        self.assertEqual(cfg["site_origin"], "https://elss.ai")
        self.assertEqual(cfg["quota_per_unit"], 500_000)
        self.assertEqual(cfg["turnstile"], "none")
        cfg2 = na.channel_config("tokshub")
        self.assertEqual(cfg2["control_base"], "https://tokshub.com/api")
        self.assertEqual(cfg2["api_base"], "https://api.tokshub.com")

    def test_config_section_overrides(self) -> None:
        from services.config import config as app_config

        with mock.patch.object(
            app_config,
            "_channel_section",
            return_value={
                "control_base": "https://custom.example/api",
                "api_base": "https://api.custom.example",
                "turnstile": "manual",
                "turnstile_manual_token": "tok-123",
                "quota_per_unit": 1000,
            },
        ):
            cfg = na.channel_config("elss")
        self.assertEqual(cfg["control_base"], "https://custom.example/api")
        self.assertEqual(cfg["api_base"], "https://api.custom.example")
        self.assertEqual(cfg["turnstile"], "manual")
        self.assertEqual(cfg["turnstile_manual_token"], "tok-123")
        self.assertEqual(cfg["quota_per_unit"], 1000)

    def test_invalid_turnstile_mode_falls_back_none(self) -> None:
        from services.config import config as app_config

        with mock.patch.object(
            app_config,
            "_channel_section",
            return_value={"turnstile": "banana"},
        ):
            cfg = na.channel_config("elss")
        self.assertEqual(cfg["turnstile"], "none")

    def test_quota_to_cents(self) -> None:
        # 500000 点 = $1 = 100 cents
        self.assertEqual(na.quota_to_cents(500000, 500000), 100)
        # 100000 点（ELSS 免费 $0.20）= 20 cents
        self.assertEqual(na.quota_to_cents(100000, 500000), 20)
        self.assertEqual(na.quota_to_cents(0, 500000), 0)
        self.assertEqual(na.quota_to_cents(95000, 500000), 19)

    def test_channel_config_exposes_quota_divisor(self) -> None:
        cfg = na.channel_config("elss")
        self.assertEqual(cfg["quota_divisor"], 500_000)
        self.assertEqual(cfg["quota_per_unit"], 500_000)

    def test_channel_config_uses_reloading_config_store_api(self) -> None:
        # 必须走 ConfigStore 公开 channel_config（reload_if_changed），而非私有 _channel_section
        from services.config import config as app_config

        with mock.patch.object(
            app_config,
            "channel_config",
            return_value={"turnstile": "manual", "turnstile_manual_token": "tok-reload"},
        ) as mock_cc:
            cfg = na.channel_config("elss")
        mock_cc.assert_called_once_with("elss")
        self.assertEqual(cfg["turnstile"], "manual")
        self.assertEqual(cfg["turnstile_manual_token"], "tok-reload")


class NewApiChannelConfigStoreTests(unittest.TestCase):
    """channel_config 经 ConfigStore 公开 API（会 reload）读 channels.<id>.*。"""

    def setUp(self) -> None:
        from services.config import config as app_config

        self._orig_data = app_config.data
        self._mtime_patch = mock.patch.object(
            app_config, "_config_mtime_ns", return_value=app_config._loaded_mtime_ns
        )
        self._mtime_patch.start()
        self.addCleanup(self._mtime_patch.stop)
        self.addCleanup(self._restore_data)

    def _restore_data(self) -> None:
        from services.config import config as app_config

        app_config.data = self._orig_data

    def test_section_from_config_store_merged(self) -> None:
        from services.config import config as app_config

        app_config.data = {
            "channels": {
                "elss": {
                    "control_base": "https://c.example/api",
                    "api_base": "https://api.c.example",
                    "turnstile": "manual",
                    "turnstile_manual_token": "tok-1",
                    "default_model": "gpt-image-2",
                    "upstream_model": "gpt-image-2-v2",
                }
            }
        }
        cfg = na.channel_config("elss")
        self.assertEqual(cfg["control_base"], "https://c.example/api")
        self.assertEqual(cfg["api_base"], "https://api.c.example")
        self.assertEqual(cfg["turnstile"], "manual")
        self.assertEqual(cfg["turnstile_manual_token"], "tok-1")
        self.assertEqual(cfg["default_model"], "gpt-image-2")
        self.assertEqual(cfg["upstream_model"], "gpt-image-2-v2")

    def test_flat_fallback_still_applies_via_config_store(self) -> None:
        from services.config import config as app_config

        app_config.data = {
            "elss_control_base": "https://flat.example/api",
            "elss_base_url": "https://flat-api.example",
            "channels": {
                "elss": {
                    "control_base": "https://nested.example/api",
                    "api_base": "https://nested-api.example",
                }
            },
        }
        cfg = na.channel_config("elss")
        # nested 优先
        self.assertEqual(cfg["control_base"], "https://nested.example/api")
        self.assertEqual(cfg["api_base"], "https://nested-api.example")


class NewApiTurnstileTests(unittest.TestCase):
    def test_none_mode_returns_empty_token(self) -> None:
        cfg = na.channel_config("elss")
        self.assertEqual(na.resolve_turnstile_token(cfg), "")

    def test_manual_mode_returns_token(self) -> None:
        cfg = na.channel_config("elss")
        cfg["turnstile"] = "manual"
        cfg["turnstile_manual_token"] = "tok-manual"
        self.assertEqual(na.resolve_turnstile_token(cfg), "tok-manual")

    def test_manual_missing_token_raises(self) -> None:
        cfg = na.channel_config("elss")
        cfg["turnstile"] = "manual"
        cfg["turnstile_manual_token"] = ""
        with self.assertRaises(ne.NewApiNeedTurnstile):
            na.resolve_turnstile_token(cfg)

    def test_detect_disabled_returns_empty(self) -> None:
        cfg = na.channel_config("elss")
        cfg["turnstile"] = "detect"
        with _patch_request([], json_data={"success": True, "data": {"turnstile_check": False}}):
            self.assertEqual(na.resolve_turnstile_token(cfg), "")

    def test_detect_enabled_uses_manual_solver(self) -> None:
        cfg = na.channel_config("elss")
        cfg["turnstile"] = "detect"
        cfg["turnstile_solver"] = "manual"
        cfg["turnstile_manual_token"] = "tok-detect"
        with _patch_request([], json_data={"success": True, "data": {"turnstile_check": True}}):
            self.assertEqual(na.resolve_turnstile_token(cfg), "tok-detect")


class NewApiTurnstileLocalTests(unittest.TestCase):
    """newapi detect + turnstile_solver=local：公共本地 solver 求解 + 兜底链。"""

    @staticmethod
    def _detect_json(*, enabled: bool = True, sitekey: str = "sk-0x-status") -> dict:
        return {
            "success": True,
            "data": {"turnstile_check": enabled, "turnstile_site_key": sitekey},
        }

    def _cfg(self, **overrides) -> dict:
        cfg = na.channel_config("elss")
        cfg["turnstile"] = "detect"
        cfg["turnstile_solver"] = "local"
        cfg.update(overrides)
        return cfg

    def test_detect_local_success_via_alias(self) -> None:
        # turnstile_solver=local 是公共本地 solver 的 mirror alias：命中即调 solve_turnstile
        cfg = self._cfg(turnstile_manual_token="tok-manual")
        with (
            _patch_request([], json_data=self._detect_json()),
            mock.patch("services.solver.solve_turnstile", return_value="tok-local") as m,
        ):
            token = na.resolve_turnstile_token(cfg, proxy="socks5://p:1080")
        self.assertEqual(token, "tok-local")
        m.assert_called_once()
        kwargs = m.call_args.kwargs
        self.assertEqual(kwargs["page_url"], "https://elss.ai")
        self.assertEqual(kwargs["site_key"], "sk-0x-status")
        self.assertEqual(kwargs["proxy"], "socks5://p:1080")
        self.assertEqual(kwargs["max_attempts"], 2)
        self.assertEqual(kwargs["budget_seconds"], 60.0)

    def test_detect_local_sitekey_prefers_status_over_config(self) -> None:
        cfg = self._cfg(turnstile_site_key="sk-cfg")
        with (
            _patch_request([], json_data=self._detect_json(sitekey="sk-status")),
            mock.patch("services.solver.solve_turnstile", return_value="tok-local") as m,
        ):
            na.resolve_turnstile_token(cfg)
        self.assertEqual(m.call_args.kwargs["site_key"], "sk-status")

    def test_detect_local_sitekey_config_fallback_when_status_empty(self) -> None:
        cfg = self._cfg(turnstile_site_key="sk-cfg")
        with (
            _patch_request([], json_data=self._detect_json(sitekey="")),
            mock.patch("services.solver.solve_turnstile", return_value="tok-local") as m,
        ):
            na.resolve_turnstile_token(cfg)
        self.assertEqual(m.call_args.kwargs["site_key"], "sk-cfg")

    def test_detect_local_passes_proxy(self) -> None:
        cfg = self._cfg()
        with (
            _patch_request([], json_data=self._detect_json()),
            mock.patch("services.solver.solve_turnstile", return_value="tok-local") as m,
        ):
            na.resolve_turnstile_token(cfg, proxy="socks5://u:p@h:1080")
        self.assertEqual(m.call_args.kwargs["proxy"], "socks5://u:p@h:1080")

    def test_detect_local_solver_failure_falls_back_manual(self) -> None:
        cfg = self._cfg(
            turnstile_manual_token="tok-manual",
            flaresolverr_url="http://fs:8191",
        )
        with (
            _patch_request([], json_data=self._detect_json()),
            mock.patch("services.solver.solve_turnstile", side_effect=RuntimeError("solver down")),
        ):
            token = na.resolve_turnstile_token(cfg)
        self.assertEqual(token, "tok-manual")

    def test_detect_local_solver_failure_falls_back_flaresolverr(self) -> None:
        cfg = self._cfg(turnstile_manual_token="", flaresolverr_url="http://fs:8191")
        fs_json = {
            "solution": {
                "cookies": [{"name": "cf-turnstile-response", "value": "tok-fs"}]
            }
        }
        with (
            mock.patch.object(
                na.curl_requests,
                "request",
                return_value=_FakeResponse(text="{}", json_data=self._detect_json()),
            ),
            mock.patch.object(
                na.curl_requests,
                "post",
                return_value=_FakeResponse(text="{}", json_data=fs_json),
            ),
            mock.patch("services.solver.solve_turnstile", side_effect=RuntimeError("solver down")),
        ):
            token = na.resolve_turnstile_token(cfg)
        self.assertEqual(token, "tok-fs")

    def test_detect_local_solver_exception_no_fallback_raises_need_turnstile(self) -> None:
        # 裸 solver 异常必须收敛为 NewApiNeedTurnstile，避免污染域名拉黑判定
        cfg = self._cfg(turnstile_manual_token="", flaresolverr_url="")
        with (
            _patch_request([], json_data=self._detect_json()),
            mock.patch("services.solver.solve_turnstile", side_effect=RuntimeError("boom")),
        ):
            with self.assertRaises(ne.NewApiNeedTurnstile):
                na.resolve_turnstile_token(cfg)

    def test_detect_local_no_sitekey_no_fallback_raises(self) -> None:
        cfg = self._cfg(turnstile_manual_token="", flaresolverr_url="")
        with (
            _patch_request([], json_data=self._detect_json(sitekey="")),
            mock.patch("services.solver.solve_turnstile") as m,
        ):
            with self.assertRaises(ne.NewApiNeedTurnstile):
                na.resolve_turnstile_token(cfg)
        m.assert_not_called()


class NewApiAuthFlowTests(unittest.TestCase):
    def test_verification_builds_query(self) -> None:
        calls: list = []
        with _patch_request(calls, json_data={"success": True, "data": {}}):
            na.verification("a@b.com", channel_cfg=na.channel_config("elss"))
        req = calls[0]
        self.assertEqual(req["args"][0], "GET")
        self.assertIn("verification", req["args"][1])
        params = req["kwargs"]["params"]
        self.assertEqual(params["email"], "a@b.com")
        self.assertEqual(params["purpose"], "registration")
        self.assertIn("turnstile", params)

    def test_register_lowercases_otp_and_sends_full_body(self) -> None:
        calls: list = []
        with _patch_request(calls, json_data={"success": True, "data": {"id": 7}}):
            na.register(
                "a@b.com",
                "Passw0rd!",
                "user",
                "AbC123",
                channel_cfg=na.channel_config("elss"),
            )
        req = calls[0]
        self.assertEqual(req["args"][0], "POST")
        self.assertIn("/user/register", req["args"][1])
        body = req["kwargs"]["json"]
        self.assertEqual(body["verification_code"], "abc123")
        self.assertEqual(body["password"], "Passw0rd!")
        self.assertEqual(body["password2"], "Passw0rd!")

    def test_login_parses_user_id_and_token(self) -> None:
        calls: list = []
        data = {"success": True, "data": {"id": 42, "username": "u", "access_token": "jwt-xxx"}}
        with _patch_request(calls, json_data=data):
            identity = na.login("u", "p", channel_cfg=na.channel_config("elss"))
        self.assertEqual(identity["user_id"], 42)
        self.assertEqual(identity["access_token"], "jwt-xxx")

    def test_login_parses_nested_user(self) -> None:
        calls: list = []
        data = {"success": True, "data": {"user": {"user_id": 99}}}
        with _patch_request(calls, json_data=data):
            identity = na.login("u", "p", channel_cfg=na.channel_config("elss"))
        self.assertEqual(identity["user_id"], 99)

    def test_self_quota_reads_quota(self) -> None:
        calls: list = []
        data = {"success": True, "data": {"quota": 500000, "aff_code": "AFF1"}}
        with _patch_request(calls, json_data=data):
            result = na.self_quota(user_id=1, channel_cfg=na.channel_config("elss"))
        self.assertEqual(result["quota"], 500000)
        self.assertEqual(result["aff_code"], "AFF1")
        headers = calls[0]["kwargs"]["headers"]
        self.assertEqual(headers.get("New-Api-User"), "1")

    def test_create_token_reads_inline_key(self) -> None:
        calls: list = []
        data = {"success": True, "data": {"key": "sk-abc", "id": "tok_1a2b"}}
        with _patch_request(calls, json_data=data):
            result = na.create_token(channel_cfg=na.channel_config("elss"))
        self.assertEqual(result["key"], "sk-abc")
        self.assertEqual(result["token_id"], "tok_1a2b")
        body = calls[0]["kwargs"]["json"]
        self.assertEqual(body["unlimited_quota"], True)
        self.assertEqual(body["expired_time"], -1)

    def test_create_token_missing_key_raises(self) -> None:
        with _patch_request([], json_data={"success": True, "data": {"id": "x"}}):
            with self.assertRaises(ne.NewApiRequestError):
                na.create_token(channel_cfg=na.channel_config("elss"))

    def test_business_failure_envelope_raises(self) -> None:
        with _patch_request(
            [],
            json_data={"success": False, "message": "Verification code error or expired"},
        ):
            with self.assertRaises(ne.NewApiRequestError):
                na.register("a@b.com", "p", "u", "000000", channel_cfg=na.channel_config("elss"))


class NewApiClientTests(unittest.TestCase):
    def test_generate_image_posts_bearer(self) -> None:
        calls: list = []
        data = {
            "created": 123,
            "data": [{"url": "https://cdn.example/a.png", "revised_prompt": "cat"}],
            "usage": {"prompt_tokens": 1},
        }
        with _patch_request(calls, json_data=data):
            result = nc.generate_image(
                "sk-key",
                "a cat",
                model="gpt-image-2",
                channel_cfg=na.channel_config("elss"),
            )
        req = calls[0]
        self.assertEqual(req["args"][0], "POST")
        self.assertIn("/v1/images/generations", req["args"][1])
        self.assertEqual(req["kwargs"]["headers"]["authorization"], "Bearer sk-key")
        self.assertEqual(result["data"][0]["url"], "https://cdn.example/a.png")

    def test_generate_image_parses_sse(self) -> None:
        calls: list = []
        sse_body = (
            'data: {"type":"image_generation.completed","created_at":1700000000,'
            '"url":"https://cdn.example/b.png","revised_prompt":"dog"}\n\n'
            "data: [DONE]\n\n"
        )

        def _sse_side_effect(*args, **kwargs):
            calls.append({"args": args, "kwargs": kwargs})
            return _FakeResponse(
                text=sse_body,
                headers={"content-type": "text/event-stream"},
            )

        with mock.patch.object(nc.curl_requests, "request", side_effect=_sse_side_effect):
            result = nc.generate_image(
                "sk-key",
                "a dog",
                model="gpt-image-2",
                channel_cfg=na.channel_config("tokshub"),
            )
        self.assertEqual(len(result["data"]), 1)
        self.assertEqual(result["data"][0]["url"], "https://cdn.example/b.png")

    def test_edit_image_multipart(self) -> None:
        calls: list = []
        data = {"created": 2, "data": [{"b64_json": "QUJD"}]}
        with _patch_request(calls, json_data=data):
            result = nc.edit_image(
                "sk-key",
                "edit it",
                b"\x89PNGfake",
                model="gpt-image-2",
                channel_cfg=na.channel_config("elss"),
            )
        req = calls[0]
        self.assertIn("/v1/images/edits", req["args"][1])
        self.assertEqual(result["data"][0]["b64_json"], "QUJD")

    def test_fetch_bytes_returns_content(self) -> None:
        with mock.patch.object(
            nc.curl_requests,
            "get",
            return_value=_FakeResponse(content=b"\x89PNGfake"),
        ):
            result = nc.fetch_bytes("https://cdn.example/a.png")
        self.assertEqual(result, b"\x89PNGfake")

    def test_list_models(self) -> None:
        calls: list = []
        data = {"data": [{"id": "gpt-image-2"}, {"id": "gpt-4.1"}]}
        with _patch_request(calls, json_data=data):
            models = nc.list_models("sk-key", channel_cfg=na.channel_config("elss"))
        self.assertEqual(models, ["gpt-image-2", "gpt-4.1"])


class NewApiRegisterWorkerTests(unittest.TestCase):
    def _make_runtime(self, channel_id: str = "elss"):
        from services.register.runtime import SharedRegisterRuntime

        rt = SharedRegisterRuntime(channel_id)
        rt.config["proxy"] = ""
        rt.config["proxy_pool"] = []
        return rt

    def test_worker_registers_account(self) -> None:
        rt = self._make_runtime("elss")
        mailbox = {"provider": "x", "provider_ref": "r1", "address": "u@test.example"}
        fake_session = mock.MagicMock()

        account_updates: list = []

        with (
            mock.patch.object(nr.mail_provider, "create_mailbox", return_value=mailbox),
            mock.patch.object(nr.mail_provider, "wait_for_code", return_value="A1B2C3"),
            mock.patch.object(nr.mail_provider, "mark_mailbox_result"),
            mock.patch.object(nr, "verification", return_value={}),
            mock.patch.object(nr, "register", return_value={}),
            mock.patch.object(
                nr,
                "login",
                return_value={"user_id": 7, "access_token": None, "data": {}},
            ),
            mock.patch.object(
                nr,
                "self_quota",
                return_value={"quota": 500000, "aff_code": "AFF", "data": {}},
            ),
            mock.patch.object(
                nr,
                "create_token",
                return_value={"key": "sk-reg", "token_id": "tok_9", "data": {}},
            ),
            mock.patch.object(nr, "new_session", return_value=fake_session),
            mock.patch.object(
                nr.account_service,
                "add_account_items",
                side_effect=lambda items, **kw: account_updates.extend(items) or {"added": 1},
            ),
        ):
            result = nr.worker(0, rt)

        self.assertTrue(result["ok"])
        payload = result["result"]
        self.assertEqual(payload["email"], "u@test.example")
        self.assertEqual(payload["access_token"], "sk-reg")
        self.assertEqual(payload["user_id"], 7)
        # 统一契约：remaining_credits 用 integer cents（500000 pts ÷ 500000 ÷ 100 = 100¢）
        self.assertEqual(payload["remaining_credits"], 100)
        self.assertEqual(payload["quota"], 500000)
        self.assertEqual(payload["source_type"], "elss")
        self.assertEqual(payload["status"], "正常")
        self.assertEqual(len(account_updates), 1)
        # OTP 不落日志/账号
        self.assertNotIn("A1B2C3", json.dumps(payload))

    def test_worker_solves_turnstile_once_and_reuses_token(self) -> None:
        # detect+local：同一 worker 的 verification/register/login 只求解一次、复用同一 token
        rt = self._make_runtime("elss")
        mailbox = {"provider": "x", "provider_ref": "r1", "address": "u@test.example"}
        fake_session = mock.MagicMock()
        cfg = dict(na.channel_config("elss"))
        cfg.update(turnstile="detect", turnstile_solver="local", turnstile_site_key="sk-0x")

        turnstile_kwargs: list[dict] = []

        def _spy_verification(*args, **kwargs):
            turnstile_kwargs.append(("verification", kwargs))
            return {}

        def _spy_register(*args, **kwargs):
            turnstile_kwargs.append(("register", kwargs))
            return {}

        def _spy_login(*args, **kwargs):
            turnstile_kwargs.append(("login", kwargs))
            return {"user_id": 7, "access_token": None, "data": {}}

        with (
            mock.patch.object(nr, "channel_config", return_value=cfg),
            mock.patch.object(nr, "resolve_turnstile_token", return_value="tok-once") as m_resolve,
            mock.patch.object(nr.mail_provider, "create_mailbox", return_value=mailbox),
            mock.patch.object(nr.mail_provider, "wait_for_code", return_value="A1B2C3"),
            mock.patch.object(nr.mail_provider, "mark_mailbox_result"),
            mock.patch.object(nr, "verification", side_effect=_spy_verification),
            mock.patch.object(nr, "register", side_effect=_spy_register),
            mock.patch.object(nr, "login", side_effect=_spy_login),
            mock.patch.object(
                nr,
                "self_quota",
                return_value={"quota": 500000, "aff_code": "AFF", "data": {}},
            ),
            mock.patch.object(
                nr,
                "create_token",
                return_value={"key": "sk-reg", "token_id": "tok_9", "data": {}},
            ),
            mock.patch.object(nr, "new_session", return_value=fake_session),
            mock.patch.object(nr.account_service, "add_account_items", return_value={"added": 1}),
        ):
            result = nr.worker(0, rt)

        self.assertTrue(result["ok"])
        m_resolve.assert_called_once()
        self.assertEqual(m_resolve.call_args.args[0], cfg)
        self.assertEqual(len(turnstile_kwargs), 3)
        for _, kwargs in turnstile_kwargs:
            self.assertEqual(kwargs.get("turnstile_token"), "tok-once")

    def test_worker_failure_returns_error_and_bumps_fail(self) -> None:
        rt = self._make_runtime("tokshub")
        mailbox = {"provider": "x", "provider_ref": "r1", "address": "u@test.example"}

        with (
            mock.patch.object(nr.mail_provider, "create_mailbox", return_value=mailbox),
            mock.patch.object(nr.mail_provider, "wait_for_code", return_value="A1B2C3"),
            mock.patch.object(nr.mail_provider, "mark_mailbox_result"),
            mock.patch.object(nr, "verification", side_effect=RuntimeError("boom")),
        ):
            result = nr.worker(0, rt)

        self.assertFalse(result["ok"])
        self.assertIn("boom", result["error"])
        self.assertEqual(rt.stats["fail"], 1)

    def test_registry_has_elss_tokshub(self) -> None:
        entries = {e.id: e for e in reg.list_registerable_channels()}
        for cid in ("elss", "tokshub"):
            self.assertIn(cid, entries)
            entry = entries[cid]
            self.assertEqual(entry.family, "otp_credits")
            self.assertEqual(entry.source_types, (cid,))
            self.assertEqual(entry.pool_metric, "credits")
            self.assertTrue(entry.domain_ban_on_error)


if __name__ == "__main__":
    unittest.main()
