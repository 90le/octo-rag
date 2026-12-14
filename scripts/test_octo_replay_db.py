#!/usr/bin/env python3
"""Opt-in isolated #4822 upgrade. A caller cannot supply a database or SQL."""
import hashlib
import os
from pathlib import Path
import secrets
import socket
import sqlite3
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
import octo_replay as replay


@unittest.skipUnless(os.environ.get("OCTO_REPLAY_HISTORY") == "1", "requires pinned upstream and Octo objects")
class IsolatedUpgrade(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.files = replay.migration(replay.DEFAULTS, replay.V101)["additions"]

    def up(self, path, digest):
        body = self.files[path]
        self.assertEqual(hashlib.sha256(body.encode()).hexdigest(), digest)
        return body

    def test_sqlite_previous_tenant(self):
        sql = self.up("migrations/sqlite/000083_tenant_default_settings.up.sql",
                      "2f6eec97586cdd32809e4e2fc5ea582ba27c0bb113e8bc7b6fd6ca93b92b2b7c")
        db = sqlite3.connect(":memory:")
        self.addCleanup(db.close)
        db.executescript("""
            CREATE TABLE tenants(id INTEGER PRIMARY KEY, name TEXT NOT NULL);
            INSERT INTO tenants VALUES(42, 'before');
            PRAGMA user_version = 82;
        """)
        db.executescript("BEGIN;\n" + sql + "\nPRAGMA user_version = 83; COMMIT;")
        self.assertEqual(db.execute("PRAGMA user_version").fetchone(), (83,))
        self.assertEqual(db.execute("SELECT * FROM tenants").fetchone(), (42, "before", None))
        db.execute("UPDATE tenants SET default_settings='{}' WHERE id=42")
        db.execute("INSERT INTO tenants(id,name) VALUES(43,'after')")
        self.assertEqual(db.execute("SELECT name,default_settings FROM tenants ORDER BY id").fetchall(),
                         [("before", "{}"), ("after", None)])

    @unittest.skipUnless(os.environ.get("OCTO_REPLAY_PG_BIN"), "set OCTO_REPLAY_PG_BIN to PostgreSQL 17 bin")
    def test_postgres_previous_tenant(self):
        sql = self.up("migrations/versioned/000167_tenant_default_settings.up.sql",
                      "adc126543b467dd2d2369a6e168099b00ff0a7caff16478aa879343e194058fe")
        binaries = Path(os.environ["OCTO_REPLAY_PG_BIN"]).resolve(strict=True)
        env = {k: v for k, v in os.environ.items() if not k.upper().startswith("PG")}
        with tempfile.TemporaryDirectory(prefix="replay-") as tmp:
            root = Path(tmp).resolve()
            data = root / "db"
            account = "replay_" + secrets.token_hex(8)
            pw = root / "secret"
            pw.write_text(secrets.token_hex(24), encoding="ascii")
            pw.chmod(0o600)

            def run(tool, *args, text=None, connect=False):
                cmd = [binaries / (tool + (".exe" if os.name == "nt" else "")), *args]
                entry = dict(env, PGPASSWORD=pw.read_text(encoding="ascii")) if connect else env
                # On Windows the server inherits pg_ctl handles. A pipe would
                # remain open until shutdown and stall a successful start.
                if tool == "pg_ctl":
                    with (root / "control.log").open("ab") as log:
                        subprocess.run(cmd, env=entry, cwd=root, stdin=subprocess.DEVNULL, stdout=log,
                                       stderr=log, timeout=90, check=True)
                    return ""
                result = subprocess.run(cmd, env=entry, input=text, cwd=root, capture_output=True,
                                        encoding="utf-8", errors="replace", timeout=90)
                self.assertEqual(result.returncode, 0, result.stderr[-1200:])
                return result.stdout.strip()

            self.assertRegex(run("initdb", "--version"), r"PostgreSQL\) 17\.")
            run("initdb", "-D", data, "-U", account, "--pwfile", pw,
                "--no-locale", "-E", "UTF8", "--auth=scram-sha-256")
            with socket.socket() as sock:
                sock.bind(("127.0.0.1", 0))
                port = str(sock.getsockname()[1])
            args = ["-X", "-w", "-h", "127.0.0.1", "-p", port, "-U", account,
                    "-d", "postgres", "-At", "-v", "ON_ERROR_STOP=1", "-q"]
            try:
                run("pg_ctl", "-D", data, "-l", root / "pg.log", "-w", "-t", "45",
                    "-o", f"-h 127.0.0.1 -p {port}", "start")
                info = (data / "postmaster.pid").read_text(encoding="utf-8").splitlines()
                self.assertEqual(Path(info[1]).resolve(), data)
                self.assertEqual(info[3], port)
                actual = run("psql", *args, text="SHOW data_directory;", connect=True)
                self.assertEqual(Path(actual).resolve(), data)
                result = run("psql", *args, text="""
                    CREATE TABLE tenants(id INTEGER PRIMARY KEY, name TEXT NOT NULL);
                    INSERT INTO tenants VALUES(42,'before');
                    CREATE TABLE schema_migrations(version BIGINT PRIMARY KEY, dirty BOOLEAN NOT NULL);
                    INSERT INTO schema_migrations VALUES(166,false);
                    BEGIN;
                    UPDATE schema_migrations SET dirty=true;
                """ + sql + """
                    UPDATE schema_migrations SET version=167, dirty=false;
                    COMMIT;
                    SELECT version,dirty FROM schema_migrations;
                    SELECT id,name,default_settings IS NULL FROM tenants;
                    UPDATE tenants SET default_settings='{}' WHERE id=42;
                    INSERT INTO tenants(id,name) VALUES(43,'after');
                    SELECT name,default_settings FROM tenants ORDER BY id;
                """, connect=True)
                self.assertEqual(result.splitlines(), ["167|f", "42|before|t", "before|{}", "after|"])
            finally:
                if (data / "postmaster.pid").exists():
                    run("pg_ctl", "-D", data, "-m", "fast", "-w", "stop")


if __name__ == "__main__":
    unittest.main()
