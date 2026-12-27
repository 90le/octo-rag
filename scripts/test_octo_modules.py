"""Module policy tests, including worktree changes against a synthetic Git base."""
import json, tempfile, unittest
from pathlib import Path

import octo_modules as modules


class CatalogTests(unittest.TestCase):
    def setUp(self): self.catalog = modules.load_catalog()
    def check(self, path, after, before=None): return modules.check_file(path, before, after, modules.classify([path], self.catalog)[path], self.catalog)

    def test_classification_and_retirement(self):
        expected = {
            "website-docs/01-getting-started/intro.md": "core", "website-docs/homepage/app/page.tsx": "retired",
            "cmd/desktop/main.go": "retired", "internal/im/octo/adapter.go": "core", "internal/im/wecom/adapter.go": "optional",
            "packages/unknown/package.json": "review", "miniprogram/../internal/types/doc.go": "review",
        }
        self.assertEqual({p: m["status"] for p, m in modules.classify(expected, self.catalog).items()}, expected)
        self.assertTrue(self.check("website-docs/embed.go", "package guides"))
        self.assertFalse(self.check("docs/product/clients-and-sdk.md", "DeepSeek Harness 插件（dsh-weknora）已退出主仓维护"))
        self.assertTrue(self.check("docs/product/clients-and-sdk.md", "npm ci --prefix packages/dsh-weknora"))

    def test_bad_catalog_and_retired_edits(self):
        for key, value in (("depends_on", ["missing"]), ("paths", ["cmd/desktop/"]), ("alternative", ""), ("status", "unclassified")):
            with tempfile.TemporaryDirectory() as tmp:
                data = modules.load_catalog(); data["modules"]["knowledge"][key] = value
                p = Path(tmp) / "bad.json"; p.write_text(json.dumps(data), encoding="utf-8")
                with self.assertRaises(ValueError): modules.load_catalog(p)
        self.assertFalse(self.check("packages/dsh-weknora/index.ts", None, "old"))
        self.assertFalse(self.check("packages/dsh-weknora/index.ts", "replacement", "old"))
        self.assertTrue(self.check("packages/dsh-weknora/index.ts", ""))

    def test_go_and_web_boundaries(self):
        old = 'import "github.com/Tencent/WeKnora/internal/octobusiness"'
        new = 'import (\n  route "github.com/Tencent/WeKnora/internal/router"\n)'
        self.assertFalse(self.check("internal/application/service/octo_agent_tools.go", old, old))
        self.assertTrue(self.check("internal/application/service/octo_agent_tools.go", old))
        self.assertTrue(self.check("internal/agent/engine.go", old, old))
        self.assertTrue(self.check("internal/agent/engine.go", old))
        self.assertEqual(self.check("internal/agent/engine.go", old + "\n" + new, old), ["reverse dependency: internal/octobusiness", "reverse dependency: internal/router"])
        self.assertFalse(self.check("internal/container/product_extensions.go", old))
        self.assertFalse(self.check("internal/types/example_test.go", new))
        for stmt in ("import { x } from '@/components/x'", "const f = import('../views/detail')"):
            self.assertTrue(self.check("frontend/src/api/index.ts", stmt))
        self.assertFalse(self.check("frontend/src/api/index.ts", "import { c } from '@/types/c'"))

    def test_synthetic_git_diff_inspection(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            def put(p, t): f = root / p; f.parent.mkdir(parents=True, exist_ok=True); f.write_text(t, encoding="utf-8")
            git = lambda *a: modules.git(root, "-c", "user.email=b@ex.invalid", "-c", "user.name=T", "-c", "commit.gpgsign=false", *a)
            git("init", "-q"); put("miniprogram/old.js", "old"); put("internal/types/new.go", "package types\n"); git("add", "."); git("commit", "-qm", "base")
            (root / "miniprogram/old.js").unlink(); put("internal/types/new.go", "package types\n// fix\n"); git("add", "-A"); git("commit", "-qm", "ok")
            self.assertFalse(modules.inspect(root, "HEAD^", self.catalog)["violations"])
            put("miniprogram/renamed.js", "old"); git("add", "miniprogram/renamed.js")
            put("internal/types/new.go", 'import "github.com/Tencent/WeKnora/internal/im/octo"\n')
            put(".github/workflows/new.yml", "run: wails build")
            rep = modules.inspect(root, "HEAD^", self.catalog)
            self.assertEqual({v["path"] for v in rep["violations"]}, {"miniprogram/renamed.js", ".github/workflows/new.yml", "internal/types/new.go"})
            self.assertNotIn("wails build", json.dumps(rep))


if __name__ == "__main__": unittest.main()
