#!/usr/bin/env python3
"""Read the Octo RAG roadmap without modifying Git, the ledger, or a remote."""
from __future__ import annotations

import argparse
import hashlib
import json
import re
import sys
from collections import Counter
from graphlib import CycleError, TopologicalSorter
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
DIRECTORY = Path("docs/roadmap/octo-rag")
ACTIVE = ("in_progress", "review", "ci_pending", "merged", "verifying")
PAUSED = ("blocked", "deferred", "cancelled")
LAYERS = {"S": "source", "A": "automation", "I": "isolated", "R": "real"}


def require(condition, message):
    if not condition:
        raise ValueError(message)


def unique_pairs(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, f"重复 JSON 键 {key}")
        result[key] = value
    return result


def parse_plan(text):
    """Read only the task rows in the eight numbered phase sections."""
    tasks = {}
    phase = None
    for number, line in enumerate(text.splitlines(), 1):
        if line.startswith("## "):
            match = re.match(r"## 阶段 ([0-7]) ", line)
            phase = int(match[1]) if match else None
        if not re.match(r"^\|\s*T", line):
            continue
        cells = [c.strip() for c in line.strip("|").split("|")]
        require(phase is not None and len(cells) == 7 and all(cells), f"PLAN.md 第 {number} 行格式错误")
        key, priority, goals, deps, level, title, acceptance = cells
        require(re.fullmatch(rf"T0{phase}\d{{2}}", key) and key not in tasks, f"任务编号重复或阶段不符 {key}")
        require(priority in {"P0", "P1", "P2"} and level in LAYERS, f"{key} 优先级或验收层级无效")
        tasks[key] = {
            "id": key, "phase": phase, "title": title, "priority": priority,
            "goals": goals.split(","), "depends_on": [] if deps == "-" else deps.split(","),
            "level": level, "acceptance": acceptance,
        }
    require({t["phase"] for t in tasks.values()} == set(range(8)), "计划缺少阶段")
    graph = {k: t["depends_on"] for k, t in tasks.items()}
    for key, deps in graph.items():
        require(len(set(deps)) == len(deps) and set(deps) <= tasks.keys(), f"{key} 有未知或重复依赖")
    try:
        TopologicalSorter(graph).prepare()
    except CycleError as error:
        raise ValueError(f"依赖成环 {error.args[1]}") from error
    return tasks


def filled(value):
    return isinstance(value, str) and bool(value.strip())


def validate_record(task, record):
    key = task["id"]
    require(isinstance(record, dict), f"{key} 记录必须是对象")
    state = record.get("status")
    require(state in ("pending", *ACTIVE, *PAUSED, "completed"), f"{key} 状态无效")
    allowed = {"status", "branch", "pr", "commit", "next_action", "reason", "decision", "evidence"}
    require(record.keys() <= allowed, f"{key} 存在未定义字段")
    for field in ("branch", "next_action", "reason", "decision"):
        if field in record:
            require(filled(record[field]), f"{key} 的 {field} 必须是非空文本")
    if state in ACTIVE or state in ("blocked", "deferred"):
        require(filled(record.get("next_action")), f"{key} 缺少下一步")
    if state in PAUSED:
        require(filled(record.get("reason")), f"{key} 缺少原因")
    if state == "cancelled":
        require(filled(record.get("decision")), f"{key} 缺少取消依据")
    if state == "in_progress":
        require(filled(record.get("branch")), f"{key} 缺少分支")
    if state in (*ACTIVE[1:], "completed") or "pr" in record:
        require(type(record.get("pr")) is int and record["pr"] > 0, f"{key} 缺少有效 PR")
    if state in ("merged", "verifying", "completed") or "commit" in record:
        sha = record.get("commit")
        require(filled(sha) and re.fullmatch("[a-f0-9]{40}", sha), f"{key} 需要完整合并 SHA")
    evidence = record.get("evidence", {})
    require(isinstance(evidence, dict) and evidence.keys() <= set(LAYERS.values()), f"{key} 证据层级无效")
    require(all(filled(v) for v in evidence.values()), f"{key} 的证据必须是非空文本")
    if state == "completed":
        for level, name in LAYERS.items():
            require(filled(evidence.get(name)), f"{key} 缺少 {name} 验收证据")
            if task["level"] == level:
                break


