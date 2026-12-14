#!/usr/bin/env python3
"""Offline upstream decisions. Only 'plan --write' persists a pinned window."""
from __future__ import annotations

import argparse
from collections import Counter, defaultdict
from fnmatch import fnmatchcase
import json
import os
from pathlib import Path
import re
import sys

if __name__ == "__main__":
    sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
import octo_modules
import upstream_gap as gap
import upstream_touch as touch


CLOSED = {"ported", "adapted", "equivalent", "excluded"}
STATES = CLOSED | {"pending", "planned", "partial", "blocked", "review"}
PINS = ("base", "since", "through", "local")
DEFAULT_LEDGER = Path("config/octo_port.json")

# Candidate relationships, never replacement instructions. Each comparison
# names both endpoints and a distinction that path similarity cannot resolve.
COMPARISONS = (
    ("wiki-progress", "overlap", "核对同库 stats 请求、刷新时序和重试入口", (
        "frontend/src/views/knowledge/KnowledgeBase.vue", "frontend/src/views/knowledge/wiki/WikiBrowser.vue")),
    ("wiki-recovery", "complementary", "队列与文档结果口径不同，保留恢复和批量重试", (
        "frontend/src/views/knowledge/wiki/WikiGenerationDrawer.vue",
        "frontend/src/views/knowledge/wiki/WikiDocumentRecovery.vue")),
    ("search", "multi-entry", "核对员工、应用、知识库授权与引用，不合并不同协议的入口", (
        "cli/cmd/search/*", "cli/internal/mcp/tools.go", "internal/mcpserver/tools_retrieve.go",
        "tests/knowledge_contract/contract_test.go", "internal/agent/tools/search_knowledge.go")),
    ("cli-identity", "compatibility", "核对旧入口、配置优先级、输出协议与写确认", (
        "cli/cmd/root.go", "cli/internal/identity/*", "internal/brand/identity.go")),
    ("file-delivery", "complementary", "区分成果登记、发送与重发，核对原会话授权和未知回执", (
        "internal/im/octo_output*.go", "internal/im/octo_resend.go",
        "internal/im/octo/file_delivery*.go", "internal/octobusiness/file_delivery.go")),
)


def duplicates(paths):
    paths = [p.replace("\\", "/").removeprefix("./") for p in paths]
    hints = []
    for capability, relation, check, entries in COMPARISONS:
        hits = sorted({p for p in paths if any(fnmatchcase(p, pattern) for pattern in entries)})
        if hits:
            hints.append(dict(capability=capability, relation=relation, hits=hits, compare=entries, check=check))
    return hints


def require(condition, message):
    if not condition:
        raise ValueError(message)


def sha(value):
    return isinstance(value, str) and re.fullmatch("[0-9a-f]{40}", value)


def positive(value):
    return type(value) is int and value > 0


def unique(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, f"重复字段 {key}")
        result[key] = value
    return result


def parse_records(records):
    require(isinstance(records, list), "决策必须为 JSON 数组")
    result = {}
    for row in records:
        require(isinstance(row, dict) and sha(row.get("sha")), "需要完整上游 SHA")
        key = row["sha"]
        require(isinstance(row.get("status"), str) and row["status"] in STATES, f"{key} 状态无效")
        for name in ("reason", "feature", "evidence", "remaining", "recheck"):
            require(isinstance(row.get(name, ""), str), f"{key} {name} 必须是文本")
        for name, predicate in (("depends_on", sha), ("octo_prs", positive)):
            items = row.get(name, [])
            require(isinstance(items, list) and all(predicate(v) for v in items), f"{key} {name} 无效")
            row[name] = sorted(set(items))
        require(key not in row["depends_on"], f"{key} 不能依赖自己")
        if "upstream_pr" in row:
            require(positive(row["upstream_pr"]), f"{key} 上游 PR 编号无效")
        allowed = {"sha", "status", "feature", "reason", "evidence", "remaining", "recheck",
                   "upstream_pr", "octo_prs", "depends_on"}
        require(not row.keys() - allowed, f"{key} 未知字段 {row.keys() - allowed}")
        require(key not in result or row == result[key], f"{key} 同批结论不一致")
        result[key] = row
    return result


