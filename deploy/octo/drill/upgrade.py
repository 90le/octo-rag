"""Hosted-runner-only upgrade drill. All identities, networks and volumes are disposable."""
import hashlib
import io
import tarfile
import time
import json
import os
from pathlib import Path
import secrets
import subprocess
import tempfile

if __name__ != "__main__" or not __debug__ or (
    os.getenv("GITHUB_ACTIONS"), os.getenv("RUNNER_ENVIRONMENT")
) != ("true", "github-hosted"):
    raise SystemExit("requires an isolated GitHub-hosted VM")

OLD = "299b8688da7505acd0a7e2aa8b121c1fbcb046a8"
NEW = os.environ["DRILL_CANDIDATE"]
# The candidate runs all embedded migrations, including those after the 180/181 batch.
TARGET = max(int(p.name.split("_", 1)[0]) for p in Path("candidate/migrations/versioned").glob("[0-9]*_*.up.sql"))
assert TARGET >= 181
PREFIX = "restore" + secrets.token_hex(6)
WORK = Path(os.environ["RUNNER_TEMP"])
DRILL = Path(__file__).resolve().parent
# Both releases cap interactive passwords at 32 characters.
PASSWORD = secrets.token_hex(12) + "Aa9!"
# The old Compose template requires a password even with --no-deps.
OLD_GRAPH_PASSWORD = secrets.token_hex(20)
CONFIG = {
    "DB_USER": "drill", "DB_NAME": "drill", "DB_PASSWORD": secrets.token_hex(20),
    "REDIS_PASSWORD": secrets.token_hex(20),
    "SYSTEM_AES_KEY": secrets.token_hex(16), "SYSTEM_SIGNING_KEY": secrets.token_hex(32),
    "JWT_SECRET": secrets.token_hex(32), "OCTO_EMBEDDING_UPSTREAM": "https://unused.invalid/v1",
    "AUTO_MIGRATE": "false", "AUTO_RECOVER_DIRTY": "false",
    "OCTO_PRESERVE_DELETING_KNOWLEDGE": "false", "DISABLE_REGISTRATION": "true",
    "RETRIEVE_DRIVER": "postgres", "GRAPH_ENGINE": "postgres",
}
# Never forward runner tokens, production DSNs, Compose project variables or
# arbitrary overrides to a container. No host ports, no external service calls.
ENV = {k: os.environ[k] for k in ("PATH", "HOME")}
STATE = "SELECT version,dirty FROM schema_migrations;"
DRAIN = """SELECT
 (SELECT count(*) FROM octo_message_inbox WHERE state IN ('queued','processing','reply_pending')) +
 (SELECT count(*) FROM sync_logs WHERE status='running') +
 (SELECT count(*) FROM github_document_sync_runs WHERE status='running') +
 (SELECT count(*) FROM knowledges WHERE parse_status IN ('pending','processing','finalizing')) +
 (SELECT count(*) FROM agent_collaborations WHERE status IN ('active','cancelling'));"""
EVIDENCE = """SELECT k.title,c.content,m.content,m.knowledge_references->0->>'knowledge_id'
 FROM knowledges k JOIN chunks c ON k.id=c.knowledge_id JOIN messages m
 ON m.knowledge_references->0->>'chunk_id'=c.id WHERE k.id='legacy-doc';"""
EXPECTED = "Guide|old-chunk|old-answer|legacy-doc"
LEGACY = "SELECT md5(data),version FROM agent_collaborations WHERE id='history';"


def run(args, data=None, env=None, fail=False, timeout=240):
    result = subprocess.run(args, input=data, capture_output=True, env=env or ENV, timeout=timeout)
    if bool(result.returncode) != fail:
        # Do not expose secrets, response bodies, health logs or full Compose config.
        error = result.stderr.decode(errors="replace")
        for value in [PASSWORD, OLD_GRAPH_PASSWORD, *CONFIG.values()]:
            if len(value) >= 12:
                error = error.replace(value, "<redacted>")
        raise RuntimeError(f"{args[0]} exited {result.returncode}: {error[-1400:]}")
    return result.stdout


def image(component, sha):
    return f"local/octo-upgrade-{component}:{sha}"


