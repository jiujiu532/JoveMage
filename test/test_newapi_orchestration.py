# -*- coding: utf-8 -*-
"""newapi 共享编排（elss/tokshub）回归。

覆盖：占槽/释放成对、错误分类（auth/quota/temp/request）、CDN url → b64 → 重托管、
edit 走 images/edits、渠道 id 分发（elss/tokshub）、模型目录注入。
不打真实上游；fake services.backends.newapi_catalog（newapi_client 用真实模块并 patch 方法）。
"""
from __future__ import annotations

import base64
import os
import sys
import unittest
from types import ModuleType, SimpleNamespace
from typing import Any
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.backends.newapi_errors import (  # noqa: E402
    NewApiAuthError,
    NewApiCreditsExhausted,
    NewApiRequestError,
    NewApiUpstreamTemporary,
)
from services.protocol.conversation_types import (  # noqa: E402
    ConversationRequest,
    ImageGenerationError,
    ImageOutput,
)

PNG_BYTES = b"\x89PNG\r\n\x1a\n" + b"\x00" * 32


def _make_fake_catalog() -> ModuleType:
    """构造 newapi_catalog 假模块（inject 到 sys.modules）。"""
    mod = ModuleType("services.backends.newapi_catalog")

    def resolve_newapi_image_model(channel_id, model, *, size=None, quality=None):
        text = str(model or "").strip()
        if not text.startswith(f"{channel_id}-"):
            return None
        if text not in {f"{channel_id}-gpt-image-2"}:
            return None
        return {
            "family_id": "gpt-image-2",
            "channel_model": text,
            "upstream_model": "gpt-image-2",
            "size": str(size or "1024x1024"),
            "quality": str(quality or "auto"),
            "price_cents": 6,
        }

    def list_newapi_image_models(channel_id):
        return [f"{channel_id}-gpt-image-2"]

    mod.resolve_newapi_image_model = resolve_newapi_image_model
    mod.list_newapi_image_models = list_newapi_image_models
    return mod


def _install_fake_catalog():
    """注入 newapi_catalog 假模块，返回可传给 _uninstall_fake_catalog 的恢复状态。

    必须同时覆盖 sys.modules 与 services.backends 包属性：`from services.backends
    import newapi_catalog` 会先取包属性，光改 sys.modules 在其它测试文件已导入
    真实模块（例如 test_newapi_catalog / test_newapi_meter 先行）时会被包属性遮蔽。
    """
    fake_catalog = _make_fake_catalog()
    prev_module = sys.modules.get("services.backends.newapi_catalog")
    sys.modules["services.backends.newapi_catalog"] = fake_catalog
    prev_attr = None
    try:
        import services.backends as backend_pkg

        prev_attr = getattr(backend_pkg, "newapi_catalog", None)
        backend_pkg.newapi_catalog = fake_catalog
    except Exception:
        pass
    return (prev_module, prev_attr)


def _uninstall_fake_catalog(state):
    prev_module, prev_attr = state
    try:
        import services.backends as backend_pkg

        if prev_attr is not None:
            backend_pkg.newapi_catalog = prev_attr
        else:
            try:
                delattr(backend_pkg, "newapi_catalog")
            except AttributeError:
                pass
    except Exception:
        pass
    if prev_module is not None:
        sys.modules["services.backends.newapi_catalog"] = prev_module
    else:
        sys.modules.pop("services.backends.newapi_catalog", None)


def _load_orchestration():
    try:
        from services.protocol import newapi_orchestration as no
    except Exception as exc:  # pragma: no cover
        raise unittest.SkipTest(f"cannot import newapi_orchestration: {exc}") from exc
    return no


def _make_request(**kwargs) -> ConversationRequest:
    base = {
        "model": "elss-gpt-image-2",
        "prompt": "a cat",
        "n": 1,
        "response_format": "b64_json",
    }
    base.update(kwargs)
    return ConversationRequest(**base)


