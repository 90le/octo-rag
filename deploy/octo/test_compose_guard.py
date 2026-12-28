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

    def test_app_forwards_graph_engine_and_keeps_legacy_default(self):
        source = Path(__file__).with_name("compose.yaml").read_text(encoding="utf-8")
        app = source.split("\n  app:\n", 1)[1].split("\n  migrate:\n", 1)[0]
        env = app.split("\n    environment:\n", 1)[1]
        entries = re.findall(r"^      - (GRAPH_ENGINE=.*)$", env, re.MULTILINE)
        self.assertEqual(entries, ["GRAPH_ENGINE=${GRAPH_ENGINE:-}"])
        self.assertIn("      - NEO4J_ENABLE=true\n", env)
        self.assertIn("      - NEO4J_URI=bolt://neo4j:7687\n", env)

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

    def test_redis_and_neo4j_never_interpolate_credentials_into_argv(self):
        source = Path(__file__).with_name("compose.yaml").read_text(encoding="utf-8")
        redis = source.split("\n  redis:\n")[1].split("\n  milvus:\n")[0]
        neo4j = source.split("\n  neo4j:\n")[1].split("\n  embedding-adapter:\n")[0]
        startup = textwrap.dedent(redis.split("      - |\n")[1].split("    environment:")[0])
        ping = re.search(r"""test: \["CMD-SHELL", '(.*)'\]""", redis).group(1)
        query = " ".join(neo4j.split("        - >-\n")[1].split("      interval:")[0].split())
        for command in (startup, ping, query):
            self.assertNotRegex(command, r"\$\{(?:NEO4J_PASSWORD|REDIS_PASSWORD)")
            self.assertNotRegex(command, r" (?:-a \"?\$\$REDIS_PASSWORD|-p |--requirepass )")
        self.assertIn("exec docker-entrypoint.sh redis-server -", startup)
        self.assertIn("REDISCLI_AUTH=", ping)
        self.assertIn("NEO4J_PASSWORD=", query)
        shell = shutil.which("bash")
        if os.name == "nt":
            git_bash = Path(os.environ.get("ProgramFiles", "")) / "Git" / "bin" / "bash.exe"
            shell = str(git_bash) if git_bash.is_file() else None
        if not shell:
            self.skipTest("Bash is needed for offline credential handoff probes")
        value = "abc '/\"$literal\\folder# café\ntrailing space "
        env = {**os.environ, "REDIS_PASSWORD": value, "NEO4J_AUTH": "user/" + value,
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
        run('cypher-shell() { test "$NEO4J_USERNAME" = user; test "$NEO4J_PASSWORD" = "$EXPECTED"; '
            'test "$*" = "-a bolt://localhost:7687 RETURN 1"; }\n' + query)


if __name__ == "__main__":
    unittest.main()
