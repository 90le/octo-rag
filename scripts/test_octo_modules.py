"""Module policy tests, including worktree changes against a synthetic Git base."""
import json
from pathlib import Path
import tempfile
import unittest

import octo_modules as modules


class CatalogTests(unittest.TestCase):
    def setUp(self):
        self.catalog = modules.load_catalog()

    def check(self, path, after, before=None):
        entry = modules.classify([path], self.catalog)[path]
        return modules.check_file(path, before, after, entry, self.catalog)

    def test_help_retirement_preserves_upstream_guide_classification(self):
        self.assertTrue(self.check("website-docs/embed.go", "package guides"))
        self.assertFalse(self.check("docs/guides/README.md", "[Guide](05-clients/08-deepseek-harness.md)"))
        self.assertTrue(self.check("docs/guides/README.md", "npm ci --prefix packages/dsh-weknora"))

    def test_repository_rename_does_not_reintroduce_desktop(self):
        old = "[source](https://github.com/90le/octo-weknora/blob/main/cmd/desktop/main.go)"
        new = old.replace("octo-weknora", "octo-rag")
        self.assertFalse(self.check("docs/example.md", new, old))
        home = "[repo](https://github.com/90le/octo-weknora) @90le/dsh-octo"
        self.assertFalse(self.check("docs/example.md", home.replace("octo-weknora", "octo-rag"), home))
        self.assertTrue(self.check("docs/example.md", new))
        self.assertTrue(self.check("docs/example.md", new.replace("main.go", "new.go"), old))
        self.assertTrue(self.check("docs/example.md", new.replace("90le", "other"), old))

    def test_distinguish_product_help_and_server_from_retired_clients(self):
        expected = {
            "website-docs/01-getting-started/intro.md": "core",
            "website-docs/embed.go": "core",
            "website-docs/homepage/app/page.tsx": "retired",
            "website-docs/.vitepress/config.mts": "retired",
            "misc/intro-video/render.mjs": "retired",
            "misc/pr-assets/adopter-card-layout.png": "retired",
            "misc/pr-assets/new-review.png": "review",
            "misc/dex-config.yaml": "core",
            "dataset/samples/questions.parquet": "core",
            "examples/skills/pdf-processing/SKILL.md": "review",
            "Formula/weknora-lite.rb": "review",
            "helm/Chart.yaml": "review",
            "frontend/embed.html": "optional",
            "internal/application/repository/retriever/sqlite/engine.go": "optional",
            "migrations/sqlite/000088_example.up.sql": "core",
            "client/go.mod": "optional",
            "frontend/src/i18n/locales/zh-CN.ts": "core",
            "cmd/desktop/main.go": "retired",
            "internal/container/background_shell_desktop.go": "retired",
            "internal/container/sandbox_host.go": "retired",
            "internal/container/sandbox_host_stub.go": "core",
            "internal/container/nolocalsandbox_test.go": "core",
            "internal/application/service/local_shell_job_service.go": "retired",
            "internal/application/service/shell_job_service.go": "core",
            "scripts/package-mac-app.sh": "retired",
            "frontend/src/views/settings/components/HostApprovalDefaultSetting.vue": "retired",
            "docs/guides/05-clients/05-desktop.md": "core",
            "frontend/src/wailsjs/go/main/App.js": "retired",
            "internal/handler/session/sandbox_desktop_ws.go": "core",
            "internal/sandbox/desktop.go": "core",
            "docker/desktop/xfce4-desktop.xml": "core",
            "internal/im/octo/adapter.go": "core",
            "internal/im/wecom/adapter.go": "optional",
            "internal/im/unidentified/adapter.go": "review",
            "packages/unknown/package.json": "review",
            "miniprogram/../internal/types/doc.go": "review",
        }
        entries = modules.classify(expected)
        self.assertEqual({path: m["status"] for path, m in entries.items()}, expected)

    def test_keep_every_path_of_mixed_migration(self):
        paths = ["miniprogram/app.json", "internal/types/knowledge.go", "new-server/main.go"]
        entries = modules.classify(iter(paths))
        self.assertEqual(list(entries), paths)
        self.assertEqual([m["module"] for m in entries.values()], ["miniprogram", "foundation", "unknown"])

    def test_bad_catalog_rejected(self):
        for key, value in (("depends_on", ["missing"]), ("paths", ["cmd/desktop/"]),
                           ("alternative", ""), ("status", "unclassified")):
            with self.subTest(key=key), tempfile.TemporaryDirectory() as tmp:
                data = modules.load_catalog()
                data["modules"]["knowledge"][key] = value
                path = Path(tmp) / "invalid.json"
                path.write_text(json.dumps(data), encoding="utf-8")
                with self.assertRaises(ValueError):
                    modules.load_catalog(path)

    def test_existing_retired_path_can_be_edited_or_deleted(self):
        path = "packages/dsh-weknora/index.ts"
        self.assertFalse(self.check(path, None, "old"))
        self.assertFalse(self.check(path, "replacement notice", "old"))
        self.assertTrue(self.check(path, ""))

    def test_new_workflows_dependencies_and_documented_links(self):
        for path, content in [
            (".github/workflows/dsh-plugin.yml", ""),
            (".github/workflows/legacy.yml", "needs: build-desktop-app"),
            (".github/workflows/custom.yml", "run: npm install --prefix packages/dsh-weknora"),
            ("go.mod", "require github.com/wailsapp/wails/v2 v2.13.0"),
            ("frontend/package.json", '{"dependencies":{"vitepress":"latest"}}'),
            ("frontend/src/utils/a.ts", "import {B} from '../wailsjs/go/main/App'"),
            ("docs/product/example.md", "[plugin](../../packages/dsh-weknora/README.md)"),
            ("Makefile", "cd miniprogram/ && npm ci"),
            (".github/workflows/release.yml", "run: npm --prefix misc/intro-video run render"),
            ("docs/example.md", "![old](../misc/pr-assets/adopter-card-layout.png)"),
        ]:
            with self.subTest(path=path):
                self.assertTrue(self.check(path, content))
                self.assertFalse(self.check(path, content + "\n", content))
                self.assertFalse(self.check(path, "", content))
        self.assertFalse(self.check("docs/roadmap/octo-rag/PLAN.md", "退出 packages/dsh-weknora/"))

    def test_go_imports_and_exception_scope(self):
        old = 'import "github.com/Tencent/WeKnora/internal/octobusiness"'
        new = 'import (\n  route "github.com/Tencent/WeKnora/internal/router"\n)'
        self.assertFalse(self.check("internal/agent/engine.go", old, old))
        self.assertTrue(self.check("internal/agent/engine.go", old))
        self.assertTrue(self.check("internal/agent/other.go", old))
        self.assertEqual(self.check("internal/agent/engine.go", old + "\n" + new, old),
                         ["reverse dependency: internal/router"])
        self.assertTrue(self.check("internal/types/example.go", new))
        self.assertTrue(self.check("internal/application/repository/a.go", new))
        self.assertFalse(self.check("internal/container/product_extensions.go", old))
        self.assertFalse(self.check("internal/types/example_test.go", new))
        self.assertFalse(self.check("internal/types/example.go", 'return "github.com/Tencent/WeKnora/internal/im"'))

    def test_web_relative_and_alias_imports(self):
        for statement in ("import { x } from '@/components/x'", "const f = import('../views/detail')",
                          "export { c } from '../components/c'"):
            with self.subTest(statement=statement):
                self.assertTrue(self.check("frontend/src/api/index.ts", statement))
        self.assertFalse(self.check("frontend/src/api/index.ts", "import { c } from '@/types/c'"))

    def test_diff_of_worktree_index_and_commit(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)

            def put(path, text):
                file = root / path
                file.parent.mkdir(parents=True, exist_ok=True)
                file.write_text(text, encoding="utf-8")

            def git(*args):
                return modules.git(root, "-c", "user.email=bot@example.invalid",
                                   "-c", "user.name=Test", "-c", "commit.gpgsign=false", *args)

            git("init", "-q")
            put("miniprogram/old.js", "old")
            put("internal/types/new.go", "package types\n")
            git("add", ".")
            git("commit", "-qm", "base")
            (root / "miniprogram/old.js").unlink()
            put("internal/types/new.go", "package types\n// shared fix\n")
            git("add", "-A")
            git("commit", "-qm", "retire and fix")
            self.assertFalse(modules.inspect(root, "HEAD^", self.catalog)["violations"])

            put("miniprogram/renamed.js", "old")
            git("add", "miniprogram/renamed.js")
            put("internal/types/new.go", 'import "github.com/Tencent/WeKnora/internal/im/octo"\n')
            put(".github/workflows/new job.yml", "run: wails build")
            put("unknown/main.go", "package main")
            report = modules.inspect(root, "HEAD^", self.catalog)
            self.assertEqual(report["paths"]["unknown/main.go"]["status"], "review")
            self.assertEqual({v["path"] for v in report["violations"]},
                             {"miniprogram/renamed.js", ".github/workflows/new job.yml", "internal/types/new.go"})
            self.assertTrue(all(v["owner"] for v in report["violations"]))
            self.assertNotIn("wails build", json.dumps(report))


if __name__ == "__main__":
    unittest.main()