def read_ledger(path):
    if not path.exists():
        return {}, {}
    data = json.loads(path.read_text(encoding="utf-8-sig"), object_pairs_hook=unique)
    require(isinstance(data, dict) and set(data) == {"version", "window", "decisions"}
            and data["version"] == 1, "无法识别迁移账本")
    window = data["window"]
    require(isinstance(window, dict) and window.keys() == set(PINS) and all(map(sha, window.values())),
            "账本缺少完整的比较边界")
    return window, parse_records(data["decisions"])


def save_ledger(path, window, decisions, original):
    data = dict(version=1, window=window, decisions=[decisions[k] for k in sorted(decisions)])
    raw = (json.dumps(data, ensure_ascii=False, sort_keys=True, indent=2) + "\n").encode()
    # Reject a concurrent update between inventory and commit. The exclusive
    # sibling is also the atomic replacement, never a partially written ledger.
    temp = path.with_name(path.name + ".lock")
    stream = temp.open("xb")
    try:
        with stream:
            current = path.read_bytes() if path.exists() else None
            require(current == original, "账本在分析期间已变化，请重新读取")
            if current == raw:
                return
            stream.write(raw)
        temp.replace(path)
    finally:
        temp.unlink(missing_ok=True)


def merged_prs(base, tip):
    """Map each local witness to the first mainline PR that introduced it."""
    parents = {}
    for line in gap.git("rev-list", "--parents", base + ".." + tip).splitlines():
        key, *links = line.split()
        parents[key] = links
    first = gap.git("log", "--first-parent", "--reverse", "--no-show-signature",
                    "--format=%H %s", base + ".." + tip)
    result = {}
    for line in first.splitlines():
        key, _, subject = line.partition(" ")
        match = re.match(r"Merge pull request #(\d+) ", subject)
        number = int(match[1]) if match else None
        stack = [key]
        while stack:
            key = stack.pop()
            if key in result or key not in parents:
                continue
            result[key] = number
            stack.extend(parents[key])
    return result


def classify(item, files, preview, decision):
    groups = defaultdict(list)
    for path in item["paths"]:
        groups[files[path]["status"]].append(path)
    keep = sorted(groups["core"] + groups["optional"])
    retired, unknown = groups["retired"], groups["review"]
    item.update(modules=sorted({files[p]["module"] for p in item["paths"]}),
                keep=keep, retired=retired, unknown=unknown, preview=preview,
                candidates=duplicates(item["paths"]))
    pr = gap.PR_REF.search(item["subject"])
    status = "review"
    reason = "仅有提交或路径线索，核实实际调用和测试"
    if unknown or not item["paths"]:
        reason = "存在未知路径或无可核对路径"
    elif retired and not keep:
        status, reason = "excluded", "仅涉及产品清单中的退出模块，边界变更时复核"
    elif retired:
        reason = "混合提交，分别核对共享代码、构建依赖和退出路径"
    elif item["match"] == "same_commit" and preview["status"] == "unchanged":
        status, reason = "ported", "相同提交可达且预演文件树不变"
    elif (item["match"] == "source_sha" and not item["review_reasons"]
          and preview["status"] == "unchanged" and item["candidate_prs"]):
        status, reason = "ported", "来源 SHA、合入 PR 和三方预演均吻合，仅证明提交覆盖"
    elif item["match"] == "source_sha" and item.get("source_overlap") and item.get("uncovered_sources"):
        status, reason = "partial", "来源提交仅覆盖部分实现路径，核对未覆盖部分"
    elif item["match"] == "missing" and preview["status"] == "clean":
        status, reason = "planned", "未匹配历史记录，预演无冲突，执行前核对功能与权限"

    item.update(upstream_pr=item.get("upstream_pr") or (int(pr[1]) if pr else None), octo_prs=[], feature="", depends_on=[],
                evidence="", remaining="\n".join(item.get("uncovered_sources", [])), recheck="",
                status=status, reason=reason)
    if decision:
        item.update(decision)
        state = decision["status"]
        item["reason"] = decision.get("reason", "")
        item["remaining"] = decision.get("remaining", "")
        required = ["reason"]
        if state in CLOSED:
            required.extend(["evidence", "recheck"])
        if state == "partial":
            required.append("remaining")
        missing = [f for f in required if not decision.get(f, "").strip()]
        if state in {"ported", "adapted"} and not decision["octo_prs"]:
            missing.append("octo_prs")
        if missing or (state in CLOSED and decision.get("remaining", "").strip()):
            item["status"] = "review"
            item["review_reasons"].append("缺少 " + ", ".join(missing) if missing else "尚有未决差异")
        if state == "excluded" and retired and (keep or unknown):
            item["status"] = "review"
            item["review_reasons"].append("混合提交不可整笔排除")
    elif status == "excluded":
        item.update(evidence="config/octo_modules.json", recheck="产品维护清单变化", remaining="")
    elif status == "ported":
        item.update(evidence=", ".join(item["local_shas"]), recheck="重新预演目标提交",
                    octo_prs=item["candidate_prs"])
    return item