class _InflightTracker:
    """模拟 image inflight：select 占槽，release/mark/report 释放。"""

    def __init__(self) -> None:
        self.inflight: dict[str, int] = {}
        self.mark_calls: list[dict[str, Any]] = []
        self.report_calls: list[dict[str, Any]] = []
        self.update_calls: list[dict[str, Any]] = []
        self.release_calls: list[str] = []
        self.accounts: dict[str, dict[str, Any]] = {}

    def total(self) -> int:
        return sum(int(v) for v in self.inflight.values())

    def acquire(self, token: str) -> str:
        self.inflight[token] = int(self.inflight.get(token, 0)) + 1
        return token

    def release(self, token: str) -> None:
        self.release_calls.append(token)
        cur = int(self.inflight.get(token, 0))
        if cur <= 1:
            self.inflight.pop(token, None)
        else:
            self.inflight[token] = cur - 1

    def mark_image_result(
        self,
        token: str,
        success: bool,
        *,
        failure=None,
        quota_consumed=None,
        expected_access_token=None,
        expected_refresh_token=None,
        **_kwargs,
    ) -> None:
        self.mark_calls.append(
            {
                "token": token,
                "success": success,
                "failure": failure,
                "quota_consumed": quota_consumed,
            }
        )
        self.release(token)

    def report_exhausted(self, token: str, reason: str = "") -> None:
        self.report_calls.append({"token": token, "reason": reason})
        self.release(token)

    def update_account(self, token: str, fields: dict, quiet: bool = False) -> None:
        self.update_calls.append({"token": token, "fields": dict(fields), "quiet": quiet})
        self.accounts.setdefault(token, {}).update(fields)

    def get_account(self, token: str):
        return self.accounts.get(token) or {
            "email": f"{token}@example.com",
            "proxy": "socks5://proxy.example:1080",
            "refresh_token": f"rt-{token}",
            "remaining_credits": 100,
            "credits": {"remaining": 100, "available": 100},
        }


