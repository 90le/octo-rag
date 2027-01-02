"""Path regression tests for the actual fork workflows, no network or builds."""
from __future__ import annotations

import re, unittest

if __package__: from . import ai_context, check_octo_identity
else: import ai_context, check_octo_identity

ROOT = ai_context.ROOT
WORKFLOWS, BASE = ROOT / ".github/workflows", {"docs-check.yml", "octo-identity.yml"}


def jobs(*paths, event="pr"):
    return {item["file"] for item in ai_context.collect_impact(list(paths), event=event)["triggered_workflows"]}


class CILayerTests(unittest.TestCase):
    def test_lightweight_changes_preserve_guards_without_building_server(self):
        for event in ("pr", "main"):
            for path in ("docs/product/architecture/overview.md", "docs/workflow/development.md", "README.md",
                         "scripts/octo.py", "scripts/octo_modules.py", "scripts/test-git-hooks.sh",
                         "scripts/git-hooks/common.sh", "config/octo_brand.json", "config/octo_modules.json"):
                checks = jobs(path, event=event)
                self.assertLessEqual(BASE, checks); self.assertNotIn("app.yml", checks)
        docs = (WORKFLOWS / "docs-check.yml").read_text(encoding="utf-8")
        self.assertIn("run: bash ./scripts/test-git-hooks.sh", docs)
        self.assertIn("run: python3 scripts/test_ci_layers.py", docs)

    def test_runtime_assets_and_scope_checks(self):
        for path in ("docs/product/features-reference.md", "docs/octo_guides.go", "config/config.yaml",
                     "docs/product/im-sandbox.md", "internal/agent/tool.go", "scripts/docker-entrypoint.sh",
                     "skills/executive-pptx/SKILL.md", "skills/minglue-ppt/SKILL.md", "skills/_shared/brand.json"):
            for event in ("pr", "main"): self.assertIn("app.yml", jobs(path, "config/octo_brand.json", event=event))
        for path in ("internal/im/service.go", "internal/agent/tools/read.go", "internal/sandbox/session.go"):
            self.assertLessEqual(BASE | {"app.yml", "octo-scopes.yml", "octo-im.yml"}, jobs(path))
        self.assertIn("octo-draft-guard.yml", jobs("internal/application/service/knowledgebase_search.go"))
        for d in ("versioned", "sqlite"):
            self.assertLessEqual(BASE | {"app.yml", "octo-scopes.yml", "octo-draft-guard.yml", "octo-compose.yml", "octo-im.yml"}, jobs(f"migrations/{d}/000001_t.up.sql"))

    def test_app_shards_run_in_parallel(self):
        app = (WORKFLOWS / "app.yml").read_text(encoding="utf-8").split("\njobs:\n", 1)[1]
        sections = re.split(r"(?m)^  ([\w-]+):$", app)
        self.assertCountEqual(sections[1::2], ("unit-fast", "pg-integration", "race-runtime", "build-smoke"))
        for name, job in zip(sections[1::2], sections[2::2]):
            with self.subTest(job=name):
                self.assertNotRegex(job, r"(?m)^    needs:")
                self.assertIn("uses: actions/checkout@v6", job)
                self.assertIn("uses: actions/setup-go@v6", job)
                self.assertIn("cache: true", job)

    def test_independent_modules_and_version_tags(self):
        for p, wf in (("frontend/src/views/chat.vue", "frontend.yml"), ("cli/cmd/root.go", "cli.yml"), ("docreader/__main__.py", "docreader.yml"), ("client/resource.go", "client.yml")):
            self.assertIn(wf, jobs(p)); self.assertNotIn("app.yml", jobs(p))
        self.assertIn("go-lint.yml", jobs("internal/types/user.go"))
        self.assertIn("app.yml", jobs(event="schedule"))
        self.assertEqual(ai_context.collect_impact([], event="release")["triggered_workflows"], [])
        app = (WORKFLOWS / "app.yml").read_text(encoding="utf-8")
        self.assertIn("if: github.event_name != 'pull_request'\n        run: python3 scripts/octo_acceptance.py", app)
        for wf in sorted(WORKFLOWS.glob("*.y*ml")):
            text = wf.read_text(encoding="utf-8")
            self.assertRegex(text, r"(?m)^on:\s*(?:#[^\n]*)?$"); self.assertNotRegex(text, r"(?m)^  create:")
            if ai_context.parse_workflow_trigger(text, "release") is None: continue
            self.assertEqual(wf.name, "docker-image.yml")
            names = re.findall(r"(?m)^  ([\w-]+):\s*$", text.split("\njobs:\n", 1)[1])
            self.assertCountEqual(names, check_octo_identity.GUARDED_JOBS[".github/workflows/docker-image.yml"])
            for job in names: self.assertEqual(check_octo_identity.job_if(wf, job), check_octo_identity.GUARD)
        self.assertFalse(ai_context._match_glob("docs/product/sub/help.md", "docs/product/*.md"))
        self.assertTrue(ai_context._match_glob("go.mod", "**/go.mod"))


if __name__ == "__main__": unittest.main()
