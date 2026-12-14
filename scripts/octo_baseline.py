#!/usr/bin/env python3
"""T0003: offline, untimed engineering inventory and two fixed Git replays."""
from __future__ import annotations

import argparse
import json
import re
import tomllib

if __package__:
    from . import ai_context, upstream_touch
else:
    import ai_context
    import upstream_touch

BASELINE = "732eec22320ed3e7cd4f3fed99af4a1dd57c89a3"
IM_PR = "2912f0519d27cfa89204cb011a74970eda676402"
GALLERY_PR = "91641e3adc5a1043c3d1e3cf4233e6a2ac9495b7"
GALLERY_SOURCE = "7c6be8bdf21e2e5ce85d828fe5bf765d64d75f25"
GALLERY_BEFORE_PORT = "65879f3e52fe31e74287367bd82f9faee95d062e"
BUILD_FILES = ("docker/Dockerfile.app", "frontend/Dockerfile", "docker/Dockerfile.docreader")
GO_FILES = ("go.mod", "cli/go.mod", "client/go.mod")
CONTEXT = ("AGENTS.md", "docs/product/architecture.md", "docs/workflow/development.md",
           ".agents/skills/octo-dev/SKILL.md")
git = upstream_touch.git


def tracked_sizes(tree):
    """Count each tracked blob path once, including shared content and symlinks."""
    sizes = {}
    for entry in tree.rstrip("\0").split("\0"):
        header, path = entry.split("\t", 1)
        _, kind, _, size = header.split()
        if kind == "blob":
            sizes[path] = int(size)
    return sizes


def go_requirements(text):
    direct = indirect = 0
    block = False
    for line in text.splitlines():
        code, _, comment = line.partition("//")
        code = code.strip()
        if code == "require (":
            block = True
        elif code == ")":
            block = False
        elif code and (block or code.startswith("require ")):
            if comment.strip().startswith("indirect"):
                indirect += 1
            else:
                direct += 1
    return {"direct": direct, "indirect": indirect}


def workflow_steps(text):
    """Count declared entries in job steps, without expanding matrices or scripts."""
    indent, total = None, 0
    for line in text.splitlines():
        body = line.lstrip()
        if not body or body.startswith("#"):
            continue
        depth = len(line) - len(body)
        if body == "steps:":
            indent = depth
        elif indent is not None and depth <= indent:
            indent = None
        elif indent is not None and depth == indent + 2 and body.startswith("- "):
            total += 1
    return total


def pr_checks(workflows, paths):
    checks = {}
    for path, text in workflows.items():
        name = path.split("/")[-1]
        if name in ai_context.UPSTREAM_ONLY_WORKFLOWS:
            continue
        info = ai_context.parse_workflow_pr_trigger(text)
        if info and ai_context._matches_pr_paths(paths, info["paths"], info["paths_ignore"]):
            checks[name] = workflow_steps(text)
    return checks


def sample(pr, local, tip, context, sizes, workflows, actions):
    # Both samples are single patches. The direct parent of the development
    # patch is also its merge base with main at the time of the sync.
    names = [pr + "^1", local, tip, tip + "^1"]
    refs = upstream_touch.resolve_commits(names)
    base, target, change = refs[tip + "^1"], refs[local], refs[tip]
    pair = (base, change)
    tree = git("rev-parse", target + "^{tree}").strip()
    outcome = upstream_touch.preview([pair], target, tree)[pair]
    if outcome["status"] == "unknown":
        raise ValueError("三方预演不可用，请检查 Git 版本和本地历史对象")
    paths = git("diff", "--no-renames", "--name-only", "-z", refs[pr + "^1"], pr, "--").rstrip("\0").split("\0")
    guides = {path: sizes[path] for path in (*CONTEXT, *context)}
    return {
        "merge": pr, "paths": len(paths), "checks": pr_checks(workflows, paths),
        "guide_bytes": guides, "review_steps": actions,
        "replay": {"base": base, "local": target, "source": change, **outcome},
    }