class RunNewApiAccountAttemptsTests(unittest.TestCase):
    """直接测共享骨架 _run_newapi_account_attempts。"""

    def setUp(self) -> None:
        self.no = _load_orchestration()
        self.run = self.no._run_newapi_account_attempts
        self.tracker = _InflightTracker()
        self.request = _make_request()
        self._patches = [
            mock.patch.object(self.no, "_monitor_image_stage", return_value=None),
            mock.patch.object(self.no, "_raise_if_request_cancelled", return_value=None),
            mock.patch.object(self.no.account_service, "get_account", side_effect=self.tracker.get_account),
            mock.patch.object(self.no.account_service, "mark_image_result", side_effect=self.tracker.mark_image_result),
            mock.patch.object(self.no.account_service, "release_image_slot", side_effect=self.tracker.release),
            mock.patch.object(self.no.account_service, "report_exhausted", side_effect=self.tracker.report_exhausted),
            mock.patch.object(self.no.account_service, "update_account", side_effect=self.tracker.update_account),
        ]
        for p in self._patches:
            p.start()
        self.addCleanup(self._stop_all)

    def _stop_all(self) -> None:
        for p in reversed(self._patches):
            try:
                p.stop()
            except RuntimeError:
                pass

    def _select_sequence(self, tokens: list[str]):
        from services.account_service import ImageAccountSelectionError

        it = iter(tokens)

        def select(attempted: set[str]) -> str:
            try:
                token = next(it)
            except StopIteration as exc:
                raise ImageAccountSelectionError("unavailable", "pool empty") from exc
            return self.tracker.acquire(token)

        return select

    def _ok_execute(self, label: str = "ok"):
        def execute(token, account, finalize, **_kwargs):
            finalize(True, quota_consumed=False)
            return [
                ImageOutput(
                    kind="result",
                    model="m",
                    index=1,
                    total=1,
                    data=[{"url": f"https://x/{label}/{token}"}],
                    account_email=str(account.get("email") or ""),
                )
            ]

        return execute

    def test_success_slot_paired(self) -> None:
        outputs = self.run(
            self.request,
            channel="elss",
            index=1,
            total=1,
            execute=self._ok_execute(),
            max_attempts=2,
            select_token=self._select_sequence(["tok-a"]),
        )
        self.assertEqual(len(outputs), 1)
        self.assertEqual(self.tracker.total(), 0)
        self.assertEqual(len(self.tracker.mark_calls), 1)
        self.assertTrue(self.tracker.mark_calls[0]["success"])
        self.assertEqual(self.tracker.mark_calls[0]["quota_consumed"], False)

    def test_quota_report_exhausted_and_rotate(self) -> None:
        calls = {"n": 0}

        def execute(token, account, finalize, **_kwargs):
            calls["n"] += 1
            if calls["n"] == 1:
                raise NewApiCreditsExhausted("insufficient balance")
            finalize(True, quota_consumed=False)
            return [ImageOutput(kind="result", model="m", index=1, total=1, data=[{"url": "ok"}])]

        outputs = self.run(
            self.request,
            channel="tokshub",
            index=1,
            total=1,
            execute=execute,
            max_attempts=3,
            select_token=self._select_sequence(["tok-a", "tok-b"]),
        )
        self.assertEqual(len(outputs), 1)
        self.assertEqual(self.tracker.total(), 0)
        self.assertEqual(len(self.tracker.report_calls), 1)
        self.assertEqual(self.tracker.report_calls[0]["token"], "tok-a")
        self.assertEqual(self.tracker.report_calls[0]["reason"], "insufficient_credits")
        self.assertTrue(any(c["success"] for c in self.tracker.mark_calls))

    def test_auth_marks_local_abnormal_without_failure(self) -> None:
        """Auth → update_account(异常)；finalize 不带 failure（避免 OpenAI verify）。"""
        calls = {"n": 0}

        def execute(token, account, finalize, **_kwargs):
            calls["n"] += 1
            if calls["n"] == 1:
                raise NewApiAuthError("unauthorized")
            finalize(True, quota_consumed=False)
            return [ImageOutput(kind="result", model="m", index=1, total=1, data=[{"url": "ok"}])]

        outputs = self.run(
            self.request,
            channel="elss",
            index=1,
            total=1,
            execute=execute,
            max_attempts=3,
            select_token=self._select_sequence(["tok-a", "tok-b"]),
        )
        self.assertEqual(len(outputs), 1)
        self.assertEqual(self.tracker.total(), 0)
        self.assertEqual(len(self.tracker.update_calls), 1)
        self.assertEqual(self.tracker.update_calls[0]["fields"].get("status"), "异常")
        auth_marks = [c for c in self.tracker.mark_calls if not c["success"]]
        self.assertTrue(auth_marks)
        for c in auth_marks:
            self.assertIsNone(c["failure"])

    def test_temporary_rotates(self) -> None:
        calls = {"n": 0}

        def execute(token, account, finalize, **_kwargs):
            calls["n"] += 1
            if calls["n"] == 1:
                raise NewApiUpstreamTemporary("503 boom")
            finalize(True, quota_consumed=False)
            return [ImageOutput(kind="result", model="m", index=1, total=1, data=[{"url": "ok"}])]

        outputs = self.run(
            self.request,
            channel="elss",
            index=1,
            total=1,
            execute=execute,
            max_attempts=3,
            select_token=self._select_sequence(["tok-a", "tok-b"]),
        )
        self.assertEqual(len(outputs), 1)
        self.assertEqual(self.tracker.total(), 0)
        self.assertEqual(calls["n"], 2)
        fail_marks = [c for c in self.tracker.mark_calls if not c["success"]]
        self.assertTrue(fail_marks)
        self.assertEqual(getattr(fail_marks[0]["failure"], "code", None), "upstream_unavailable")

    def test_request_error_raises(self) -> None:
        def execute(token, account, finalize, **_kwargs):
            raise NewApiRequestError("bad prompt", status_code=400)

        with self.assertRaises(ImageGenerationError) as ctx:
            self.run(
                self.request,
                channel="elss",
                index=1,
                total=1,
                execute=execute,
                max_attempts=3,
                select_token=self._select_sequence(["tok-a", "tok-b"]),
            )
        self.assertEqual(ctx.exception.status_code, 400)
        self.assertEqual(self.tracker.total(), 0)