def schedule(rows):
    """Serialise writes and prior providers, then honour explicit prerequisites."""
    previous = {}
    pending = {}
    for row in rows:
        if row["status"] in CLOSED:
            continue
        deps = set(row["depends_on"])
        for module in row["module_dependencies"]:
            if module in previous:
                deps.add(previous[module])
        for module in row["modules"]:
            if module in previous:
                deps.add(previous[module])
            previous[module] = row["sha"]
        row["after"] = sorted(deps)
        if row["status"] == "planned" and row["preview"]["status"] == "clean" and not row["unknown"]:
            pending[row["sha"]] = deps
    done = {r["sha"] for r in rows if r["status"] in CLOSED}
    batches = []
    while pending:
        ready = [key for key, deps in pending.items() if deps <= done]
        if not ready:
            break
        batches.append(ready)
        for key in ready:
            del pending[key]
        done.update(ready)
    for row in rows:
        if row["sha"] in pending:
            row["blocked_by"] = sorted(pending[row["sha"]] - done)
    return batches


def plan(window, records, incoming):
    audit = gap.compare(window["base"], window["since"], window["through"], window["local"],
                        audit=True, strict_paths=True)
    index = {item["sha"]: item for item in audit["commits"]}
    require(not incoming.keys() - index.keys(), "导入的上游 SHA 不在本次非合并提交范围")
    order = gap.git("rev-list", "--reverse", "--topo-order", "--no-merges",
                    window["since"] + ".." + window["through"]).split()
    preview = {}
    if order:
        data = touch.report(argparse.Namespace(baseline=window["base"], local=window["local"],
                                               revisions=order, preview=True))
        preview = {entry["sha"]: entry["preview"] for entry in data["revisions"]}
    catalog = octo_modules.load_catalog()
    files = octo_modules.classify(sorted({p for item in index.values() for p in item["paths"]}), catalog)
    merges = merged_prs(window["base"], window["local"])
    upstream = merged_prs(window["base"], window["through"])
    for item in index.values():
        item["upstream_pr"] = upstream.get(item["sha"])
        item["candidate_prs"] = sorted({merges[k] for k in item["local_shas"] if merges.get(k)})
    known_prs = set(merges.values())
    rows = [classify(index[key], files, preview[key], records.get(key)) for key in order]
    for item in rows:
        if item["status"] in {"ported", "adapted"} and set(item["octo_prs"]) - known_prs:
            item["status"] = "review"
            item["review_reasons"].append("当前对照版本缺少声称已合入的 PR")
        item["module_dependencies"] = sorted({
            dependency for name in item["modules"]
            for dependency in catalog["modules"].get(name, {}).get("depends_on", [])
        } - set(item["modules"]))
    batches = schedule(rows)
    scheduled = {key for batch in batches for key in batch}
    remaining = [r["sha"] for r in rows if r["status"] not in CLOSED]
    hotspots = Counter(p for row in rows for p in row["preview"].get("conflicts", []))
    counts = dict(commits=len(rows), by_status=dict(Counter(r["status"] for r in rows)),
                  upstream_prs=len({r["upstream_pr"] for r in rows if r["upstream_pr"]}),
                  octo_prs=len({pr for r in rows for pr in r["octo_prs"]}),
                  features=len({r["feature"].strip() for r in rows if r["feature"].strip()}),
                  ungrouped=sum(not r["feature"].strip() for r in rows), remaining=len(remaining))
    return dict(window=window, counts=counts, commits=rows, batches=batches,
                blocked=[key for key in remaining if key not in scheduled],
                conflicts=dict(hotspots.most_common()))


