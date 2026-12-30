"""Exercise offline dispatch and Git archive modes."""
from __future__ import annotations

import contextlib, io, json, os, shutil, stat, subprocess, sys, tarfile, tempfile, unittest
from pathlib import Path
from unittest.mock import patch

if __package__: from . import octo, octo_modes
else: import octo, octo_modes


class EntryTests(unittest.TestCase):
    def test_help_guards_and_dispatch(self):
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf), patch.object(subprocess, "run") as run:
            self.assertEqual(octo.main([]), 0); run.assert_not_called()
        self.assertIn("context", buf.getvalue())
        for bad in (["brand", "check", "--w"], ["brand", "check", "--write"], ["cleanup", "preview", "--apply"]):
            with self.assertRaises(SystemExit), contextlib.redirect_stderr(io.StringIO()): octo.main(bad)
        for args, script, opts in (
            (["impact", "a.go", "--json"], "ai_context.py", ["--impact", "a.go", "--json"]),
            (["context", "--task", "T0001"], "ai_context.py", ["--handoff", "--task", "T0001"]),
            (["brand", "fix"], "octo_brand.py", ["--base", "origin/main", "--write"]),
            (["cleanup", "preview"], "octo_finish.py", ["--all-merged"]),
            (["verify", "--json"], "ai_verify.py", ["--json"]),
            (["product", "check", "--json"], "octo_modules.py", ["--json"]),
        ):
            with patch.object(subprocess, "run") as run:
                run.return_value.returncode = 19
                self.assertEqual(octo.main(args), 19)
                run.assert_called_once_with([sys.executable, str(octo.ROOT / "scripts" / script), *opts], cwd=octo.ROOT)


