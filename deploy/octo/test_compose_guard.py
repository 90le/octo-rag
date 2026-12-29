"""Offline snapshots only. No Docker socket, user configuration or credentials."""
from copy import deepcopy
import os
from pathlib import Path
import re
import shutil
import subprocess
import textwrap
import unittest

if __package__:
    from . import compose_guard as guard
else:
    import compose_guard as guard


def fixture(name):
    network = name + "_net"
    result = {"name": name, "networks": {"octo-network": {"name": network}}, "volumes": {}, "services": {}}
    containers = []
    for service, target in guard.DATA.items():
        volume = name + "_" + service
        result["volumes"][service] = {"name": volume}
        result["services"][service] = {"networks": {"octo-network": None}, "volumes": [
            {"type": "volume", "source": service, "target": target}]}
        containers.append({"Config": {"Labels": {"com.docker.compose.project": name,
                                                  "com.docker.compose.service": service}},
                           "NetworkSettings": {"Networks": {network: {}}},
                           "Mounts": [{"Type": "volume", "Name": volume, "Destination": target, "RW": True}]})
    env = {key: name + key for key in guard.ANCHORED}
    env.update(AUTO_MIGRATE="false", AUTO_RECOVER_DIRTY="false")
    result["services"]["app"]["environment"] = env
    return result, containers


class GuardTests(unittest.TestCase):
    def setUp(self):
        self.before, self.containers = fixture("legacy")
        self.candidate = deepcopy(self.before)
        self.others = [fixture(name)[0] for name in ("dev", "test")]

    def verify(self, state="171|f|4"):
        guard.verify("legacy", self.before, self.candidate, self.containers, state, self.others)

    def test_image_change_preserves_legacy_mounts(self):
        self.candidate["services"]["app"]["image"] = "new-build"
        self.verify()

    def test_sql_defaults_and_persistent_services(self):
        source = Path(__file__).with_name("compose.yaml").read_text(encoding="utf-8")
        app = source.split("\n  app:\n", 1)[1].split("\n  migrate:\n", 1)[0]
        env = app.split("\n    environment:\n", 1)[1]
        self.assertEqual(re.findall(r"^      - RETRIEVE_DRIVER=(.*)$", env, re.MULTILINE),
                         ["${RETRIEVE_DRIVER:-postgres}"])
        self.assertEqual(set(guard.DATA), {"app", "postgres", "redis"})
        self.assertEqual(set(guard.KEYS), {"DB_PASSWORD", "REDIS_PASSWORD", "SYSTEM_AES_KEY"})
        self.assertEqual(source.count("SSRF_WHITELIST_EXTRA=${SSRF_WHITELIST_EXTRA:-embedding-adapter}"), 2)
        self.assertNotRegex(source.replace("NEO4J_ENABLE", "").lower(), "milvus|neo4j")

    def test_app_graph_engine_precedence(self):
        source = Path(__file__).with_name("compose.yaml").read_text(encoding="utf-8")
        app = source.split("\n  app:\n", 1)[1].split("\n  migrate:\n", 1)[0]
        env = app.split("\n    environment:\n", 1)[1].split("\n    depends_on:", 1)[0]
        keys = ("GRAPH_ENGINE", "NEO4J_ENABLE")
        for key in keys:
            self.assertEqual(re.findall(rf"^      - {key}=(.*)$", env, re.MULTILINE), [f"${{{key}:-}}"])
        for supplied, expected in (
            ({}, "postgres"),
            ({"NEO4J_ENABLE": "false"}, "disabled"),
            ({"GRAPH_ENGINE": "postgres", "NEO4J_ENABLE": "false"}, "postgres"),
            ({"GRAPH_ENGINE": "disabled", "NEO4J_ENABLE": "true"}, "disabled"),
        ):
            with self.subTest(supplied=supplied):
                rendered = {key: supplied.get(key, "") for key in keys}
                self.assertEqual(guard.effective_graph_engine(rendered), expected)
                self.candidate["services"]["app"]["environment"].update(rendered)
                self.verify()

    def test_reject_retired_graph_engine_in_candidate(self):
        self.candidate["services"]["app"]["environment"]["GRAPH_ENGINE"] = "neo4j"
        with self.assertRaises(ValueError):
            self.verify()

    def test_candidate_retrieve_drivers(self):
        self.before["services"]["app"]["environment"]["RETRIEVE_DRIVER"] = "milvus"
        env = self.candidate["services"]["app"]["environment"]
        env.pop("RETRIEVE_DRIVER", None)
        self.verify()
        for value in ("", "postgres", "postgres,milvus", " qdrant, postgres ,postgres"):
            with self.subTest(value=value):
                env["RETRIEVE_DRIVER"] = value
                self.verify()
        for value in ("milvus", "qdrant", "milvus,qdrant", " , ", "unknown", "sqlite", "postgres,sqlite"):
            with self.subTest(value=value), self.assertRaisesRegex(ValueError, "RETRIEVE_DRIVER"):
                env["RETRIEVE_DRIVER"] = value
                self.verify()

        env.update(DB_DRIVER=" Postgres ", RETRIEVE_DRIVER="postgres, sqlite ")
        with self.assertRaisesRegex(ValueError, "RETRIEVE_DRIVER"):
            self.verify()
        env["DB_DRIVER"] = "sqlite"
        for value in ("sqlite", "sqlite,milvus"):
            with self.subTest(value=value):
                env["RETRIEVE_DRIVER"] = value
                self.verify()
        for value in ("postgres", "sqlite,postgres"):
            with self.subTest(value=value), self.assertRaisesRegex(ValueError, "RETRIEVE_DRIVER"):
                env["RETRIEVE_DRIVER"] = value
                self.verify()
        env.update(DB_DRIVER="mysql", RETRIEVE_DRIVER="")
        with self.assertRaisesRegex(ValueError, "DB_DRIVER"):
            self.verify()

    def test_refuse_new_volume_or_project(self):
        self.candidate["volumes"]["postgres"]["name"] = "new-volume"
        with self.assertRaises(ValueError):
            self.verify()
        self.candidate = deepcopy(self.before)
        self.candidate["name"] = "new-project"
        with self.assertRaises(ValueError):
            self.verify()

    def test_actual_runtime_is_authoritative(self):
        self.containers[0]["Mounts"][0]["Name"] = "other"
        with self.assertRaises(ValueError):
            self.verify()
        self.containers.pop(0)
        with self.assertRaises(ValueError):
            self.verify()

    def test_exclude_other_environments(self):
        self.others[0]["volumes"]["redis"]["name"] = "legacy_redis"
        with self.assertRaises(ValueError):
            self.verify()
        self.others.pop(0)
        self.others[0]["services"]["app"]["environment"]["SYSTEM_AES_KEY"] = "legacySYSTEM_AES_KEY"
        with self.assertRaises(ValueError):
            self.verify()

    def test_empty_or_dirty_database(self):
        for state in ("", "1|t|2", "1|f|0", "1|f|1\n2|f|1"):
            with self.subTest(state=state), self.assertRaises(ValueError):
                self.verify(state)

    def test_forbid_surprise_migration_and_identity_change(self):
        for key in ("AUTO_MIGRATE", "AUTO_RECOVER_DIRTY", "DB_NAME", "DB_HOST", "SYSTEM_AES_KEY"):
            self.candidate = deepcopy(self.before)
            self.candidate["services"]["app"]["environment"][key] = "true"
            with self.subTest(key=key), self.assertRaises(ValueError):
                self.verify()


