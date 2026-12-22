"""Unit probes. Real fonts, HTML and offline rendering are verified in Sandbox isolation."""
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

source = Path(__file__).resolve().parents[1] / "internal/sandbox/office_runtime.py"
spec = importlib.util.spec_from_file_location("office_runtime", source)
runtime = importlib.util.module_from_spec(spec)
spec.loader.exec_module(runtime)


class OfficeProbeTests(unittest.TestCase):
    def test_versions(self):
        self.assertEqual(runtime.version("66.0"), "v66.0.0")
        self.assertEqual(runtime.version("v20.3.1\n"), "v20.3.1")
        with self.assertRaises(ValueError):
            runtime.version("unknown")

    def test_embedded_cjk_family(self):
        for name in ("ABCDEF+Noto-Sans-CJK-SC", "NotoSansCJKsc-Regular", "Noto Sans CJK SC"):
            self.assertTrue(runtime.noto_cjk(name))
        for name in ("Arial", "Noto Sans", "NotNotoSansCJK"):
            self.assertFalse(runtime.noto_cjk(name))

    def test_office(self):
        runtime.office_check(runtime.chart())
        runtime.spreadsheet_check()
        with self.assertRaises(Exception):
            runtime.office_check(b"unusable")

    def test_redacted_failure(self):
        result = io.StringIO()
        root = Path.cwd()
        with tempfile.TemporaryDirectory() as parent:
            def fake_probe(report):
                report["failure"] = "render_failed"
                print("not for the caller")
                raise RuntimeError("raw failure details")

            real_chdir = os.chdir
            real_temp = tempfile.TemporaryDirectory

            def create(dir, prefix):
                self.assertEqual(dir, "/workspace")
                return real_temp(dir=parent, prefix=prefix)

            with patch.object(runtime.sys, "platform", "linux"), patch.object(runtime.platform, "machine", return_value="aarch64"), \
                    patch.object(runtime.tempfile, "TemporaryDirectory", create), patch.object(runtime.tempfile, "tempdir", None), \
                    patch.dict(os.environ), patch.object(runtime.os, "chdir", lambda p: real_chdir(root if p == "/workspace" else p)), \
                    patch.object(runtime, "probe", fake_probe), contextlib.redirect_stdout(result):
                runtime.main()
            self.assertEqual(list(Path(parent).iterdir()), [])
        body = json.loads(result.getvalue())
        self.assertEqual(body["platform"], "linux-arm64")
        self.assertEqual(body["failure"], "render_failed")
        self.assertFalse(any(body["checks"].values()))
        self.assertNotIn("caller", result.getvalue())
        self.assertNotIn("raw", result.getvalue())


if __name__ == "__main__":
    unittest.main()
