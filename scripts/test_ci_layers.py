"""Path regression tests for the actual fork workflows, no network or builds."""
from __future__ import annotations

import re
import unittest

if __package__:
    from . import ai_context, check_octo_identity
else:
    import ai_context, check_octo_identity


ROOT = ai_context.ROOT
WORKFLOWS = ROOT / ".github/workflows"
BASE = {"docs-check.yml", "octo-identity.yml"}


def jobs(*paths, event="pr"):
    impact = ai_context.collect_impact(list(paths), event=event)
    return {item["file"] for item in impact["triggered_workflows"]}


class CILayerTests(unittest.TestCase):
    def test_lightweight_changes_preserve_guards_without_building_server(self):
        for event in ("pr", "main"):
            for path in (
                "docs/product/architecture.md", "docs/workflow/development.md", "README.md",
                "scripts/octo.py", "scripts/octo_port.py", "scripts/test-git-hooks.sh", "scripts/git-hooks/common.sh",
                "config/octo_brand.json", "config/octo_modules.json", "config/octo_port.json",
            ):
                with self.subTest(event=event, path=path):
                    checks = jobs(path, event=event)
                    self.assertLessEqual(BASE, checks)
                    self.assertNotIn("app.yml", checks)
        docs = (WORKFLOWS / "docs-check.yml").read_text(encoding="utf-8")
        self.assertIn("run: bash ./scripts/test-git-hooks.sh", docs)
        self.assertIn("run: python3 scripts/test_ci_layers.py", docs)

    def test_runtime_assets_and_mixed_changes_still_build(self):
        # Use the actual embedded package during the guide-directory transition.
        guides = "website-docs" if (ROOT / "website-docs/embed.go").is_file() else "docs/guides"
        for path in (
            f"{guides}/03-features/example.md", "docs/octo_guides.go",
            "config/config.yaml", "config/prompt_templates/agent_system_prompt.yaml",
            "config/octo_runtime.json", "docs/product/im-sandbox.md", "docs/product/configuration.md",
            "docs/product/knowledge-ops.md", "docs/product/datasources.md",
            "internal/im/octo/plugin-skills/demo/SKILL.md", "internal/application/service/tenant_skill_verify.py",
            "internal/assets/asr_test.wav", "internal/sandbox/desktopscripts/ensure.sh",
            "internal/localsandbox/seatbelt/base.sbpl", "internal/agent/tool.go",
            "scripts/docker-entrypoint.sh", "skills/preloaded/skill/SKILL.md",
            "skills/executive-pptx/assets/lucide-icons.json", "skills/executive-pptx/SKILL.md",
        ):
            for event in ("pr", "main"):
                with self.subTest(event=event, path=path):
                    self.assertIn("app.yml", jobs(path, "config/octo_brand.json", event=event))
        self.assertIn("docreader.yml", jobs("docker/docreader-imagemagick-policy.xml"))

    def test_scope_and_sandbox_checks_survive_refactors(self):
        guarded = BASE | {"app.yml", "octo-scopes.yml", "octo-im.yml"}
        for path in (
            "internal/im/service.go", "internal/im/octo_output_edit.go", "internal/agent/tools/read.go",
            "internal/application/access/check.go", "internal/application/service/session_agent_qa.go",
            "internal/middleware/auth.go", "internal/types/permissions.go",
            "internal/sandbox/session.go", "internal/localsandbox/exec.go",
        ):
            with self.subTest(path=path):
                self.assertLessEqual(guarded, jobs(path))
        for path in ("internal/router/files.go", "internal/handler/knowledge.go", "internal/database/migration.go"):
            self.assertLessEqual(BASE | {"app.yml", "octo-scopes.yml"}, jobs(path))
        for path in ("internal/types/knowledge_publication.go", "internal/application/service/knowledgebase_search.go"):
            self.assertIn("octo-draft-guard.yml", jobs(path))

    def test_migrations_cover_both_backends(self):
        for directory in ("versioned", "sqlite"):
            path = f"migrations/{directory}/000001_test.up.sql"
            with self.subTest(path=path):
                self.assertLessEqual(BASE | {"app.yml", "octo-scopes.yml", "octo-draft-guard.yml",
                                             "octo-compose.yml", "octo-im.yml"}, jobs(path))
                self.assertLessEqual(BASE | {"app.yml", "octo-compose.yml"}, jobs(path, event="main"))

    def test_independent_modules_and_main_cache(self):
        for path, check in (("frontend/src/views/chat.vue", "frontend.yml"), ("cli/cmd/root.go", "cli.yml"),
                            ("docreader/__main__.py", "docreader.yml"), ("client/resource.go", "client.yml")):
            with self.subTest(path=path):
                self.assertIn(check, jobs(path))
                self.assertNotIn("app.yml", jobs(path))
        self.assertIn("go-lint.yml", jobs("internal/types/user.go"))
        self.assertNotIn("go-lint-cache.yml", jobs("internal/types/user.go"))
        self.assertIn("go-lint-cache.yml", jobs("internal/types/user.go", event="main"))
        self.assertIn("app.yml", jobs("scripts/octo_acceptance.py", event="main"))

    def test_scheduled_and_tag_checks_do_not_publish(self):
        self.assertIn("app.yml", jobs(event="schedule"))
        app = (WORKFLOWS / "app.yml").read_text(encoding="utf-8")
        self.assertIn("if: github.event_name != 'pull_request'\n        run: python3 scripts/octo_acceptance.py", app)
        self.assertIn("persist-credentials: false", app)
        release = ai_context.collect_impact([], event="release")
        self.assertEqual(release["triggered_workflows"], [])
        self.assertIn("docs/ops/rollback.md", release["required_guides"])
        self.assertIn("python scripts/octo_acceptance.py", release["recommended_tests"])

    def test_version_tag_has_no_unguarded_jobs(self):
        # Check actual tag triggers, including upstream-only workflows filtered
        # out of impact reports. No new job may run on the fork's version tags.
        for path in sorted(WORKFLOWS.glob("*.y*ml")):
            text = path.read_text(encoding="utf-8")
            with self.subTest(workflow=path.name):
                self.assertRegex(text, r"(?m)^on:\s*(?:#[^\n]*)?$")
                self.assertNotRegex(text, r"(?m)^  create:")
                if ai_context.parse_workflow_trigger(text, "release") is None:
                    continue
                self.assertEqual(path.name, "docker-image.yml")
                expected = check_octo_identity.GUARDED_JOBS[".github/workflows/docker-image.yml"]
                jobs_section = text.split("\njobs:\n", 1)[1]
                names = re.findall(r"(?m)^  ([\w-]+):\s*$", jobs_section)
                self.assertCountEqual(names, expected)
                for job in names:
                    self.assertEqual(check_octo_identity.job_if(path, job), check_octo_identity.GUARD)

    def test_wildcards_do_not_cross_segments_by_accident(self):
        self.assertFalse(ai_context._match_glob("docs/product/sub/help.md", "docs/product/*.md"))
        self.assertTrue(ai_context._match_glob("go.mod", "**/go.mod"))
        self.assertTrue(ai_context._match_glob("nested/go.mod", "**/go.mod"))
        self.assertTrue(ai_context._match_glob("internal/im/service.go", "internal/**/service.go"))


if __name__ == "__main__":
    unittest.main()