def collect(ref):
    sha = upstream_touch.resolve_commits([ref])[ref]
    sizes = tracked_sizes(git("ls-tree", "-r", "-l", "-z", sha))

    def read(path):
        return git("cat-file", "blob", sha + ":" + path)

    modules = {path: go_requirements(read(path)) for path in GO_FILES}
    frontend = json.loads(read("frontend/package.json"))
    modules["frontend"] = {key: len(frontend[key]) for key in ("dependencies", "devDependencies")}
    modules["docreader"] = {"dependencies": len(tomllib.loads(read("docreader/pyproject.toml"))["project"]["dependencies"])}
    builds = {}
    for path in BUILD_FILES:
        recipe = read(path)
        builds[path] = {step: len(re.findall(rf"^{step}\s+", recipe, re.M | re.I)) for step in ("FROM", "RUN")}
    workflows = {path: read(path) for path in sizes if re.fullmatch(r"\.github/workflows/[^/]+\.ya?ml", path)}
    dev = sample(IM_PR, IM_PR + "^2^2", IM_PR + "^2^1",
                 ("internal/im/octo/AGENTS.md", "docs/product/im-sandbox.md", ".agents/skills/octo-debug/SKILL.md"),
                 sizes, workflows, ["确认范围", "分支开发", "同步文档", "PR 与 CI", "交接"])
    port = sample(GALLERY_PR, GALLERY_BEFORE_PORT, GALLERY_SOURCE,
                  ("frontend/AGENTS.md", "docs/workflow/upstream.md", ".agents/skills/octo-upstream-port/SKILL.md"),
                  sizes, workflows, ["核对对象", "评估差异", "移植", "冲突取舍", "验证", "记录"])
    return {"snapshot": sha, "files": len(sizes), "bytes": sum(sizes.values()),
            "dependencies": modules, "builds": builds, "workflows": len(workflows),
            "samples": {"#568": dev, "#540": port}}


def markdown(data):
    deps = data["dependencies"]
    go = "、".join(f"{deps[p]['direct']}/{deps[p]['indirect']}" for p in GO_FILES)
    images = "、".join(f"{b['FROM']}/{b['RUN']}" for b in data["builds"].values())
    lines = [
        "### T0003 · 工程与开发基线",
        "",
        f"固定 `{data['snapshot']}`，Git 跟踪 {data['files']:,} 个文件，共 {data['bytes']:,} 字节（按路径累计未压缩对象，不含 Git 历史和本地缓存）。",
        f"根模块、CLI、客户端的 Go 直接/间接依赖声明分别为 {go}。前端运行/开发依赖 {deps['frontend']['dependencies']}/{deps['frontend']['devDependencies']}，解析服务直接依赖 {deps['docreader']['dependencies']}。不跨模块去重，不计系统包。",
        "",
        f"后端、前端、解析器 Dockerfile 分别声明 {images} 个构建阶段/RUN 指令。仓库有 {data['workflows']} 份工作流。用快照中的 PR 路径规则估算检查范围，仅计 jobs 下 steps 的声明，不展开矩阵、缓存或执行条件。",
        "",
        "| 样本 | PR 路径数 | 规范人工环节 | 参考文档原始字节 | 预计工作流/步骤 | 三方预演冲突路径数 |",
        "|---|---:|---|---:|---:|---:|",
    ]
    for pr, case in data["samples"].items():
        checks = case["checks"]
        lines.append(f"| {pr} | {case['paths']} | {'、'.join(case['review_steps'])} | "
                     f"{sum(case['guide_bytes'].values()):,} | {len(checks)}/{sum(checks.values())} | "
                     f"{len(case['replay']['conflicts'])} |")
    lines.extend([
        "",
        "开发样本 #568 复演 IM 原件重发分支同步。移植样本 #540 复演图片库源补丁进入移植前分支。人工环节按开发与移植指南列举，未计实际点击或解决冲突次数。参考文档各取固定七份，不折算为模型用量。",
        "",
        "使用 Python 3.11+ 运行 `python scripts/octo_baseline.py --json` 查看完整提交、文档、检查及冲突路径。需要完整项目历史及本地上游源对象。缺失时停止，不联网补取。未构建镜像或执行性能测试。",
    ])
    return "\n".join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--ref", default=BASELINE, help="inventory snapshot; replay pairs stay fixed")
    parser.add_argument("--json", action="store_true")
    args = parser.parse_args()
    try:
        data = collect(args.ref)
    except (OSError, ValueError, KeyError) as exc:
        parser.error(f"无法建立基线，请核查清单、Git 版本和历史对象。{exc}")
    print(json.dumps(data, ensure_ascii=False, indent=2) if args.json else markdown(data))


if __name__ == "__main__":
    main()