# v1.4.0: technical readiness and milestone acceptance are separate.
TABLES = {
    "PRD.md": {"D": 12}, "persistent-workspace.md": {"W": 17},
    "continuous-collaboration.md": {"A": 11, "B": 10, "C": 15},
    "unified-skills.md": {"E": 16}, "knowledge-originals.md": {"K": 16, "U": 10},
}
GATES = {
    "M1": {"T0448"}, "M2": {"T0449"}, "M3": {"T0450", "T0434"},
    "M4": {"T0616", "T0618"}, "M5": {"T0715"}, "M6": {"T0712"},
}


def contract_digest(rows):
    return hashlib.sha256("\n".join(sorted(" ".join(row.split()) for row in rows)).encode()).hexdigest()


def frozen_contracts(directory, plan):
    """Fingerprint reviewed tables without tying them to surrounding prose."""
    fingerprints, cases = {}, {}
    for filename, groups in TABLES.items():
        path = directory / filename
        require(path.is_file(), f"缺少冻结文档 {filename}")
        text = path.read_text(encoding="utf-8")
        for prefix, size in groups.items():
            rows = re.findall(rf"^\| {prefix}\d\d \|.*$", text, re.M)
            keys = [row.split("|")[1].strip() for row in rows]
            require(sorted(keys) == [f"{prefix}{i:02}" for i in range(1, size + 1)],
                    f"{filename} {prefix} 编号缺失或重复")
            fingerprints[prefix] = contract_digest(rows)
            if prefix == "U":
                replay = text.partition("### 连续回放\n")[2].split("\n#", 1)[0]
                steps = re.findall(r"^(\d+)\. (.+)$", replay, re.M)
                require([n for n, _ in steps] == list(map(str, range(1, 11))), "连续回放缺失或乱序")
                fingerprints["sequence"] = contract_digest([f"{n}. {step}" for n, step in steps])
                for key, row in zip(keys, rows):
                    mapping = row.split("|")[2].strip()
                    stage = mapping.split(" ", 1)[0]
                    ids = set(re.findall(r"T\d{4}", mapping))
                    require(stage in GATES and ids, f"{key} 缺少阶段或任务")
                    cases[key] = (stage, ids)
    stages = re.findall(r"^\| M[1-6] .*$", plan, re.M)
    require(len(stages) == 12, "缺少里程碑或放行条件")
    fingerprints["M"] = contract_digest(stages)
    rows = re.findall(r"^\| T\d{4} \| P\d \| [^|]*\bG2[1-4]\b.*$", plan, re.M)
    require(len(rows) == 56, "冻结任务行缺失")
    fingerprints["tasks"] = contract_digest(rows)
    return fingerprints, cases


def validate_freeze(directory, plan, tasks, freeze):
    require(isinstance(freeze, dict), "缺少 v140 冻结记录")
    expected, cases = frozen_contracts(directory, plan)
    scope = {k for k, t in tasks.items() if set(t["goals"]) & {"G21", "G22", "G23", "G24"}}
    require(len(scope) == 56, "v1.4.0 任务范围变化")
    for key in ("T0595", "T0614", "T0619", "T0620", "T0712"):
        require(key in scope and "T0715" in tasks[key]["depends_on"], f"{key} 缺少 IM 前置验收")
    closure = {}
    for key in TopologicalSorter({k: t["depends_on"] for k, t in tasks.items()}).static_order():
        closure[key] = {key}.union(*(closure[d] for d in tasks[key]["depends_on"]))
    require("T0438" in closure.get("T0447", set()), "大文件缺少离线渲染前置")
    require({"T0429", "T0431"} <= set(tasks.get("T0421", {}).get("depends_on", [])),
            "T0421 必须显式依赖循环保护与接管")
    require("T0448" not in closure.get("T0449", set()), "原图制稿不依赖批量打包")
    require(scope <= closure["T0712"], "专项任务未接入最终联验")
    for stage, gates in GATES.items():
        require(gates <= scope and (stage == "M6" or gates <= closure["T0715"]), f"{stage} 验收任务断链")
    for case, (stage, ids) in cases.items():
        require(ids <= scope and ids <= set().union(*(closure[g] for g in GATES[stage])),
                f"{case} 首验未覆盖关联任务")
    require(freeze.get("contracts") == expected, "冻结决策、任务、场景或验收条件变化，须先核对授权与反例")
    validate_releases(tasks, freeze, cases)


