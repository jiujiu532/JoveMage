"""igly 注册机单测（全 mock，不打真实网络）。

覆盖：注册机 worker 成功路径、Turnstile 失败路径、验证链接提取正则、
注册机渠道登记。文件顶部先设置 auth-key 再 import services。
"""
from __future__ import annotations

import os
import unittest
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from services.register import igly_register  # noqa: E402
from services.register.igly_register import (  # noqa: E402
    extract_verify_token,
    _link_from_message,
)
from services.register.runtime import SharedRegisterRuntime  # noqa: E402


def _fake_mailbox() -> dict:
    return {
        "provider": "ahem",
        "provider_ref": "ahem-live",
        "address": "iglytest001@jiuuij.bond",
        "mailbox_name": "iglytest001",
        "domain": "jiuuij.bond",
    }


class ExtractVerifyTokenTests(unittest.TestCase):
    def test_plain_text_link(self) -> None:
        body = "点击 https://igly.ai/api/email-auth/verify?token=abc123 完成验证"
        self.assertEqual(extract_verify_token(body), "abc123")

    def test_html_link(self) -> None:
        body = (
            '<a href="https://igly.ai/api/email-auth/verify?token=abcDEF123">'
            "Verify Email</a>"
        )
        self.assertEqual(extract_verify_token(body), "abcDEF123")

    def test_html_amp_and_trailing_punct(self) -> None:
        body = (
            "https://www.igly.ai/api/email-auth/verify?token=xyz789_%3D&amp;src=1."
        )
        self.assertEqual(extract_verify_token(body), "xyz789_%3D")

    def test_no_link_returns_none(self) -> None:
        self.assertIsNone(extract_verify_token("no link here"))
        self.assertIsNone(extract_verify_token("https://igly.ai/home"))
        self.assertIsNone(extract_verify_token(""))

    def test_link_from_message_fields(self) -> None:
        msg = {
            "subject": "Verify your email",
            "text_content": "",
            "html_content": '<a href="https://igly.ai/api/email-auth/verify?token=TOKEN42">go</a>',
        }
        self.assertEqual(_link_from_message(msg), "TOKEN42")

    def test_link_from_message_rejects_no_link(self) -> None:
        self.assertIsNone(_link_from_message({"subject": "hi", "text_content": "x", "html_content": ""}))


class WorkerSuccessTests(unittest.TestCase):
    def test_success_path(self) -> None:
        rt = SharedRegisterRuntime(channel_id="igly")
        captured: dict = {}

        with mock.patch.object(igly_register.mail_provider, "create_mailbox", return_value=_fake_mailbox()) as m_create, \
             mock.patch.object(igly_register, "solve_turnstile", side_effect=["signup-token", "signin-token"]) as m_ts, \
             mock.patch.object(igly_register, "register_email", return_value={}) as m_reg, \
             mock.patch.object(igly_register.mail_provider, "wait_for_message", return_value="verify-token-abc") as m_wait, \
             mock.patch.object(igly_register, "verify_email_link", return_value="https://igly.ai/home?emailVerified=true") as m_verify, \
             mock.patch.object(igly_register, "get_csrf", return_value="csrf-token") as m_csrf, \
             mock.patch.object(igly_register, "login_credentials", return_value="session-token-xyz") as m_login, \
             mock.patch.object(igly_register, "get_balance", return_value=20) as m_balance:
            from services.account_service import account_service

            def _capture(items, return_items=True):
                captured["items"] = items
                return {"added": len(items), "skipped": 0, "items": items}

            with mock.patch.object(account_service, "add_account_items", side_effect=_capture):
                result = igly_register.worker(1, rt)

        self.assertTrue(result.get("ok"), msg=result.get("error"))
        payload = result.get("result") or {}
        self.assertEqual(payload["source_type"], "igly")
        self.assertEqual(payload["email"], "iglytest001@jiuuij.bond")
        self.assertEqual(payload["access_token"], "session-token-xyz")
        self.assertEqual(payload["session_token"], "session-token-xyz")
        self.assertEqual(payload["remaining_credits"], 20)
        self.assertEqual(payload["credits"], {"remaining": 20, "available": 20})
        self.assertEqual(payload["status"], "正常")
        self.assertIn("created_at", payload)
        self.assertIsInstance(payload["cookie"], dict)
        self.assertEqual(payload["proxy"], "")

        # 落库的 items 应与返回 payload 一致
        self.assertEqual(captured.get("items", [])[0]["email"], payload["email"])

        m_create.assert_called_once()
        self.assertEqual(m_ts.call_count, 2)
        # signup 用 auth-signup action
        self.assertEqual(m_ts.call_args_list[0].kwargs.get("action"), "auth-signup")
        self.assertEqual(m_ts.call_args_list[1].kwargs.get("action"), "auth-signin")
        m_reg.assert_called_once()
        m_wait.assert_called_once()
        m_verify.assert_called_once()
        m_csrf.assert_called_once()
        m_login.assert_called_once()
        m_balance.assert_called_once()

    def test_register_failure_marks_fail(self) -> None:
        rt = SharedRegisterRuntime(channel_id="igly")
        with mock.patch.object(igly_register.mail_provider, "create_mailbox", return_value=_fake_mailbox()), \
             mock.patch.object(igly_register, "solve_turnstile", return_value="tok"), \
             mock.patch.object(igly_register, "register_email", side_effect=RuntimeError("email_exists")):
            result = igly_register.worker(1, rt)
        self.assertFalse(result.get("ok"))
        self.assertIn("email_exists", result.get("error", ""))


