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
        (root / "docker-compose.yml").write_bytes(
            b'services:\n'
            b'  app:\n'
            b'    container_name: "fixture-app" # fixed\n'
            b'    env_file:\n'
            b'      - .env\n'
            b'  minio:\n'
            b'    profiles:\n'
            b'      - minio\n'
            b'      - full\n'
            b'  odl-hybrid:\n'
            b'    container_name: "WeKnora-odl-hybrid"\n'
            b'    profiles:\n'
            b'      - odl-hybrid\n'
        )
        version = scripts / "get_version.sh"
        version.write_bytes(b"#!/bin/bash\necho 'VERSION=test COMMIT_ID=abc BUILD_TIME=now'\n")
        version.chmod(0o755)
        return root

    def run_wrapper(self, *args, allow=None, project=None, with_env=False, root=None,
                    script="start_all.sh", containers="", project_containers="", legacy_containers="",
                    dev_project=None, running_services="app", env_text="", env_local_text=None,
                    compose_config=None, compose_config_rc=0, compose_v1=False, own_running_ids=""):
        bash = shutil.which("bash")
        if os.name == "nt":
            git = Path(shutil.which("git") or "git")
            candidates = [git.parent.parent / "bin/bash.exe", Path("C:/Program Files/Git/bin/bash.exe")]
            bash = next((path for path in candidates if path.is_file()), None)
        if not bash:
            self.skipTest("Bash unavailable")
        # Stub both Compose variants, including for refusal tests. Never contact a daemon.
        default_config = "services:\n  app:\n    container_name: fixture-app\n"
        stub = r"""
            docker() {
                if [[ "$MOCK_COMPOSE_V1" == "1" && "$1" == "compose" && "$2" == "version" ]]; then
                    return 1
                fi
                echo "ENV:${COMPOSE_PROJECT_NAME:-}|$*" >> docker.calls
                if [[ "$1" == ps && "$2" == "-q" && "$*" == *"--filter label=com.docker.compose.project="* ]]; then
                    printf '%s\n' "$MOCK_OWN_RUNNING_IDS"
                elif [[ "$1" == ps && "$*" == *"--filter label=com.docker.compose.project="* && "$*" == *"--format {{.ID}}" ]]; then
                    printf '%s\n' "$MOCK_OWN_IDS"
                elif [[ "$1" == ps && "$*" == *"--filter label=com.docker.compose.project="* ]]; then
                    printf '%s\n' "$MOCK_PROJECT_CONTAINERS"
                elif [[ "$1" == ps && "$*" == *"com.docker.compose.project.config_files"* ]]; then
                    printf '%s\n' "$MOCK_LEGACY_CONTAINERS"
                elif [[ "$1" == ps ]]; then
                    printf '%s\n' "$MOCK_CONTAINERS"
                elif [[ "$*" == *" config" ]]; then
                    if [[ "$MOCK_COMPOSE_CONFIG_RC" != "0" ]]; then
                        return "$MOCK_COMPOSE_CONFIG_RC"
                    fi
                    if [[ "$*" == *"docker-compose.yml"* && ! -f .env ]] && grep -q 'env_file:' docker-compose.yml 2>/dev/null; then
                        echo "env file .env not found" >&2
                        return 1
                    fi
                    printf '%s' "$MOCK_COMPOSE_CONFIG"
                elif [[ "$*" == *" ps --services" ]]; then
                    printf '%s\n' "$MOCK_RUNNING_SERVICES"
                else
                    echo "$*"
                fi
            }
            docker-compose() { docker "$@"; }
            source "./scripts/$SCRIPT_NAME" "$@"
        """
        env = dict(
            os.environ,
            MOCK_CONTAINERS=containers,
            MOCK_PROJECT_CONTAINERS=project_containers if script == "start_all.sh" else containers,
            MOCK_LEGACY_CONTAINERS=legacy_containers,
            MOCK_OWN_IDS=own_running_ids,
            MOCK_OWN_RUNNING_IDS=own_running_ids,
            MOCK_COMPOSE_CONFIG=default_config if compose_config is None else compose_config,
            MOCK_COMPOSE_CONFIG_RC=str(compose_config_rc),
            MOCK_COMPOSE_V1="1" if compose_v1 else "0",
            MOCK_RUNNING_SERVICES=running_services,
            SCRIPT_NAME=script,
        )
        for key, value in (("OCTO_ALLOW_UPSTREAM_COMPOSE", allow), ("OCTO_UPSTREAM_COMPOSE_PROJECT", project),
                           ("COMPOSE_PROJECT_NAME", dev_project), ("DEV_REMOTE_HOST", None)):
            if value is None:
                env.pop(key, None)
            else:
                env[key] = value
        root = root or self.checkout()
        env_file = root / ".env"
        if with_env:
            env_file.write_text(env_text, encoding="utf-8")
        if env_local_text is not None:
            (root / ".env.local").write_text(env_local_text, encoding="utf-8")
        calls = root / "docker.calls"
        calls.write_bytes(b"")
        result = subprocess.run([bash, "-c", stub, "test", *args], cwd=root, env=env,
                                capture_output=True, encoding="utf-8", timeout=60)
        self.assertEqual(env_file.exists(), with_env)
        if not with_env and not project_containers and not legacy_containers and compose_config_rc == 0 and result.returncode != 0:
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
            (("--stop",), "0", True, ["--profile * stop"]),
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
        for action_args in (("--docker",), ("--no-pull",), ("--restart", "app")):
            for owner, directory in (("other", ""), ("mine", "/other/checkout")):
                with self.subTest(action=action_args, owner=owner, directory=directory):
                    root = self.checkout()
                    result = self.run_wrapper("--upstream-compose", *action_args, project="mine", root=root,
                                              with_env=True, containers=f"fixture-app|{owner}|{directory}")
                    self.assertEqual(result.returncode, 1, result.stderr)
                    for hint in ("fixture-app", owner, directory or "other"):
                        self.assertIn(hint, result.stderr)
                    calls = (root / "docker.calls").read_text()
                    self.assertNotIn(" up ", calls)
                    self.assertNotIn(" build ", calls)
        # Missing running service refuses --restart before build/up.
        missing_svc = self.run_wrapper("--upstream-compose", "--restart", "app", project="mine",
                                       with_env=True, running_services="postgres")
        self.assertEqual(missing_svc.returncode, 1)
        self.assertIn("app", missing_svc.stderr)
        # Disabled-profile container (odl-hybrid) and same-checkout Windows path do not cause false conflicts.
        root = self.checkout()
        win_dir = str(root).replace("/", "\\")
        own = self.run_wrapper("--upstream-compose", "--docker", project="mine", root=root, with_env=True,
                               containers=f"unrelated|other|/other\nWeKnora-odl-hybrid|dev|/dev\nfixture-app|mine|{win_dir}",
                               project_containers=f"cid1|{win_dir}|{win_dir}\\docker-compose.yml")
        self.assertEqual(own.returncode, 0, own.stderr)
        self.assertIn(" up --pull always -d", own.stdout)
        # Missing working_dir on a matching fixed container fails closed.
        missing_dir_fixed = self.run_wrapper("--upstream-compose", "--docker", project="mine", root=root, with_env=True,
                                             containers="fixture-app|mine|")
        self.assertEqual(missing_dir_fixed.returncode, 1)
        self.assertIn("fixture-app", missing_dir_fixed.stderr)
        # Resolved Compose config including active profile service catches WeKnora-odl-hybrid conflict.
        with_odl_cfg = "services:\n  app:\n    container_name: fixture-app\n  odl-hybrid:\n    container_name: WeKnora-odl-hybrid\n"
        blocked_odl = self.run_wrapper("--upstream-compose", "--docker", project="mine", root=root, with_env=True,
                                       compose_config=with_odl_cfg, containers="WeKnora-odl-hybrid|dev|/dev")
        self.assertEqual(blocked_odl.returncode, 1)
        self.assertIn("WeKnora-odl-hybrid", blocked_odl.stderr)
        self.assertNotIn(" up ", (root / "docker.calls").read_text())
        # Legacy root Compose containers in the same checkout warn on --stop / --list; mixed projects never emit project-wide stop.
        for flag, expected_verb in (("--stop", "stop"), ("--list", "ps")):
            with self.subTest(legacy_flag=flag):
                r_leg = self.checkout()
                leg_win = str(r_leg).replace("/", "\\")
                res = self.run_wrapper(flag, root=r_leg, legacy_containers=f"octotest|{leg_win}|{leg_win}\\docker-compose.yml")
                self.assertEqual(res.returncode, 1)
                self.assertIn(f'docker compose -p "octotest" -f docker-compose.yml {expected_verb}', res.stderr)
        r_mix = self.checkout()
        mix_win = str(r_mix).replace("/", "\\")
        mixed_leg = self.run_wrapper(
            "--stop", root=r_mix,
            legacy_containers=f"octotest|{mix_win}|{mix_win}\\docker-compose.yml\noctotest|{mix_win}|{mix_win}\\docker-compose.dev.yml",
        )
        self.assertEqual(mixed_leg.returncode, 1)
        self.assertIn("octotest", mixed_leg.stderr)
        self.assertNotIn("docker compose -p", mixed_leg.stderr)
        # Project ownership guard blocks upstream up/stop on dev, mixed/suffix config files, other worktree, or unlabeled containers.
        for action_args, with_env in ((("--upstream-compose", "--docker"), True), (("--stop",), False)):
            for proj_label in (
                f"cid1|{win_dir}|{win_dir}\\docker-compose.dev.yml",
                f"cid1|{win_dir}|{win_dir}\\docker-compose.yml,{win_dir}\\docker-compose.override.yml",
                f"cid1|{win_dir}|{win_dir}\\docker-compose.yml.bak",
                "cid2|/other/worktree|/other/docker-compose.yml",
                "cid3||",
            ):
                with self.subTest(action=action_args, proj_label=proj_label):
                    r_own = self.checkout()
                    blocked = self.run_wrapper(*action_args, project="shared", root=r_own, with_env=with_env,
                                               project_containers=proj_label)
                    self.assertEqual(blocked.returncode, 1)
                    self.assertIn("shared", blocked.stderr)
                    calls = (r_own / "docker.calls").read_text()
                    self.assertNotIn(" up ", calls)
                    self.assertNotIn(" stop", calls)

        # Upstream --stop must pin COMPOSE_PROJECT_NAME, cover all profiles across shells, fail closed on broken config,
        # and still stop verified containers when .env was removed despite app.env_file requiring .env.
        r_stop_ok = self.checkout()
        stop_ok = self.run_wrapper("--stop", root=r_stop_ok, dev_project="dev-stack", project="UpStream-Test", with_env=True)
        self.assertEqual(stop_ok.returncode, 0, stop_ok.stderr)
        stop_calls = (r_stop_ok / "docker.calls").read_text()
        self.assertIn("ENV:upstream-test|compose -p upstream-test -f docker-compose.yml --profile * stop", stop_calls)
        self.assertNotIn("ENV:dev-stack|compose -p", stop_calls)
        r_stop_v1 = self.checkout()
        stop_v1 = self.run_wrapper("--stop", root=r_stop_v1, project="UpStream-Test", with_env=True, compose_v1=True)
        self.assertEqual(stop_v1.returncode, 0, stop_v1.stderr)
        self.assertIn(
            "ENV:upstream-test|-p upstream-test -f docker-compose.yml --profile full --profile odl-hybrid --profile milvus --profile weaviate --profile doris stop",
            (r_stop_v1 / "docker.calls").read_text(),
        )
        r_stop_noenv = self.checkout()
        noenv_win = str(r_stop_noenv).replace("/", "\\")
        stop_noenv = self.run_wrapper(
            "--stop", root=r_stop_noenv, dev_project="dev-stack", project="UpStream-Test", with_env=False,
            project_containers=f"cid1|{noenv_win}|{noenv_win}\\docker-compose.yml\ncid2|{noenv_win}|{noenv_win}\\docker-compose.yml",
            own_running_ids="cid1\ncid2",
        )
        self.assertEqual(stop_noenv.returncode, 0, stop_noenv.stderr)
        noenv_calls = (r_stop_noenv / "docker.calls").read_text()
        self.assertIn("ENV:upstream-test|stop cid1 cid2", noenv_calls)
        self.assertNotIn(" config", noenv_calls)
        r_stop_bad = self.checkout()
        stop_bad = self.run_wrapper("--stop", root=r_stop_bad, dev_project="dev-stack", with_env=True, compose_config_rc=1)
        self.assertEqual(stop_bad.returncode, 1)
        self.assertNotIn(" stop", (r_stop_bad / "docker.calls").read_text())

    def test_dev_preserves_legacy_root_services(self):
        for action, verb in (("start", "up"), ("stop", "down")):
            for labels, conflict_kind, project, env_text, env_local_text, expected in (
                ("", None, None, "", None, "octotest"),
                ("cid1|{SELF}|{SELF}\\docker-compose.dev.yml", None, None, "", None, "octotest"),
                ("cid1|{SELF}|{SELF}\\docker-compose.dev.yml,{SELF}\\docker-compose.yml", "foreign", None, "", None, "octotest"),
                ("cid1|{SELF}|{SELF}\\docker-compose.yml,{SELF}\\docker-compose.dev.yml", "foreign", None, "", None, "octotest"),
                ("cid1|{SELF}|{SELF}\\docker-compose.dev.yml.save", "foreign", None, "", None, "octotest"),
                ("cid1|{SELF}|{SELF}\\docker-compose.dev.yml\ncid2|{SELF}|{SELF}\\docker-compose.yml", "foreign", None, "", None, "octotest"),
                ("cid1|{SELF}|{SELF}\\docker-compose.yml\ncid2|/other/worktree|/other/docker-compose.dev.yml", "foreign", None, "", None, "octotest"),
                ("cid1|{SELF}|{SELF}\\docker-compose.yml", "legacy", "Custom-Dev", "", None, "custom-dev"),
                ("cid1|{SELF}|{SELF}\\docker-compose.yml", "legacy", None, "COMPOSE_PROJECT_NAME=oldstack\n", None, "oldstack"),
                ("cid1|{SELF}|{SELF}\\docker-compose.yml", "legacy", None, "COMPOSE_PROJECT_NAME = oldstack # comment\n", None, "oldstack"),
                ("cid1|{SELF}|{SELF}\\docker-compose.yml", "legacy", None, "\ufeffCOMPOSE_PROJECT_NAME=bomstack\n", None, "bomstack"),
                ("cid1|{SELF}|{SELF}\\docker-compose.yml", "legacy", None, "COMPOSE_PROJECT_NAME: ColonStack # yaml\n", None, "colonstack"),
                ("cid1|{SELF}|{SELF}\\docker-compose.dev.yml", None, None, "\ufeffCOMPOSE_PROJECT_NAME: My-Dev\n", None, "my-dev"),
                ("cid1|{SELF}|{SELF}\\docker-compose.dev.yml", None, None,
                 "COMPOSE_PROJECT_NAME=work\nMULTI='line1\nCOMPOSE_PROJECT_NAME=second\nline3'\n", None, "work"),
                ("cid1|{SELF}|{SELF}\\docker-compose.dev.yml", None, None,
                 'COMPOSE_PROJECT_NAME=work\nMULTI="line1 \\"still open\nCOMPOSE_PROJECT_NAME=second\nline3"\n', None, "work"),
                ("cid1|{SELF}|{SELF}\\docker-compose.yml", "legacy", None, "COMPOSE_PROJECT_NAME=oldstack\n",
                 "COMPOSE_PROJECT_NAME = localstack\n", "localstack"),
                ("cid1|{SELF}|{SELF}\\docker-compose.dev.yml", None, None, "COMPOSE_PROJECT_NAME=oldstack\n",
                 "COMPOSE_PROJECT_NAME=localstack\n", "localstack"),
                ("cid1|/other/worktree|/other/docker-compose.dev.yml", "foreign", None, "",
                 "COMPOSE_PROJECT_NAME=localstack\n", "localstack"),
                ("cid1|{SELF}|{SELF}\\deploy\\octo\\compose.yaml", "foreign", None, "",
                 "COMPOSE_PROJECT_NAME=prodstack\n", "prodstack"),
                ("cid1||", "foreign", None, "", "COMPOSE_PROJECT_NAME=mystery\n", "mystery"),
            ):
                with self.subTest(action=action, labels=labels, expected=expected):
                    root = self.checkout()
                    resolved_labels = labels.replace("{SELF}", str(root).replace("/", "\\"))
                    result = self.run_wrapper(action, root=root, script="dev.sh", with_env=True,
                                              containers=resolved_labels, dev_project=project,
                                              env_text=env_text, env_local_text=env_local_text)
                    calls = (root / "docker.calls").read_text()
                    self.assertIn(f"ps -a --filter label=com.docker.compose.project={expected} --format", calls)
                    self.assertIn('com.docker.compose.project.config_files', calls)
                    if conflict_kind == "legacy":
                        self.assertEqual(result.returncode, 1)
                        self.assertNotRegex(calls, r"\b(up|down)\b")
                        for hint in (expected, f'docker compose -p "{expected}" -f docker-compose.yml stop',
                                     "./scripts/dev.sh start", "make upstream-start"):
                            self.assertIn(hint, result.stderr)
                    elif conflict_kind == "foreign":
                        self.assertEqual(result.returncode, 1)
                        self.assertNotRegex(calls, r"\b(up|down)\b")
                        self.assertIn("COMPOSE_PROJECT_NAME", result.stderr)
                        self.assertNotIn("docker compose -p", result.stderr)
                    else:
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertRegex(calls, rf"ENV:{expected}\|compose -p {expected} -f docker-compose\.dev\.yml .*\b{verb}\b")
        # Paired start/stop: start enables langfuse by default (or optional profiles); stop covers all profiles and pins COMPOSE_PROJECT_NAME.
        r_pair = self.checkout()
        res_start = self.run_wrapper("start", root=r_pair, script="dev.sh", with_env=True)
        self.assertEqual(res_start.returncode, 0, res_start.stderr)
        self.assertIn("ENV:octotest|compose -p octotest -f docker-compose.dev.yml --profile langfuse up -d",
                      (r_pair / "docker.calls").read_text())
        res_stop_v2 = self.run_wrapper("stop", root=r_pair, script="dev.sh", with_env=True)
        self.assertEqual(res_stop_v2.returncode, 0, res_stop_v2.stderr)
        self.assertIn("ENV:octotest|compose -p octotest -f docker-compose.dev.yml --profile * down",
                      (r_pair / "docker.calls").read_text())
        res_stop_v1 = self.run_wrapper("stop", root=r_pair, script="dev.sh", with_env=True, compose_v1=True)
        self.assertEqual(res_stop_v1.returncode, 0, res_stop_v1.stderr)
        self.assertIn(
            "ENV:octotest|-p octotest -f docker-compose.dev.yml --profile full --profile odl-hybrid --profile opensearch-ui down",
            (r_pair / "docker.calls").read_text(),
        )
        # Empty assignment followed by an inline comment must stay empty and never execute comment words.
        for env_comment in ("DEV_REMOTE_HOST= #local\n", "DEV_REMOTE_HOST= # leave blank\n",
                            "DEV_REMOTE_HOST: # leave blank\n", "COMPOSE_PROJECT_NAME= # comment\n"):
            with self.subTest(env_comment=env_comment):
                r_cmt = self.checkout()
                res_cmt = self.run_wrapper("start", root=r_cmt, script="dev.sh", with_env=True, env_text=env_comment)
                self.assertEqual(res_cmt.returncode, 0, res_cmt.stderr)
                self.assertIn("ENV:octotest|compose -p octotest -f docker-compose.dev.yml --profile langfuse up -d",
                              (r_cmt / "docker.calls").read_text())
        # Dev stop must fail closed when compose config parsing fails.
        r_bad_cfg = self.checkout()
        res_bad_cfg = self.run_wrapper("stop", root=r_bad_cfg, script="dev.sh", with_env=True, compose_config_rc=1)
        self.assertEqual(res_bad_cfg.returncode, 1)
        self.assertNotIn(" down", (r_bad_cfg / "docker.calls").read_text())
        # Unparseable, bare, escaped, unclosed-multiline, or interpolated COMPOSE_PROJECT_NAME must fail closed.
        for bad_env in (
            "COMPOSE_PROJECT_NAME=${OTHER:-foo}\n",
            'COMPOSE_PROJECT_NAME="unclosed\n',
            'COMPOSE_PROJECT_NAME="a\\nb"\n',
            "COMPOSE_PROJECT_NAME bad\n",
            "MULTI='unclosed\nCOMPOSE_PROJECT_NAME=work\n",
            'MULTI="unclosed\nCOMPOSE_PROJECT_NAME=work\n',
        ):
            for action in ("start", "stop"):
                with self.subTest(action=action, bad_env=bad_env):
                    root = self.checkout()
                    res = self.run_wrapper(action, root=root, script="dev.sh", with_env=True, env_text=bad_env)
                    self.assertEqual(res.returncode, 1)
                    self.assertNotRegex((root / "docker.calls").read_text(), r"\b(up|down)\b")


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