class CredentialCommandTests(unittest.TestCase):
    """Execute the template shell fragments with synthetic inputs and fake CLIs."""

    def test_redis_never_interpolate_credentials_into_argv(self):
        source = Path(__file__).with_name("compose.yaml").read_text(encoding="utf-8")
        redis = source.split("\n  redis:\n")[1].split("\n  embedding-adapter:\n")[0]
        startup = textwrap.dedent(redis.split("      - |\n")[1].split("    environment:")[0])
        ping = re.search(r"""test: \["CMD-SHELL", '(.*)'\]""", redis).group(1)
        for command in (startup, ping):
            self.assertNotRegex(command, r"\$\{REDIS_PASSWORD")
            self.assertNotRegex(command, r" (?:-a \"?\$\$REDIS_PASSWORD|-p |--requirepass )")
        self.assertIn("exec docker-entrypoint.sh redis-server -", startup)
        self.assertIn("REDISCLI_AUTH=", ping)
        shell = shutil.which("bash")
        if os.name == "nt":
            git_bash = Path(os.environ.get("ProgramFiles", "")) / "Git" / "bin" / "bash.exe"
            shell = str(git_bash) if git_bash.is_file() else None
        if not shell:
            self.skipTest("Bash is needed for offline credential handoff probes")
        value = "abc '/\"$literal\\folder# café\ntrailing space "
        env = {**os.environ, "REDIS_PASSWORD": value,
               "EXPECTED": value, "LC_ALL": "C"}

        def run(script):
            return subprocess.run([shell, "--noprofile", "--norc", "-ec", script.replace("$$", "$")],
                                  env=env, timeout=5, check=True, capture_output=True).stdout

        # Avoid any Docker commands, even on machines with the real entrypoint.
        script = startup.replace("exec docker-entrypoint.sh", "fake_entry")
        config = run('fake_entry() { test "$*" = "redis-server -"; test -z "$REDIS_PASSWORD"; cat; }\n' + script)
        self.assertEqual(config, ('appendonly yes\nrequirepass "' +
                                  ''.join('\\x%02x' % b for b in value.encode()) + '"\n').encode())
        run('redis-cli() { test "$*" = ping && test "$REDISCLI_AUTH" = "$EXPECTED" && echo PONG; }\n' + ping)


if __name__ == "__main__":
    unittest.main()