def validate_releases(tasks, freeze, cases):
    releases = freeze.get("releases")
    require(isinstance(releases, dict) and set(releases) == set(list(GATES)[:len(releases)]),
            "阶段证据必须从 M1 连续登记")
    sample = freeze.get("sample_sha256")
    if tasks.get("T0443", {}).get("status") == "completed" or releases:
        require(isinstance(sample, str) and re.fullmatch("[0-9a-f]{64}", sample), "缺少冻结样本摘要")
    used = {}
    for stage, proof in releases.items():
        require(all(tasks[k]["status"] == "completed" for k in GATES[stage]), f"{stage} 联合验收任务未完成")
        require(isinstance(proof, dict) and proof.get("sample_sha256") == sample, f"{stage} 样本不一致")
        sha = proof.get("candidate")
        require(isinstance(sha, str) and re.fullmatch("[0-9a-f]{40}", sha), f"{stage} 缺少候选 SHA")
        required = {key for key, (first, _) in cases.items() if first == stage}
        if stage in {"M5", "M6"}:
            required = set(cases) | {"sequence"}
            require(sha == tasks[next(iter(GATES[stage]))]["commit"], f"{stage} 候选与验收提交不符")
        if stage == "M6":
            required |= {"web", "matrix"}
        refs = proof.get("evidence")
        require(isinstance(refs, dict) and set(refs) == required, f"{stage} 场景证据不完整")
        locations = [*refs.values(), proof.get("review")]
        require(all(filled(v) and re.fullmatch(r"\S+#[^#\s]+", v) for v in locations)
                and len(set(locations)) == len(locations), f"{stage} 需要逐场景证据定位和独立复核")
        for label, location in {**refs, "review": proof["review"]}.items():
            require(used.setdefault(location, (sha, label)) == (sha, label),
                    f"{stage} 不得跨候选或跨用途复用证据")
    for key, stage in (("T0715", "M5"), ("T0712", "M6")):
        require(tasks[key]["status"] != "completed" or stage in releases, f"{key} 缺少 {stage} 证据")
    if "M4" not in releases:
        tasks["T0715"]["waiting_on"].append("M4")