def run(args):
    if args.command == "duplicates":
        require(args.paths, "请提供待开发路径")
        return {"candidates": duplicates(args.paths)}
    require(not args.paths, "仅 duplicates 接受路径")
    original = args.ledger.read_bytes() if args.write and args.ledger.exists() else None
    saved, records = read_ledger(args.ledger)
    refs = {k: getattr(args, k) or saved.get(k) for k in PINS}
    refs["base"] = refs["base"] or gap.FORK_POINT
    refs["since"] = refs["since"] or refs["base"]
    refs["through"] = refs["through"] or "upstream/main"
    refs["local"] = refs["local"] or "origin/main"
    resolved = touch.resolve_commits(refs.values())
    window = {k: resolved[v] for k, v in refs.items()}
    incoming = {}
    if args.decisions:
        incoming = parse_records(json.loads(args.decisions.read_text(encoding="utf-8-sig"), object_pairs_hook=unique))
        for key, decision in incoming.items():
            require(args.replace or key not in records or records[key] == decision,
                    f"{key} 已有不同结论，核对后用 --replace 更新")
        records.update(incoming)
    data = plan(window, records, incoming)
    if args.write:
        args.ledger.parent.mkdir(parents=True, exist_ok=True)
        save_ledger(args.ledger, window, records, original)
    return data


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("status", "analyze", "plan", "verify", "report", "duplicates"))
    parser.add_argument("paths", nargs="*")
    for name in PINS:
        parser.add_argument("--" + name, help="覆盖账本的固定提交")
    parser.add_argument("--ledger", type=Path, default=DEFAULT_LEDGER)
    parser.add_argument("--decisions", type=Path, help="单批人工结论 JSON 数组")
    parser.add_argument("--replace", action="store_true", help="允许显式修订已有结论")
    parser.add_argument("--write", action="store_true", help="仅 plan 可写入账本")
    parser.add_argument("--json", action="store_true")
    args = parser.parse_args(argv)
    try:
        require(not args.write or args.command == "plan", "仅 plan 支持 --write")
        data = run(args)
    except (OSError, ValueError, SystemExit) as exc:
        print(json.dumps({"error": str(exc)}, ensure_ascii=False) if args.json else str(exc))
        return 2
    if args.json or args.command == "duplicates":
        print(json.dumps(data, ensure_ascii=False))
    else:
        print(data["window"])
        print(data["counts"])
        if args.command != "status":
            for item in data["commits"]:
                print(item["sha"], item["status"], item["reason"], item["subject"])
            print("可并行批次", data["batches"])
            print("待决", data["blocked"])
            print("冲突路径", data["conflicts"])
    return int(args.command == "verify" and data["counts"]["remaining"] > 0)


if __name__ == "__main__":
    os.chdir(touch.ROOT)
    sys.stdout.reconfigure(encoding="utf-8", errors="backslashreplace")
    sys.exit(main())