class NewApiSingleImageTests(unittest.TestCase):
    """经 _generate_single_newapi 薄封装走骨架（fake catalog + real client patched）。"""

    def setUp(self) -> None:
        self.no = _load_orchestration()
        self.gen = self.no._generate_single_newapi
        self._fake_catalog_state = _install_fake_catalog()
        self.addCleanup(_uninstall_fake_catalog, self._fake_catalog_state)
        self.tracker = _InflightTracker()
        self._patches = [
            mock.patch.object(self.no, "_monitor_image_stage", return_value=None),
            mock.patch.object(self.no, "_raise_if_request_cancelled", return_value=None),
            mock.patch.object(self.no, "_newapi_channel_enabled", return_value=True),
            mock.patch.object(self.no.account_service, "get_account", side_effect=self.tracker.get_account),
            mock.patch.object(self.no.account_service, "mark_image_result", side_effect=self.tracker.mark_image_result),
            mock.patch.object(self.no.account_service, "release_image_slot", side_effect=self.tracker.release),
            mock.patch.object(self.no.account_service, "report_exhausted", side_effect=self.tracker.report_exhausted),
            mock.patch.object(self.no.account_service, "update_account", side_effect=self.tracker.update_account),
        ]
        for p in self._patches:
            p.start()
        self.addCleanup(self._stop_all)

    def _stop_all(self) -> None:
        for p in reversed(self._patches):
            try:
                p.stop()
            except RuntimeError:
                pass

    def _select(self, attempted: set[str]) -> str:
        token = f"tok-{len(attempted)}"
        return self.tracker.acquire(token)

    def _fake_output(self, request, image_items_with_prompt, index, total):
        image_bytes = image_items_with_prompt[0][0]
        b64 = base64.b64encode(image_bytes).decode("ascii")
        return ImageOutput(
            kind="result",
            model=request.model,
            index=index,
            total=total,
            data=[{"b64_json": b64, "url": "http://local/images/x.png", "revised_prompt": request.prompt}],
        )

    def _patch_backend(self):
        from services.backends import newapi_client

        fake = mock.Mock(wraps=newapi_client)
        fake.fetch_bytes.return_value = PNG_BYTES
        fake.generate_image.return_value = {"data": [{"url": "https://cdn.example.com/img.png", "revised_prompt": "r1"}]}
        fake.edit_image.return_value = {"data": [{"url": "https://cdn.example.com/edit.png", "revised_prompt": "r2"}]}
        p = mock.patch.object(self.no, "_load_newapi_client", return_value=fake)
        p.start()
        self.addCleanup(p.stop)
        return fake

    def test_generate_success_downloads_url_to_bytes(self) -> None:
        fake = self._patch_backend()
        with mock.patch.object(
            self.no.account_service,
            "_acquire_next_candidate_token",
            side_effect=lambda **kw: self._select(kw.get("excluded_tokens") or set()),
        ), mock.patch.object(self.no, "_newapi_image_result_output", side_effect=self._fake_output):
            outputs = self.gen(_make_request(), 1, 1)

        self.assertEqual(len(outputs), 1)
        self.assertEqual(self.tracker.total(), 0)
        self.assertTrue(self.tracker.mark_calls)
        self.assertTrue(self.tracker.mark_calls[-1]["success"])
        fake.generate_image.assert_called_once()
        # access_token 直接作为 Bearer 传给推理 API
        self.assertEqual(fake.generate_image.call_args[0][0], "tok-0")
        # 成功路径按 price_cents 本地估算回写余额
        self.assertTrue(self.tracker.update_calls)
        last_update = self.tracker.update_calls[-1]["fields"]
        self.assertEqual(last_update.get("remaining_credits"), 94)  # 100 - 6

    def test_generate_auth_rotates(self) -> None:
        fake = self._patch_backend()
        gen_calls = {"n": 0}

        def fake_generate(*_a, **_k):
            gen_calls["n"] += 1
            if gen_calls["n"] == 1:
                raise NewApiAuthError("unauthorized")
            return {"data": [{"url": "https://cdn.example.com/img.png"}]}

        fake.generate_image.side_effect = fake_generate
        with mock.patch.object(
            self.no.account_service,
            "_acquire_next_candidate_token",
            side_effect=lambda **kw: self._select(kw.get("excluded_tokens") or set()),
        ), mock.patch.object(self.no, "_newapi_image_result_output", side_effect=self._fake_output):
            outputs = self.gen(_make_request(), 1, 1)
        self.assertEqual(len(outputs), 1)
        self.assertEqual(gen_calls["n"], 2)
        self.assertEqual(self.tracker.total(), 0)
        abnormal = [c for c in self.tracker.update_calls if c["fields"].get("status") == "异常"]
        self.assertTrue(abnormal)

    def test_edit_with_refs_calls_edit(self) -> None:
        fake = self._patch_backend()
        ref_b64 = base64.b64encode(PNG_BYTES).decode("ascii")
        with mock.patch.object(
            self.no.account_service,
            "_acquire_next_candidate_token",
            side_effect=lambda **kw: self._select(kw.get("excluded_tokens") or set()),
        ), mock.patch.object(self.no, "_newapi_image_result_output", side_effect=self._fake_output):
            outputs = self.gen(_make_request(images=[ref_b64]), 1, 1)
        self.assertEqual(len(outputs), 1)
        fake.edit_image.assert_called_once()
        fake.generate_image.assert_not_called()
        # 参考图被解码为 bytes 传给 edit_image
        self.assertEqual(fake.edit_image.call_args[0][2], PNG_BYTES)
        self.assertTrue(self.tracker.mark_calls[-1]["success"])

    def test_disabled_channel_rejects(self) -> None:
        with mock.patch.object(self.no, "_newapi_channel_enabled", return_value=False):
            with self.assertRaises(ImageGenerationError) as ctx:
                self.gen(_make_request(), 1, 1)
        self.assertEqual(ctx.exception.code, "no_available_account")

    def test_unsupported_model_rejects(self) -> None:
        with mock.patch.object(
            self.no,
            "_newapi_channel_enabled",
            return_value=True,
        ), mock.patch.object(
            self.no,
            "_channel_for",
            return_value="elss",
        ):
            with self.assertRaises(ImageGenerationError) as ctx:
                self.gen(_make_request(model="elss-nope"), 1, 1)
        self.assertEqual(ctx.exception.code, "unsupported_model")


