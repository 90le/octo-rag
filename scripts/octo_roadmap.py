#!/usr/bin/env python3
"""Read the Octo RAG roadmap without modifying Git, the ledger, or a remote."""
from __future__ import annotations

import argparse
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
    for task in tasks.values():
        waiting = [dep for dep in task["depends_on"] if tasks[dep]["status"] != "completed"]
        task["waiting_on"] = waiting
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