def load(root=ROOT):
    directory = root / DIRECTORY
    prd = (directory / "PRD.md").read_text(encoding="utf-8")
    plan = (directory / "PLAN.md").read_text(encoding="utf-8")
    data = json.loads((directory / "progress.json").read_text(encoding="utf-8"), object_pairs_hook=unique_pairs)
    require(isinstance(data, dict) and data.get("project") == "octo-rag", "账本项目不符")
    version, baseline = data.get("plan_version"), data.get("baseline")
    require(filled(version) and f"PRD v{version} ·" in prd and f"计划 v{version}）" in plan, "计划版本不一致")
    require(filled(baseline) and f"基线 {baseline} ·" in prd, "PRD 与账本基线不一致")
    goals = set(re.findall(r"^\| (G\d+) \|", prd, re.M))
    require(goals >= {f"G{i}" for i in range(1, 9)}, "PRD 缺少既定目标")
    tasks = parse_plan(plan)
    for number in "①②③④⑤⑥⑦⑧":
        require(f"| {number} |" in prd, f"PRD 缺少决策 {number}")
        mapping = re.search(rf"^\| {number} .+$", plan, re.M)
        ids = re.findall(r"T\d{4}", mapping[0]) if mapping else []
        require(ids and set(ids) <= tasks.keys(), f"决策 {number} 未映射到有效任务")
    require({g for t in tasks.values() for g in t["goals"]} == goals, "计划存在无效目标或未覆盖 PRD 目标")
    records = data.get("tasks")
    require(isinstance(records, dict), "缺少任务账本")
    require(tasks.keys() == records.keys(), f"计划与账本编号不一致 {sorted(tasks.keys() ^ records.keys())}")
    for key, task in tasks.items():
        validate_record(task, records[key])
        task.update(records[key])
        task["waiting_on"] = []
    if "G24" in goals or "v140" in data or "T0715" in tasks:
        validate_freeze(directory, plan, tasks, data.get("v140"))
    for task in tasks.values():
        waiting = task["waiting_on"]
        waiting.extend(dep for dep in task["depends_on"] if tasks[dep]["status"] != "completed")
        if waiting:
            require(task["status"] in ("pending", *PAUSED), f"{task['id']} 前置未完成 {waiting}")
        elif task["status"] == "pending":
            task["status"] = "ready"
    return tasks


def summary(tasks):
    counts = Counter(t["status"] for t in tasks.values())
    ordered = sorted(tasks.values(), key=lambda t: (t["priority"], t["phase"], t["id"]))
    active = [t["id"] for t in ordered if t["status"] in ACTIVE]
    ready = [t["id"] for t in ordered if t["status"] == "ready"]
    # Priority wins across work states. Within a priority, resume before starting.
    queue = [t["id"] for t in ordered if t["status"] in (*ACTIVE, "ready")]
    queue.sort(key=lambda k: (tasks[k]["priority"], tasks[k]["status"] == "ready"))
    return {
        "total": len(tasks), "completed": counts["completed"], "counts": dict(counts),
        "active": active, "ready": ready,
        "paused": [t["id"] for t in ordered if t["status"] in PAUSED],
        "queue": queue, "next": queue[0] if queue else None,
        "phases": {
            str(phase): dict(Counter(t["status"] for t in ordered if t["phase"] == phase))
            for phase in sorted({t["phase"] for t in ordered})
        },
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("status", "next", "show", "audit"), nargs="?", default="status")
    parser.add_argument("task", nargs="?")
    parser.add_argument("--json", action="store_true")
    args = parser.parse_args()
    if bool(args.task) != (args.action == "show"):
        parser.error("仅 show 需要一个任务编号")
    try:
        tasks = load()
        report = summary(tasks)
        if args.action == "show":
            require(args.task in tasks, f"未知任务 {args.task}")
            result = tasks[args.task]
        elif args.action == "next":
            result = [tasks[k] for k in report["queue"]]
        else:
            result = report
    except (OSError, ValueError) as error:
        print(f"路线图检查失败：{error}", file=sys.stderr)
        return 1
    if args.json or args.action == "show":
        print(json.dumps(result, ensure_ascii=False, indent=2))
    elif args.action == "next":
        for t in result:
            print(t["id"], t["status"], t["priority"], t["title"], t.get("next_action", t["acceptance"]))
        if not result:
            print("没有可接手任务，请检查 status 中的完成数及暂停项。")
    else:
        key = report["next"]
        suggestion = f"{key} {tasks[key]['title']}" if key else "无"
        print(f"结构检查通过，已验收 {report['completed']}/{report['total']}，建议接手 {suggestion}")
        print("  ".join(f"{key}={value}" for key, value in report["counts"].items()))
        if args.action == "status":
            for phase, counts in report["phases"].items():
                print(f"阶段 {phase}  已验收 {counts.get('completed', 0)}/{sum(counts.values())}")
        for key in report["active"] + report["paused"]:
            t = tasks[key]
            print(key, t["status"], t["title"], t.get("reason", ""), t.get("next_action", ""))
    return 0


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    sys.exit(main())