class NewApiImageBytesTests(unittest.TestCase):
    """验证 _fetch_newapi_image_bytes：url → bytes → b64（不透传 CDN url）。"""

    def setUp(self) -> None:
        self.no = _load_orchestration()
        self._fake_catalog_state = _install_fake_catalog()
        self.addCleanup(_uninstall_fake_catalog, self._fake_catalog_state)
        from services.backends import newapi_client

        fake = mock.Mock(wraps=newapi_client)
        fake.fetch_bytes.return_value = PNG_BYTES
        p = mock.patch.object(self.no, "_load_newapi_client", return_value=fake)
        p.start()
        self.addCleanup(p.stop)
        self.fake = fake

    def test_url_downloaded_to_bytes(self) -> None:
        blobs = self.no._fetch_newapi_image_bytes({"data": [{"url": "https://cdn.example.com/img.png", "revised_prompt": "r1"}]})
        self.assertEqual(len(blobs), 1)
        self.assertEqual(blobs[0][0], PNG_BYTES)
        self.assertEqual(blobs[0][1], "r1")
        self.fake.fetch_bytes.assert_called_once()
        self.assertEqual(self.fake.fetch_bytes.call_args[0][0], "https://cdn.example.com/img.png")

    def test_b64_json_used_without_download(self) -> None:
        b64 = base64.b64encode(PNG_BYTES).decode("ascii")
        blobs = self.no._fetch_newapi_image_bytes({"data": [{"b64_json": b64, "revised_prompt": "rb"}]})
        self.assertEqual(len(blobs), 1)
        self.assertEqual(blobs[0][0], PNG_BYTES)
        self.assertEqual(blobs[0][1], "rb")
        self.fake.fetch_bytes.assert_not_called()

    def test_no_data_raises(self) -> None:
        with self.assertRaises(ImageGenerationError):
            self.no._fetch_newapi_image_bytes({"data": []})