class Stack:
    def __init__(self, name, sha, folder):
        self.name = PREFIX + name
        self.sha = sha
        self.env = dict(ENV, **CONFIG, OCTO_APP_IMAGE=image("app", sha),
                        OCTO_UI_IMAGE=image("frontend", sha), OCTO_DOCREADER_IMAGE=image("docreader", sha))
        tree = "prior" if sha == OLD else "candidate"
        assert run(["git", "-C", tree, "rev-parse", "HEAD"]).decode().strip() == sha
        override = folder / (name + ".yaml")
        # Only the baseline and restored services need the IPv4 probe
        # backported. Exercise the candidate template from the drill PR.
        template = DRILL.parent / "compose.yaml"
        baseline_override = ""
        if sha == OLD:
            self.env["NEO4J_PASSWORD"] = OLD_GRAPH_PASSWORD
            template = Path(tree) / "deploy/octo/compose.yaml"
            baseline_override = '''    healthcheck:
      test: ["CMD", "wget", "-q", "--spider", "http://127.0.0.1/"]
  app:
    environment:
      NEO4J_ENABLE: "false"
'''
        override.write_text(f"""networks:
  octo-network:
    internal: true
services:
  frontend:
    ports: !reset []
{baseline_override}""")
        self.command = ["docker", "compose", "--env-file", "/dev/null", "-p", self.name,
                        "-f", str(template), "-f", str(override)]
        config = json.loads(self.dc("config", "--format", "json"))
        assert config["name"] == self.name and config["networks"]["octo-network"]["internal"]
        assert not any(s.get("ports") for s in config["services"].values())
        for vol in config["volumes"].values():
            assert not vol.get("external") and vol["name"].startswith(self.name + "_")
        self.volumes = config["volumes"]
        self.network = config["networks"]["octo-network"]["name"]
        self.gateway = self.name + "-entry"

    def dc(self, *args, **kw):
        return run([*self.command, *args], env=self.env, **kw)

    @property
    def db(self):
        return ["-U", self.env["DB_USER"], "-d", self.env["DB_NAME"]]

    def sql(self, query):
        return self.dc("exec", "-T", "postgres", "psql", "-XqAt", "-v", "ON_ERROR_STOP=1", *self.db,
                       data=query.encode()).decode().strip()

    def start(self, *services):
        print(self.name, "starting", *services)
        self.dc("up", "--wait", "--wait-timeout", "180", "-d", "--no-deps", *services, timeout=300)

    def migrate(self, fail=False):
        print(self.name, "executing migrate", "expected failure" if fail else "expected success")
        self.dc("--profile", "migrate", "run", "--rm", "--no-deps", "migrate", fail=fail)

    def dump(self):
        return self.dc("exec", "-T", "postgres", "pg_dump", "-Fc", "--no-privileges", "--no-owner", *self.db)

    def volume(self, name, archive=None):
        volume = self.volumes[name]["name"]
        cmd = ["docker", "run", "--rm", "--network", "none", "-i", "-v",
               volume + ":/backup" + (":ro" if archive is None else ""),
               "redis:7.0-alpine", "tar", "-C", "/backup"]
        if archive is None:
            return run([*cmd, "-cf", "-", "."])
        run([*cmd, "-xf", "-"], data=archive)

    def cold(self):
        self.dc("stop", "postgres", "redis")
        return {key: self.volume(key) for key in ("postgres-data", "redis-data", "app-data")}

    def recover(self, saved, logical):
        # Create fresh volumes from the target Compose project without starting
        # any process. The candidate uses logical restore and rollback uses
        # the offline copy of the complete database volume.
        self.dc("up", "--no-start", "--no-deps", "postgres", "redis", "app")
        for name, backup in saved.items():
            if name.endswith("-data") and (not logical or name != "postgres-data"):
                self.volume(name, backup)
        self.start("postgres", "redis")
        if logical:
            # The database created by ParadeDB's entrypoint already owns
            # extension schemas. Never discard or overwrite that database.
            self.sql("CREATE DATABASE drill_restored TEMPLATE template0")
            self.env["DB_NAME"] = "drill_restored"
            assert self.sql("SELECT to_regnamespace('paradedb') IS NULL AND to_regclass('schema_migrations') IS NULL") == "t"
            self.dc("exec", "-T", "postgres", "pg_restore", "--exit-on-error", "--no-owner",
                    "--no-privileges", *self.db, data=saved["dump"])
        assert self.sql(STATE) == "179|f"
        assert self.sql(EVIDENCE) == EXPECTED
        assert self.redis("GET", "drill:baseline") == "ready"

    def redis(self, *args):
        return self.dc("exec", "-T", "redis", "sh", "-ec",
                       'export REDISCLI_AUTH="$REDIS_PASSWORD"; exec redis-cli --raw "$@"',
                       "redis", *args).decode().strip()

    def serve(self, register=False):
        self.env["DISABLE_REGISTRATION"] = "false" if register else "true"
        self.start("docreader")
        self.start("app")
        self.start("frontend")
        print(self.dc("exec", "-T", "frontend", "sh", "-ec",
                      'wget -q --spider http://127.0.0.1/; echo "IPv4 probe OK"; '
                      'if wget -q --spider http://localhost/; then echo "localhost OK"; '
                      'else echo "localhost failed on the same running server"; fi').decode().strip())
        run(["docker", "run", "--network", self.network, "-d", "--name", self.gateway,
             "-e", "APP_HOST=app", image("frontend", self.sha)])
        for service in ("app", "frontend", "docreader"):
            cid = self.dc("ps", "-q", service).decode().strip()
            actual = run(["docker", "inspect", "-f", "{{.Image}}", cid])
            expected = run(["docker", "image", "inspect", "-f", "{{.Id}}", image(service, self.sha)])
            assert actual == expected
        for attempt in range(30):
            try:
                run(["docker", "exec", self.gateway, "nginx", "-t"])
                run(["docker", "exec", self.gateway, "nginx", "-s", "reload"])
                break
            except RuntimeError:
                if attempt == 29:
                    raise
                time.sleep(1)
        self.dc("exec", "-T", "frontend", "nginx", "-s", "reload")

    def stop(self):
        run(["docker", "stop", self.gateway])
        self.dc("stop", "frontend", "app", "docreader")

    def probe(self, mode, session=""):
        params = dict(mode=mode, password=PASSWORD, sha=self.sha, gateway=self.gateway, session=session)
        script = ("params = " + repr(params) + "\n").encode() + (DRILL / "upgrade-probe.py").read_bytes()
        if mode == "reader":
            self.dc("exec", "-T", "docreader", "/app/.venv/bin/python", "-", data=script)
            return
        # The slimmed app image ships POSIX sh/curl rather than python3, so
        # verify app-local env and /data/files inside app and run the HTTP/JSON
        # probe from docreader over the same internal octo-network.
        expected_reg = "false" if mode == "seed" else "true"
        self.dc(
            "exec", "-T", "--user", "appuser", "app", "sh", "-ec",
            'test "$AUTO_MIGRATE" = "false" && '
            'test "$AUTO_RECOVER_DIRTY" = "false" && '
            'test "$OCTO_PRESERVE_DELETING_KNOWLEDGE" = "false" && '
            'test "$DISABLE_REGISTRATION" = "$1"',
            "sh", expected_reg,
        )
        if mode != "seed":
            self.dc(
                "exec", "-T", "--user", "appuser", "app", "sh", "-ec",
                'test "$(cat /data/files/old-fixture.md)" = "legacy-reference" && '
                'test ! -e /data/files/new-fixture.md',
            )
        output = self.dc("exec", "-T", "docreader", "/app/.venv/bin/python", "-", data=script)
        if mode == "seed":
            self.dc("exec", "-T", "--user", "appuser", "app", "sh", "-ec",
                    "printf '%s' 'legacy-reference' > /data/files/old-fixture.md")
        elif mode == "candidate":
            self.dc("exec", "-T", "--user", "appuser", "app", "sh", "-ec",
                    "printf '%s' 'candidate-only' > /data/files/new-fixture.md")
        return json.loads(output)

    def seed(self, identity):
        # These IDs were issued by the isolated API. Pass them through psql
        # variables as data, never as fragments of SQL.
        self.dc("exec", "-T", "postgres", "psql", "-Xq", "-v", "ON_ERROR_STOP=1", *self.db,
                "-v", "tenant=" + str(identity["tenant"]), "-v", "owner=" + identity["user"],
                "-v", "session=" + identity["session"], data=(DRILL / "upgrade-seed.sql").read_bytes())
        assert self.sql(EVIDENCE) == EXPECTED
        assert self.redis("SET", "drill:baseline", "ready") == "OK"

    def assert_unchanged(self, fingerprint):
        assert self.sql(STATE) == "179|f" and self.sql(LEGACY) == fingerprint
        assert self.sql("""SELECT to_regclass('idx_sync_logs_one_running') IS NULL
          AND to_regclass('agent_collaboration_children') IS NULL
          AND to_regclass('agent_collaboration_payloads') IS NULL
          AND NOT EXISTS(SELECT FROM information_schema.columns
            WHERE table_name='agent_collaborations' AND column_name='runtime_data')""") == "t"


