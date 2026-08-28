# -*- coding: utf-8 -*-
"""C4 Gallery — Python baseline contract fixture (offline, golden).

Freezes the Python FastAPI baseline for the C4 Gallery window
(`.trellis/tasks/08-23-migrate-fastapi-to-go/prd.md` §C4 / design.md §C4),
without any network access:

* POST `/api/images/tags` (set semantics): response shape `{ok,tags}` and
  `image_tags.json` bare-object file shape (`{rel:[tags]}`, NOT `{"items":[]}`);
* set-tags normalization: per-tag trim, drop-empty, stable first-occurrence
  dedupe; empty result removes the rel key; `path.strip().lstrip("/")`;
* DELETE `/api/images/tags/{tag}`: response shape `{ok,removed_from}`, removes
  the tag from every record, deletes rels whose tag list becomes empty;
  no-op delete (count == 0) does not rewrite the file;
* GET `/api/images/tags`: `{tags:[...]}` unique, first-seen order;
* write format: `json.dumps(..., ensure_ascii=False, indent=2) + "\\n"` and a
  `.json.bak` recovery copy; corrupt primary recovers from `.bak`.

Divergence points that Go C4 MUST NOT copy are asserted and documented inline:
Python `set_tags` accepts arbitrary rels (no catalog/local authorization) and
arbitrary traversal paths (only `strip().lstrip("/")`), and it ALWAYS rewrites
the file even when the result equals the current value. Go C4 requires strict
`NormalizeRelativePath`, catalog local authorization (404), and true no-op
(no write / no generation advance / no idempotency key). Python has no
generation/idempotency; those Go fields are additive.

Run only this file (repo root):

    CHATGPT2API_AUTH_KEY=test-auth uv run --frozen python -m unittest scripts.test_c4_gallery_contracts -v

or via discovery (matches implement.md):

    CHATGPT2API_AUTH_KEY=test-auth uv run --frozen python -m unittest discover -s scripts -p '*test*.py' -v

Constraints honored: fake credentials only, TempDir storage, mocks, stdlib
unittest. No Docker, no database, no live service, no network.
"""
from __future__ import annotations

import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest import mock

os.environ.setdefault("CHATGPT2API_AUTH_KEY", "test-auth")

from fastapi import FastAPI
from fastapi.testclient import TestClient

from api import system as system_api
from services import image_tags_service as tags_service