class DevEntrypointTests(unittest.TestCase):
    def test_make_routes(self):
        makefile = (octo.ROOT / "Makefile").read_text(encoding="utf-8")
        for target, dep in {
            "start-all": "dev-start", "start-docker": "dev-start", "stop-all": "dev-stop",
            "docker-stop": "dev-stop", "list-containers": "dev-status",
        }.items():
            self.assertIn(f"\n{target}: {dep}\n", makefile)
            self.assertNotIn(f"\n{target}: {dep}\n\t", makefile)
        for target, command in {
            "dev-start": "dev.sh start $(DEV_ARGS)", "dev-restart": "dev.sh restart $(DEV_ARGS)",
            "dev-stop": "dev.sh stop", "dev-status": "dev.sh status", "check-env": "dev.sh check",
            "upstream-start": "start_all.sh --upstream-compose --docker",
            "upstream-stop": "start_all.sh --stop", "upstream-pull": "start_all.sh --upstream-compose --pull",
            "pull-images": "start_all.sh --pull",
        }.items():
            self.assertIn(f"\n{target}:\n\t./scripts/{command}\n", makefile)
        guard = makefile.split("\ndocker-run docker-restart start-ollama:\n", 1)[1].split("\n\n", 1)[0]
        self.assertNotRegex(guard, r"docker[- ]compose\s+up")
        for hint in ("make dev-start", "make dev-app", "make dev-frontend", "docs/ops/deploy.md",
                     "make upstream-start", "OCTO_ALLOW_UPSTREAM_COMPOSE=1", "@exit 1"):
            self.assertIn(hint, guard)

    def test_scripts(self):
        for name in ("dev.sh", "start_all.sh"):
            data = (octo.ROOT / "scripts" / name).read_bytes()
            self.assertNotIn(b"\r", data)
            self.assertIn("业问 Octo", data.decode())
            self.assertNotIn(b"ollama.com/install.sh", data)
        dev = (octo.ROOT / "scripts/dev.sh").read_text(encoding="utf-8")
        self.assertRegex(dev, r'check\)\s+exec "\$SCRIPT_DIR/check-env.sh"')
        self.assertRegex(dev, r'restart\)\s+shift\s+restart_services "\$@"')
        self.assertRegex(dev, r'restart_services\(\) \{[^}]+start_services start "\$@"')

    def checkout(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        # Deliberately reuse the basename so only the full path distinguishes clones.
        root = Path(tmp.name) / "Octo Test"
        scripts = root / "scripts"
        scripts.mkdir(parents=True)
        for name in ("dev.sh", "start_all.sh"):
            shutil.copy(octo.ROOT / "scripts" / name, scripts)
        (root / "VERSION").write_bytes(b"test\n")
        (root / "docker-compose.yml").write_bytes(b'services:\n  app:\n    container_name: "fixture-app" # fixed\n')
        version = scripts / "get_version.sh"
        version.write_bytes(b"#!/bin/bash\necho 'VERSION=test COMMIT_ID=abc BUILD_TIME=now'\n")
        version.chmod(0o755)
        return root

    def run_wrapper(self, *args, allow=None, project=None, with_env=False, root=None,
                    script="start_all.sh", containers="", dev_project=None):
        bash = shutil.which("bash")
        if os.name == "nt":
            git = Path(shutil.which("git") or "git")
            candidates = [git.parent.parent / "bin/bash.exe", Path("C:/Program Files/Git/bin/bash.exe")]
            bash = next((path for path in candidates if path.is_file()), None)
        if not bash:
            self.skipTest("Bash unavailable")
        # Stub both Compose variants, including for refusal tests. Never contact a daemon.
        stub = r"""
            docker() {
                echo "$*" >> docker.calls
                if [[ "$1" == ps ]]; then
                    printf '%s\n' "$MOCK_CONTAINERS"
                else
                    echo "$*"
                fi
            }
            docker-compose() { docker "$@"; }
            source "./scripts/$SCRIPT_NAME" "$@"
        """
        env = dict(os.environ, MOCK_CONTAINERS=containers, SCRIPT_NAME=script)
        for key, value in (("OCTO_ALLOW_UPSTREAM_COMPOSE", allow), ("OCTO_UPSTREAM_COMPOSE_PROJECT", project),
                           ("COMPOSE_PROJECT_NAME", dev_project), ("DEV_REMOTE_HOST", None)):
            if value is None:
                env.pop(key, None)
            else:
                env[key] = value
        root = root or self.checkout()
        env_file = root / ".env"
        if with_env:
            env_file.touch()
        calls = root / "docker.calls"
        calls.write_bytes(b"")
        result = subprocess.run([bash, "-c", stub, "test", *args], cwd=root, env=env,
                                capture_output=True, encoding="utf-8", timeout=60)
        self.assertEqual(env_file.exists(), with_env)
        if not with_env and result.returncode != 0:
            # Detect even a version probe whose stdout/stderr were suppressed.
            self.assertEqual(calls.read_bytes(), b"")
        return result

    def test_default_refusal_and_help(self):
        self.assertEqual(self.run_wrapper("--docker", allow="true").returncode, 2)
        for args in ((), ("--docker",), ("--all",), ("--pull",), ("--no-pull",),
                     ("--restart", "app"), ("--ollama",), ("--help",), ("--version",)):
            with self.subTest(args=args):
                result = self.run_wrapper(*args)
                info = args in (("--help",), ("--version",))
                self.assertEqual(result.returncode, 0 if info else 2, result.stderr)
                if not info:
                    self.assertEqual(result.stdout, "")
                    self.assertIn("wechatopenai/weknora-*", result.stderr)
                    self.assertIn("cp .env.example .env", result.stderr)
                if args == ("--ollama",):
                    self.assertIn("OLLAMA_BASE_URL", result.stderr)
                for hint in ("业问 Octo", "./scripts/dev.sh", "--upstream-compose",
                             "OCTO_ALLOW_UPSTREAM_COMPOSE=1", "make upstream-pull", "docs/ops/deploy.md"):
                    self.assertIn(hint, result.stdout if info else result.stderr)

    def test_missing_env_blocks_comparison_before_compose_detection(self):
        for args in (("--docker",), ("--pull",), ("--no-pull",), ("--restart", "app")):
            with self.subTest(args=args):
                result = self.run_wrapper("--upstream-compose", *args)
                self.assertEqual(result.returncode, 1, result.stderr)
                self.assertIn("cp .env.example .env", result.stderr)
                self.assertEqual(result.stdout, "")

    def test_upstream_project_isolation(self):
        first, second = self.checkout(), self.checkout()
        def project_name(root):
            result = self.run_wrapper("--list", root=root)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertRegex(result.stdout, r"^compose -p octo-test-[0-9a-f]{8}-upstream -f docker-compose\.yml ps\n$")
            return result.stdout.split()[2]

        name = project_name(first)
        self.assertEqual(name, project_name(first))
        self.assertNotEqual(name, project_name(second))
        for args, allow, with_env, commands in (
            (("--list",), "0", False, ["ps"]),
            (("--stop",), "0", False, ["stop"]),
            (("--upstream-compose", "--docker"), "0", True, ["up --pull always -d"]),
            (("--all",), "1", True, ["up --pull always -d"]),
            (("--pull",), "1", True, ["pull"]),
            (("--upstream-compose", "--no-pull"), "0", True, ["up --build -d"]),
            (("--restart", "app"), "1", True, ["build app", "up -d --no-deps app"]),
        ):
            for project in (None, "custom-comparison"):
                with self.subTest(args=args, project=project):
                    result = self.run_wrapper(*args, root=first, allow=allow, project=project, with_env=with_env)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    prefix = f"compose -p {project or name} -f docker-compose.yml "
                    self.assertEqual(result.stdout.splitlines(), [prefix + c for c in commands])

    def test_fixed_container_conflict(self):
        for action in ("--docker", "--no-pull"):
            for owner, directory in (("other", ""), ("mine", "/other/checkout")):
                with self.subTest(action=action, owner=owner, directory=directory):
                    root = self.checkout()
                    result = self.run_wrapper("--upstream-compose", action, project="mine", root=root,
                                              with_env=True, containers=f"fixture-app|{owner}|{directory}")
                    self.assertEqual(result.returncode, 1, result.stderr)
                    for hint in ("fixture-app", owner, directory or "other"):
                        self.assertIn(hint, result.stderr)
                    self.assertNotIn(" up ", (root / "docker.calls").read_text())
        own = self.run_wrapper("--upstream-compose", "--docker", project="mine", with_env=True,
                               containers="unrelated|other|/other\nfixture-app|mine|")
        self.assertEqual(own.returncode, 0, own.stderr)
        self.assertIn(" up --pull always -d", own.stdout)

    def test_dev_preserves_legacy_root_services(self):
        for action, verb in (("start", "up"), ("stop", "down")):
            for labels, conflict, project in (
                ("", False, None),
                ("/checkout/docker-compose.dev.yml", False, None),
                ("/checkout/docker-compose.yml,/checkout/docker-compose.dev.yml", False, None),
                ("/checkout/docker-compose.dev.yml\n/checkout/docker-compose.yml", True, None),
                ("/checkout/docker-compose.yml", True, "custom-dev"),
            ):
                with self.subTest(action=action, labels=labels, project=project):
                    root = self.checkout()
                    result = self.run_wrapper(action, root=root, script="dev.sh", with_env=True,
                                              containers=labels, dev_project=project)
                    calls = (root / "docker.calls").read_text()
                    expected = project or "octotest"
                    self.assertIn(f"ps -a --filter label=com.docker.compose.project={expected} --format", calls)
                    self.assertIn('com.docker.compose.project.config_files', calls)
                    if conflict:
                        self.assertEqual(result.returncode, 1)
                        self.assertNotRegex(calls, r"\b(up|down)\b")
                        for hint in (expected, "docker-compose.yml", "./scripts/dev.sh start", "make upstream-start"):
                            self.assertIn(hint, result.stderr)
                    else:
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertRegex(calls, rf"compose -f docker-compose\.dev\.yml .*\b{verb}\b")


class ModeTests(unittest.TestCase):
    def test_tree_and_unpack_masks(self):
        modes = {p: 0o755 for p in octo_modes.EXECUTABLES | octo_modes.RESOURCES}
        self.assertFalse(octo_modes.check_tree(modes))
        modes["scripts/docker-entrypoint.sh"] = 0o644; del modes["docreader/__main__.py"]
        self.assertEqual(len(octo_modes.check_tree(modes)), 2)
        m2 = {"app/bin": 0o755, "app/policy.xml": 0o644}
        for mask, fails in ((0o022, 0), (0o077, 3)):
            lookup = lambda p: os.stat_result(((stat.S_IFDIR | 0o755 if p.name == "app" else stat.S_IFREG | m2[p.as_posix()]) & ~mask,) + (0,) * 9)
            with patch.object(Path, "lstat", lookup): self.assertEqual(len(octo_modes.check_unpacked(Path("."), m2)), fails)
        with patch.object(Path, "lstat", return_value=os.stat_result((stat.S_IFLNK,) + (0,) * 9)) as lookup:
            self.assertEqual(len(octo_modes.check_unpacked(Path("."), m2)), 1); lookup.assert_called_once()

    def test_export_uses_commit(self):
        clean_env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        with tempfile.TemporaryDirectory() as d, patch.object(octo_modes, "ROOT", Path(d)), patch.dict(os.environ, clean_env, clear=True):
            root = Path(d); octo_modes.git("init", "-q"); octo_modes.git("config", "tar.umask", "0077")
            (root / "entry").write_bytes(b"run"); octo_modes.git("add", "--chmod=+x", "entry")
            octo_modes.git("-c", "user.name=t", "-c", "user.email=t@e.invalid", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=none", "commit", "-qm", "t")
            sha, modes = octo_modes.tree_modes("HEAD"); target = root / "export.tar"; octo_modes.export_tree(sha, target)
            with tarfile.open(target) as tar: self.assertEqual({i.name: i.mode for i in tar}, modes)


if __name__ == "__main__": unittest.main()
