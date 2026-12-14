#!/usr/bin/env python3
"""Read-only port replay. Never apply SQL or update the ledger from this command."""
from __future__ import annotations

import argparse
from collections import Counter
import json
from pathlib import Path
import re
import sys

if __name__ == "__main__":
    sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import octo_port as port
import upstream_gap as gap
import upstream_touch as touch


BASE = "3e22822c1d2397be730c458c7539d0eb8c113a24"
LOCAL = "732eec22320ed3e7cd4f3fed99af4a1dd57c89a3"
TIP = "d167127197930233527b55cdfe77db3544a826d8"
SINCE = "ff44a4e2e8ac912443ee30cb196edb16863e30a3"
START = "0aa6c399e3c641e27c5f8abddade9f820473f5ca"
V101 = "66fc065c3a085387c51d2cf58feea76750ea2d76"
V102 = "410264f72ff458820deb9a07fa60259d1ad98533"
DEFAULTS = "dacb9c2643bdfe7b3f95e0d96e1584513b27f3a2"
IMPORTED = "9425527147ef7e5ec63315a872bcc6d9c60a50b0"
WIKI = "48c8b39a645c4d318d390f3595a217244fb943e4..1a5cbbbfd7544b81489d73aa87cb6526ac3bc791"
SQL = re.compile(r"migrations/(versioned|sqlite)/([0-9]{6})_([A-Za-z0-9_]+)\.(up|down)\.sql")


def pair(paths):
    """Adapt one additive file set only. Renames and edits need review."""
    files = {}
    for line in paths:
        status, _, path = line.partition("\t")
        match = SQL.fullmatch(path)
        port.require(status == "A" and match, "只接受新增迁移，历史修改需人工复核")
        db, number, name, direction = match.groups()
        port.require((db, direction) not in files, "每次只处理一对双库迁移")
        files[db, direction] = (number, name, path)
    port.require(len(files) == 4 and len({v[1] for v in files.values()}) == 1,
                 "缺少同名的 PostgreSQL / SQLite up、down 文件")
    for db in ("versioned", "sqlite"):
        port.require(files[db, "up"][0] == files[db, "down"][0], "up/down 编号不一致")
    return files


def migration(source, local):
    source, local = map(gap.resolve_commit, [source, local])
    parents = gap.git("show", "-s", "--format=%P", source).split()
    port.require(len(parents) == 1, "仅适配单父提交，先拆分合并提交")
    files = pair(gap.git("diff", "--no-renames", "--name-status", parents[0], source, "--",
                         "migrations/versioned", "migrations/sqlite").splitlines())
    inventory = gap.git("ls-tree", "-r", "--name-only", local, "--", "migrations").splitlines()
    plan, additions = {}, {}
    for db in ("versioned", "sqlite"):
        old, name, _ = files[db, "up"]
        root = f"migrations/{db}/"
        numbers, prior = set(), set()
        for path in inventory:
            if not path.startswith(root):
                continue
            prefix = re.match(r"([0-9]{6})_", path[len(root):])
            if prefix:
                numbers.add(prefix[1])
            historical = SQL.fullmatch(path)
            if historical and historical[3] == name:
                prior.add(historical[2])
        port.require(numbers, "本地缺少迁移基线")
        port.require(len(prior) <= 1, "同名迁移出现多个版本，需人工复核")
        target = next(iter(prior)) if prior else f"{int(max(numbers))+1:06d}"
        port.require(len(target) == 6, "迁移编号越界")
        plan[db] = dict(source=old, target=target, occupied=old in numbers, present=bool(prior))
        for direction in ("up", "down"):
            src = files[db, direction][2]
            dest = f"{root}{target}_{name}.{direction}.sql"
            body = gap.git("show", f"{source}:{src}")
            # Never rewrite SQL identifiers, constants, or historical files.
            body = body.replace(f"RAISE NOTICE '[Migration {old}]", f"RAISE NOTICE '[Migration {target}]")
            if prior:
                port.require(dest in inventory, "本地迁移不完整")
                existing = gap.git("show", f"{local}:{dest}")
                if existing.startswith(("-- Ported from Tencent/WeKnora ", "-- Upstream-Commit: ")):
                    existing = existing.partition("\n")[2]
                port.require(existing == body, f"{dest} 同名但内容不同，需人工复核")
            else:
                additions[dest] = f"-- Upstream-Commit: {source} ({db} {old})\n" + body
    port.require(len(additions) in (0, 4), "仅一个数据库已移植，需核验历史")
    return dict(source=source, local=local, mapping=plan, additions=additions,
                verify=["internal/database/migration_sqlite_versioned_schema_test.go", "docs/ops/runbook.md"])