def digest(snapshot):
    return {k: hashlib.sha256(v).hexdigest() for k, v in snapshot.items()}


def check_file(snapshot, name, content):
    with tarfile.open(fileobj=io.BytesIO(snapshot["app-data"])) as files:
        matches = [m for m in files if m.isfile() and m.name.removeprefix("./") == name]
        assert len(matches) == 1 and files.extractfile(matches[0]).read() == content


def drill(folder):
    old = Stack("old", OLD, folder)
    new = Stack("new", NEW, folder)
    recovered = Stack("recovered", OLD, folder)
    print("Baseline", OLD, "candidate", NEW)
    old.start("postgres", "redis")
    old.migrate()
    assert old.sql(STATE) == "179|f"
    old.serve(register=True)
    old.probe("reader")
    user = old.probe("seed")
    old.stop()
    old.seed(user)
    assert old.sql(DRAIN) == "0"
    fingerprint = old.sql(LEGACY)
    assert fingerprint.endswith("|3")
    print("Old images: identity, UI, authenticated session, parser and drain passed")
    saved = {"dump": old.dump(), **old.cold()}
    assert all(saved.values())
    original = digest(saved)
    check_file(saved, "old-fixture.md", b"legacy-reference")
    print("Cold and logical recovery point SHA256", original)
    new.recover(saved, logical=True)
    new.assert_unchanged(fingerprint)
    assert new.sql(DRAIN) == "0"
    # Force failure on the final index after the first DDL has succeeded.
    new.sql("CREATE INDEX idx_agent_collab_cleanup ON agent_collaborations(version)")
    new.migrate(fail=True)
    new.assert_unchanged(fingerprint)
    assert new.sql("SELECT to_regclass('idx_agent_collab_cleanup') IS NOT NULL") == "t"
    new.sql("DROP INDEX idx_agent_collab_cleanup")
    print("Candidate: fault blocked cutover, 179 clean with neither upgrade visible")
    new.migrate()
    assert new.sql(STATE) == f"{TARGET}|f" and new.sql(LEGACY) == fingerprint
    assert new.sql("""SELECT parent_message_id,child_session_id,version,runtime_data='',compacted
      FROM agent_collaborations a JOIN agent_collaboration_children c ON c.group_id=a.id
      WHERE a.id='history'""") == "old-message|child|3|t|f"
    assert new.sql("SELECT indisunique AND indisvalid FROM pg_index WHERE indexrelid='idx_sync_logs_one_running'::regclass") == "t"
    assert new.sql(EVIDENCE) == EXPECTED
    new.migrate()
    new.serve()
    new.probe("reader")
    changed = new.probe("candidate", user["session"])
    assert changed["session"] != user["session"]
    assert new.sql("""SELECT a.compacted,a.runtime_data<>'',p.body::json->'Members'->0->>'Config'
        FROM agent_collaborations a JOIN agent_collaboration_payloads p ON p.group_id=a.id
        WHERE a.id='history'""") == "t|t|{}"
    print(f"Candidate: {TARGET} clean, lookup keys, idempotence, old session/message, file and live split passed")
    new.stop()
    # Inject a verification failure after the new write. Retain the failed
    # candidate on its own volumes; never replay unknown side effects.
    new.sql("UPDATE knowledges SET title='fault' WHERE id='legacy-doc'")
    assert new.sql(EVIDENCE) != EXPECTED
    count = "SELECT count(*) FROM sessions WHERE title='candidate'"
    assert new.sql(count) == "1"
    delta = {"dump": new.dump(), **new.cold()}
    assert all(delta.values()) and delta["app-data"] != saved["app-data"]
    check_file(delta, "new-fixture.md", b"candidate-only")
    print("Candidate-only changes quarantined", digest(delta))
    assert digest(saved) == original
    recovered.recover(saved, logical=False)
    recovered.assert_unchanged(fingerprint)
    assert recovered.sql(count) == "0"
    recovered.serve()
    recovered.probe("reader")
    recovered.probe("recovered", user["session"])
    assert recovered.sql(EVIDENCE) == EXPECTED
    recovered.stop()
    recovered.dc("stop", "redis", "postgres")
    new.start("postgres")
    assert new.sql(count) == "1" and new.sql(STATE) == f"{TARGET}|f"
    new.dc("stop", "postgres")
    print("PASS: separate restored volumes, old images, 179 clean, document/reference, login and write; candidate delta retained")


with tempfile.TemporaryDirectory(dir=WORK) as temp:
    drill(Path(temp))