class NewApiCatalogInjectTests(unittest.TestCase):
    """模型目录注入：渠道开启 + 有可用号才出现 elss/tokshub 模型。"""

    def setUp(self) -> None:
        self._fake_catalog_state = _install_fake_catalog()
        self.addCleanup(_uninstall_fake_catalog, self._fake_catalog_state)

    def _accounts(self):
        return [
            {
                "email": "elss@example.com",
                "source_type": "elss",
                "status": "正常",
                "remaining_credits": 100,
                "last_remote_checked_at": "2026-01-01T00:00:00+00:00",
            },
            {
                "email": "tokshub@example.com",
                "source_type": "tokshub",
                "status": "正常",
                "remaining_credits": 100,
                "last_remote_checked_at": "2026-01-01T00:00:00+00:00",
            },
        ]

    def test_catalog_injects_newapi_models(self) -> None:
        from services import model_catalog_service as mcs

        with mock.patch.object(
            mcs.account_service, "list_accounts", return_value=self._accounts()
        ), mock.patch.object(
            mcs.account_service,
            "_is_image_account_available",
            return_value=True,
        ), mock.patch.object(
            mcs,
            "_channel_enabled",
            side_effect=lambda cid: cid == "elss",
        ):
            catalog = mcs.get_model_catalog()
        self.assertIn("elss-gpt-image-2", catalog["image_models"])
        self.assertNotIn("tokshub-gpt-image-2", catalog["image_models"])

    def test_models_endpoint_injects_newapi_models(self) -> None:
        from services.protocol import openai_v1_models as ovm

        with mock.patch.object(
            ovm.account_service, "list_accounts", return_value=self._accounts()
        ), mock.patch.object(
            ovm.account_service,
            "_is_image_account_available",
            return_value=True,
        ), mock.patch.object(
            ovm,
            "_channel_enabled",
            side_effect=lambda cid: cid == "tokshub",
        ):
            result = ovm.list_models()
        ids = {item.get("id") for item in result.get("data") if isinstance(item, dict)}
        self.assertIn("tokshub-gpt-image-2", ids)
        self.assertNotIn("elss-gpt-image-2", ids)


class NewApiMonitorStageTests(unittest.TestCase):
    """new-api 传上游模型给监控时，不得与 request.model 重复传参。"""

    def test_monitor_accepts_explicit_upstream_model(self) -> None:
        from services.protocol import conversation

        request = _make_request(model="elss-gpt-image-2", call_id="call-monitor", trace_image_perf=True)
        with mock.patch.object(conversation.realtime_monitor_service, "stage") as stage:
            conversation._monitor_image_stage(
                request,
                "image_starting_generation",
                model="gpt-image-2",
                channel="elss",
            )
        stage.assert_called_once_with(
            "call-monitor",
            "image_starting_generation",
            model="gpt-image-2",
            channel="elss",
        )


class NewApiCreditsRefreshTests(unittest.TestCase):
    """_refresh_newapi_credits 余额回写：未知余额保持未知，不写 0、不标 fresh。"""

    def setUp(self) -> None:
        self.no = _load_orchestration()

    def test_unknown_balance_stays_unknown(self) -> None:
        # 账号无 remaining_credits / credits → 不 update_account、不改写 account
        account = {"email": "x@example.com", "status": "正常"}
        with mock.patch.object(self.no.account_service, "update_account") as m:
            self.no._refresh_newapi_credits(
                "tok-u", account, channel="elss", estimated_cost=10
            )
        m.assert_not_called()
        self.assertNotIn("remaining_credits", account)
        self.assertNotIn("credits", account)
        self.assertNotIn("last_credits_checked_at", account)

    def test_unknown_balance_skips_even_when_credits_empty_dict(self) -> None:
        account = {"email": "x@example.com", "credits": {}}
        with mock.patch.object(self.no.account_service, "update_account") as m:
            self.no._refresh_newapi_credits(
                "tok-u", account, channel="elss", estimated_cost=10
            )
        m.assert_not_called()

    def test_known_balance_decrements_and_marks_fresh(self) -> None:
        account = {
            "email": "x@example.com",
            "remaining_credits": 100,
            "credits": {"remaining": 100, "available": 100},
        }
        with mock.patch.object(self.no.account_service, "update_account") as m:
            self.no._refresh_newapi_credits(
                "tok-k", account, channel="tokshub", estimated_cost=19
            )
        self.assertEqual(m.call_count, 1)
        token, fields = m.call_args[0]
        self.assertEqual(token, "tok-k")
        self.assertEqual(fields["remaining_credits"], 81)
        self.assertEqual(fields["credits"], {"remaining": 81, "available": 81})
        self.assertIn("last_credits_checked_at", fields)

    def test_no_estimated_cost_skips(self) -> None:
        account = {"email": "x@example.com", "remaining_credits": 100}
        with mock.patch.object(self.no.account_service, "update_account") as m:
            self.no._refresh_newapi_credits(
                "tok-k", account, channel="elss", estimated_cost=None
            )
        m.assert_not_called()


if __name__ == "__main__":
    unittest.main()