def preview(local, revisions):
    data = touch.report(argparse.Namespace(baseline=BASE, local=local,
                                          revisions=revisions, preview=True))
    port.require(not data["counts"].get("unknown"), "存在无法判定的三方预演")
    return data


def hotspots():
    """Compare both historical source sets at their own pre-port tips."""
    audit = gap.compare(BASE, BASE, TIP, LOCAL, audit=True, strict_paths=True)["commits"]
    batches = []
    for start, end in ((START, V101), (V101, V102)):
        witnesses = set(gap.git("rev-list", start + ".." + end).split())
        sources = [c["sha"] for c in audit if c["scope"] == "code" and c["match"] == "source_sha"
                   and witnesses.intersection(c["local_shas"])]
        port.require(sources, "历史批次缺少来源证据")
        data = preview(start, sources)
        counts = Counter(p for c in data["revisions"] for p in c["preview"].get("conflicts", []))
        batches.append(dict(start=start, end=end, commits=len(sources), counts=data["counts"],
                            paths=dict(counts.most_common())))
    shared = set(batches[0]["paths"]).intersection(batches[1]["paths"])
    return dict(base=BASE, through=TIP, local=LOCAL, batches=batches,
                repeated={p: [b["paths"][p] for b in batches] for p in sorted(shared)})


def check_inventory(expected, rows):
    found = Counter(row["sha"] for row in rows)
    return dict(missing=sorted(expected - found.keys()), unexpected=sorted(found.keys() - expected),
                duplicates=sorted(k for k, n in found.items() if n > 1),
                # This fixture covers shared code. None is retired or already ported.
                wrong_skip=sorted(row["sha"] for row in rows if row["status"] in port.CLOSED))


def replay(ledger):
    _, records = port.read_ledger(ledger)
    port.require(DEFAULTS in records, "缺少 #4822 的历史决策")
    window = dict(base=BASE, since=SINCE, through=TIP, local=LOCAL)
    expected = set(gap.git("rev-list", "--no-merges", SINCE + ".." + TIP).split())
    # Future decisions cannot retroactively close this pinned pre-port window.
    records = {DEFAULTS: records[DEFAULTS]}
    first = port.plan(window, records, {})
    second = port.plan(window, records, {})
    port.require(first == second, "两次计划不一致")
    port.require(len(expected) == 10 and first["counts"]["upstream_prs"] == 6,
                 "固定范围应为 10 笔非合并提交、6 个上游 PR")
    findings = check_inventory(expected, first["commits"])
    port.require(not any(findings.values()), json.dumps(findings))
    # A source SHA appears in Octo #485 (only a test) and #532 (actual settings).
    old = port.plan(dict(window, since=gap.resolve_commit(DEFAULTS+"^"), through=DEFAULTS), records, {})
    witness = old["commits"][0]
    port.require(witness["status"] == "partial" and {485, 532} <= set(witness["candidate_prs"]),
                 "#4822 不能仅按来源 SHA 判定已完成")
    wiki_ids = set(gap.git("rev-list", "--no-merges", WIKI).split())
    rows = [c for c in first["commits"] if c["sha"] in wiki_ids]
    port.require(len(rows) == 5, "Wiki 基线缺项")
    singles = Counter(p for row in rows for p in row["preview"].get("conflicts", []))
    group = preview(LOCAL, [WIKI])["revisions"][0]["preview"]
    combined = set(group.get("conflicts", []))
    port.require(len(singles) == 7 and len(combined) == 3, "Wiki 冲突路径基线变化")
    initial, repeated = migration(DEFAULTS, V101), migration(DEFAULTS, IMPORTED)
    port.require(len(initial["additions"]) == 4 and not repeated["additions"], "双库迁移重复或缺失")
    return dict(window=window, inventory=findings, counts=first["counts"], batches=first["batches"],
                repeat_identical=True, second_migration_files=len(repeated["additions"]),
                migration=initial["mapping"], wiki=dict(range=WIKI, commits=len(rows),
                independent_path_hits=sum(singles.values()), distinct_paths=len(singles),
                group_paths=sorted(combined), fewer_distinct_paths=len(singles)-len(combined)))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("hotspots")
    commands.add_parser("replay").add_argument("--ledger", type=Path, default=port.DEFAULT_LEDGER)
    m = commands.add_parser("migration")
    m.add_argument("source")
    m.add_argument("--local", default="HEAD")
    args = parser.parse_args(argv)
    try:
        if args.command == "migration":
            result = migration(args.source, args.local)
        elif args.command == "hotspots":
            result = hotspots()
        else:
            result = replay(args.ledger)
        print(json.dumps(result, ensure_ascii=False, sort_keys=True))
    except (ValueError, OSError, SystemExit) as exc:
        print(json.dumps({"error": str(exc)}, ensure_ascii=False))
        return 2
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