class C4GalleryContractTests(unittest.TestCase):
    """Router-level offline fixture. image_tags.json lives in a TempDir."""

    def setUp(self) -> None:
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name)

        self.tags_path = root / "image_tags.json"

        # Point the tags service at the isolated TempDir file (TAGS_FILE is a
        # module global read at call time, so patching it redirects all I/O).
        tags_patch = mock.patch.object(tags_service, "TAGS_FILE", self.tags_path)
        tags_patch.start()
        self.addCleanup(tags_patch.stop)

        auth_patch = mock.patch("api.system.require_admin", return_value={"role": "admin"})
        auth_patch.start()
        self.addCleanup(auth_patch.stop)

        app = FastAPI()
        app.include_router(system_api.create_router("test"))
        self.client = TestClient(app)

    # -- helpers ------------------------------------------------------------

    def _read_tags_file(self) -> dict:
        return json.loads(self.tags_path.read_text(encoding="utf-8"))

    def _post_tags(self, path: str, tags: list) -> object:
        return self.client.post("/api/images/tags", json={"path": path, "tags": tags})

    def _delete_tag(self, tag: str) -> object:
        return self.client.delete(f"/api/images/tags/{tag}")

    # -- POST set: response + file shape -----------------------------------

    def test_post_set_shape_and_bare_object_file(self) -> None:
        resp = self._post_tags("2026/08/24/a.png", ["keep", "alpha"])
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.json(), {"ok": True, "tags": ["keep", "alpha"]})

        data = self._read_tags_file()
        self.assertIsInstance(data, dict)  # 裸对象，不是 {"items":[...]}
        self.assertEqual(data, {"2026/08/24/a.png": ["keep", "alpha"]})
        self.assertNotIn("items", data)

        raw = self.tags_path.read_text(encoding="utf-8")
        self.assertTrue(raw.endswith("\n"))  # json.dumps(indent=2) + newline
        # `.json.bak` 恢复副本存在。
        self.assertTrue(self.tags_path.with_suffix(".json.bak").exists())

    def test_post_tags_trim_dedupe(self) -> None:
        resp = self._post_tags(
            "2026/08/24/a.png",
            [" keep ", "keep", "dup", "dup", "", "  "],
        )
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.json(), {"ok": True, "tags": ["keep", "dup"]})
        self.assertEqual(self._read_tags_file(), {"2026/08/24/a.png": ["keep", "dup"]})

    def test_post_leading_slash_normalized(self) -> None:
        resp = self._post_tags("/2026/08/24/a.png", ["x"])
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(self._read_tags_file(), {"2026/08/24/a.png": ["x"]})

    def test_post_empty_removes_key(self) -> None:
        self._post_tags("2026/08/24/a.png", ["keep"]).raise_for_status()
        resp = self._post_tags("2026/08/24/a.png", [])
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.json(), {"ok": True, "tags": []})
        self.assertEqual(self._read_tags_file(), {})

    def test_post_blank_path_400(self) -> None:
        resp = self._post_tags("   ", ["x"])
        self.assertEqual(resp.status_code, 400)
        # FastAPI HTTPException detail 语义：管理错误继续 {"detail": {...}}。
        self.assertEqual(resp.json(), {"detail": {"error": "path is required"}})

    def test_post_preserves_other_rels(self) -> None:
        self._post_tags("2026/08/24/a.png", ["keep"]).raise_for_status()
        resp = self._post_tags("2026/08/24/b.png", ["new"])
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(self._read_tags_file(), {
            "2026/08/24/a.png": ["keep"],
            "2026/08/24/b.png": ["new"],
        })

    def test_unicode_tags_written_literal(self) -> None:
        resp = self._post_tags("2026/08/24/a.png", ["绘画", "alpha"])
        self.assertEqual(resp.status_code, 200)
        raw = self.tags_path.read_text(encoding="utf-8")
        self.assertIn("绘画", raw)  # ensure_ascii=False：中文原样写入

    def test_post_noop_rewrites_baseline_divergence(self) -> None:
        """Python 基线：set_tags 即使结果与现值相同也总是写盘。

        Go C4 必须分歧：真正 no-op（同 tags set）不写盘、不推进 generation、
        不占用 idempotency key。
        """
        self._post_tags("2026/08/24/a.png", ["keep"]).raise_for_status()
        before = self._read_tags_file()
        with mock.patch.object(
            tags_service,
            "write_json_file",
            wraps=tags_service.write_json_file,
        ) as writer:
            resp = self._post_tags("2026/08/24/a.png", ["keep"])
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.json(), {"ok": True, "tags": ["keep"]})
        writer.assert_called()  # Python 基线总是重写文件
        self.assertEqual(self._read_tags_file(), before)

    # -- DELETE tag ----------------------------------------------------------

    def test_delete_shape(self) -> None:
        self._post_tags("2026/08/24/a.png", ["keep", "drop"]).raise_for_status()
        self._post_tags("2026/08/24/b.png", ["drop"]).raise_for_status()
        self._post_tags("2026/08/24/c.png", ["other"]).raise_for_status()
        resp = self._delete_tag("drop")
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.json(), {"ok": True, "removed_from": 2})
        self.assertEqual(self._read_tags_file(), {
            "2026/08/24/a.png": ["keep"],
            "2026/08/24/c.png": ["other"],
        })

    def test_delete_removes_empty_rel(self) -> None:
        self._post_tags("2026/08/24/a.png", ["only"]).raise_for_status()
        resp = self._delete_tag("only")
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.json(), {"ok": True, "removed_from": 1})
        self.assertEqual(self._read_tags_file(), {})

    def test_delete_noop_does_not_rewrite(self) -> None:
        self._post_tags("2026/08/24/a.png", ["keep"]).raise_for_status()
        before = self.tags_path.read_text(encoding="utf-8")
        resp = self._delete_tag("never-existed")
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(resp.json(), {"ok": True, "removed_from": 0})
        self.assertEqual(self.tags_path.read_text(encoding="utf-8"), before)

    # -- GET list ------------------------------------------------------------

    def test_get_all_tags_shape_and_order(self) -> None:
        self._post_tags("2026/08/24/a.png", ["beta", "alpha"]).raise_for_status()
        self._post_tags("2026/08/24/b.png", ["alpha", "gamma"]).raise_for_status()
        resp = self.client.get("/api/images/tags")
        self.assertEqual(resp.status_code, 200)
        # 按 data.values() 首次出现顺序，全局去重。
        self.assertEqual(resp.json(), {"tags": ["beta", "alpha", "gamma"]})

    # -- recovery / file format ----------------------------------------------

    def test_recover_from_backup_when_primary_corrupt(self) -> None:
        self._post_tags("2026/08/24/a.png", ["keep"]).raise_for_status()
        # primary 损坏、`.bak` 有效：read_json_object 回退 `.bak` 后继续写。
        self.tags_path.write_text("{broken", encoding="utf-8")
        resp = self._post_tags("2026/08/24/b.png", ["new"])
        self.assertEqual(resp.status_code, 200)
        data = self._read_tags_file()
        self.assertEqual(data["2026/08/24/a.png"], ["keep"])
        self.assertEqual(data["2026/08/24/b.png"], ["new"])

    def test_first_write_creates_file(self) -> None:
        self.assertFalse(self.tags_path.exists())
        resp = self._post_tags("2026/08/24/a.png", ["x"])
        self.assertEqual(resp.status_code, 200)
        self.assertTrue(self.tags_path.exists())
        self.assertEqual(self._read_tags_file(), {"2026/08/24/a.png": ["x"]})

    # -- divergence baselines Go C4 MUST NOT copy ---------------------------

    def test_python_baseline_no_catalog_authorization_divergence(self) -> None:
        """Python 基线：set_tags 不查 image_index.json，任意 rel 都接受并写盘。

        Go C4 必须分歧：目标 rel 必须通过 shared safe path 并存在于 catalog 的
        local 项目，否则 404（webdav-only / 缺失同为 404）。
        """
        resp = self._post_tags("2026/08/24/not-in-index.png", ["x"])
        self.assertEqual(resp.status_code, 200)
        self.assertEqual(self._read_tags_file(), {"2026/08/24/not-in-index.png": ["x"]})

    def test_python_baseline_path_traversal_accepted_divergence(self) -> None:
        """Python 基线：仅 strip().lstrip('/')，接受 traversal 并写盘。

        Go C4 必须分歧：NormalizeRelativePath/ResolveUnderRoot 拒绝绝对路径、
        盘符、UNC、NUL、`.`/`..`、空段、反斜杠、双编码与 symlink/junction escape。
        """
        resp = self._post_tags("../../secret.png", ["x"])
        self.assertEqual(resp.status_code, 200)
        self.assertIn("../../secret.png", self._read_tags_file())


if __name__ == "__main__":
    unittest.main()