class WorkerTurnstileFailureTests(unittest.TestCase):
    def test_signup_token_empty(self) -> None:
        rt = SharedRegisterRuntime(channel_id="igly")
        with mock.patch.object(igly_register.mail_provider, "create_mailbox", return_value=_fake_mailbox()), \
             mock.patch.object(igly_register, "solve_turnstile", return_value=""):
            result = igly_register.worker(1, rt)
        self.assertFalse(result.get("ok"))
        self.assertIn("turnstile signup token empty", result.get("error", ""))

    def test_solver_raises(self) -> None:
        rt = SharedRegisterRuntime(channel_id="igly")
        with mock.patch.object(igly_register.mail_provider, "create_mailbox", return_value=_fake_mailbox()), \
             mock.patch.object(igly_register, "solve_turnstile", side_effect=RuntimeError("solver down")):
            result = igly_register.worker(1, rt)
        self.assertFalse(result.get("ok"))
        self.assertIn("solver down", result.get("error", ""))

    def test_signin_token_empty_after_register(self) -> None:
        rt = SharedRegisterRuntime(channel_id="igly")
        with mock.patch.object(igly_register.mail_provider, "create_mailbox", return_value=_fake_mailbox()), \
             mock.patch.object(igly_register, "solve_turnstile", side_effect=["ok", ""]), \
             mock.patch.object(igly_register, "register_email", return_value={}), \
             mock.patch.object(igly_register.mail_provider, "wait_for_message", return_value="v-token"), \
             mock.patch.object(igly_register, "verify_email_link", return_value="https://igly.ai/home?emailVerified=true"), \
             mock.patch.object(igly_register, "get_csrf", return_value="csrf"):
            result = igly_register.worker(1, rt)
        self.assertFalse(result.get("ok"))
        self.assertIn("turnstile signin token empty", result.get("error", ""))


class WorkerVerifyLinkTests(unittest.TestCase):
    def test_verify_link_timeout(self) -> None:
        rt = SharedRegisterRuntime(channel_id="igly")
        with mock.patch.object(igly_register.mail_provider, "create_mailbox", return_value=_fake_mailbox()), \
             mock.patch.object(igly_register, "solve_turnstile", return_value="tok"), \
             mock.patch.object(igly_register, "register_email", return_value={}), \
             mock.patch.object(igly_register.mail_provider, "wait_for_message", return_value=None):
            result = igly_register.worker(1, rt)
        self.assertFalse(result.get("ok"))
        self.assertIn("verify link timeout", result.get("error", ""))

    def test_verify_link_invalid_location(self) -> None:
        rt = SharedRegisterRuntime(channel_id="igly")
        with mock.patch.object(igly_register.mail_provider, "create_mailbox", return_value=_fake_mailbox()), \
             mock.patch.object(igly_register, "solve_turnstile", return_value="tok"), \
             mock.patch.object(igly_register, "register_email", return_value={}), \
             mock.patch.object(igly_register.mail_provider, "wait_for_message", return_value="v-token"), \
             mock.patch.object(igly_register, "verify_email_link", return_value="https://igly.ai/home?emailVerified=invalid"):
            result = igly_register.worker(1, rt)
        self.assertFalse(result.get("ok"))
        self.assertIn("verify email failed", result.get("error", ""))


class RegisterRegistryTests(unittest.TestCase):
    def test_igly_entry_registered(self) -> None:
        from services.register.registry import get_register_channel

        entry = get_register_channel("igly")
        self.assertIsNotNone(entry)
        assert entry is not None
        self.assertEqual(entry.id, "igly")
        self.assertEqual(entry.family, "email_link_credits")
        self.assertEqual(entry.source_types, ("igly",))
        self.assertEqual(entry.pool_metric, "credits")

    def test_register_module_declared(self) -> None:
        from services.channels.registry import get_channel

        entry = get_channel("igly")
        self.assertIsNotNone(entry)
        assert entry is not None
        self.assertEqual(entry.register_module, "services.register.igly_register")


class WaitForMessageTests(unittest.TestCase):
    def test_wait_for_message_extracts_link(self) -> None:
        import services.register.mail_provider as mp

        calls: list[str] = []

        class _FakeProvider:
            def wait_for(self, mailbox, on_message):
                first = {"subject": "hi", "text_content": "no link", "html_content": ""}
                self._result1 = on_message(first)
                calls.append("first")
                second = {
                    "subject": "Verify your igly email",
                    "text_content": "https://igly.ai/api/email-auth/verify?token=WAITTOK42",
                    "html_content": "",
                }
                result = on_message(second)
                calls.append("second")
                return result

            def close(self):
                calls.append("close")

        with mock.patch.object(mp, "_create_provider", return_value=_FakeProvider()):
            result = mp.wait_for_message({}, _fake_mailbox(), _link_from_message)
        self.assertEqual(result, "WAITTOK42")
        self.assertEqual(calls, ["first", "second", "close"])

    def test_wait_for_message_none_when_no_link(self) -> None:
        import services.register.mail_provider as mp

        class _FakeProvider:
            def wait_for(self, mailbox, on_message):
                for _ in range(3):
                    on_message({"subject": "x", "text_content": "no link", "html_content": ""})
                return None

            def close(self):
                pass

        with mock.patch.object(mp, "_create_provider", return_value=_FakeProvider()):
            result = mp.wait_for_message({}, _fake_mailbox(), _link_from_message)
        self.assertIsNone(result)


if __name__ == "__main__":
    unittest.main()
