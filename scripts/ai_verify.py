#!/usr/bin/env python3
"""Diff-aware pre-commit / pre-PR verification runner with 4-layer reporting."""
from __future__ import annotations

import argparse, difflib, json, os, re, shutil, subprocess, sys, time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(Path(__file__).resolve().parent))
import ai_context  # noqa: E402

def find_working_bash() -> str | None:
    cands = [p for p in (r"C:\Program Files\Git\bin\bash.exe", r"C:\Program Files\Git\usr\bin\bash.exe") if os.name == "nt" and Path(p).is_file()]
    if (wb := shutil.which("bash")) and wb not in cands: cands.append(wb)
    for c in cands:
        try:
            if subprocess.run([c, "-c", "exit 0"], capture_output=True, timeout=5).returncode == 0: return c
        except (OSError, subprocess.SubprocessError): continue
    return None

def detect_environment() -> dict:
    return {"os": os.name, "python": sys.executable, "go": shutil.which("go") is not None, "gofumpt": shutil.which("gofumpt") is not None,
            "cgo": any(shutil.which(cc) is not None for cc in ("gcc", "clang", "cc", "x86_64-w64-mingw32-gcc")),
            "golangci_lint": shutil.which("golangci-lint") is not None, "node": shutil.which("node") is not None, "npm": shutil.which("npm") is not None, "bash": find_working_bash()}

def _run_step(name: str, cmd: list[str], cwd: Path = ROOT, extra_env: dict[str, str] | None = None) -> dict:
    t0, env = time.monotonic(), dict(os.environ, GIT_OPTIONAL_LOCKS="0")
    if extra_env: env.update(extra_env)
    res = subprocess.run(cmd, cwd=str(cwd), capture_output=True, text=True, encoding="utf-8", errors="replace", env=env)
    out = (res.stdout + "\n" + res.stderr).strip()
    return {"name": name, "status": "PASS" if res.returncode == 0 else "FAIL", "elapsed_s": round(time.monotonic() - t0, 2),
            "command": " ".join(cmd), "output": out[-1500:] if len(out) > 1500 else out}

def gofmt_batches(paths: list[str], max_bytes: int = 60000):
    batch, size = [], 0
    for path in paths:
        length = len((" " + subprocess.list2cmdline([path])).encode("utf-16-le", errors="surrogatepass"))
        if batch and size + length > max_bytes: yield batch; batch, size = [], 0
        batch.append(path); size += length
    if batch: yield batch

def check_go_format(paths: list[str]) -> list[dict]:
    results = []
    for batch in gofmt_batches(paths):
        r = _run_step("gofmt -l", ["gofmt", "-l", "--", *batch])
        if r["status"] == "PASS" and r["output"]: r["status"], r["output"] = "FAIL", "Unformatted Go files:\n" + r["output"]
        results.append(r)
    return results

def _format_output(*cmd: str) -> bytes:
    return subprocess.run(cmd, cwd=ROOT, env=dict(os.environ, GIT_OPTIONAL_LOCKS="0"), capture_output=True, check=True).stdout

def _go_changed_lines(base: str) -> dict[str, list[range] | None]:
    changes, diff = {}, _format_output("git", "diff", "--merge-base", base, "--find-renames", "--raw", "-z", "--no-ext-diff", "--no-textconv", "--no-color", "-U0", "--inter-hunk-context=0", "--", "*.go")
    if diff:
        raw, _, body = diff.partition(b"\0\0"); names = iter(raw.decode("utf-8").split("\0"))
        for patch in re.split(rb"^diff --git ", body, flags=re.MULTILINE)[1:]:
            status, path = next(names).split()[-1][0], next(names)
            if status in ("R", "C"): path = next(names)
            changes[path] = None if status == "A" else [range(int(n), int(n) + int(sz or 1)) for n, sz in re.findall(rb"^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@", patch, re.MULTILINE) if sz != b"0"]
        if next(names, None) is not None: raise ValueError("Unexpected git diff --raw output")
    changes.update((p, None) for p in _format_output("git", "ls-files", "--others", "--exclude-standard", "-z", "--", "*.go").decode("utf-8").split("\0") if p)
    return changes

def _gofumpt_candidates(paths: list[str]):
    for batch in gofmt_batches([p for p in paths if "\n" not in p and "\r" not in p]):
        listed = {Path(p).as_posix() for p in _format_output("gofumpt", "-l", "--", *batch).decode("utf-8").split("\n") if p}
        if listed.difference(batch): raise ValueError("Unexpected gofumpt -l output")
        yield from (p for p in batch if p in listed)
    yield from (p for p in paths if "\n" in p or "\r" in p)

def _gofumpt_violation(path: str, edits: list[range] | None) -> int | None:
    src, fmt = (ROOT / path).read_bytes().splitlines(), _format_output("gofumpt", "--", path).splitlines()
    if src == fmt: return None
    if edits is None:
        return next((n for n, (a, b) in enumerate(zip(src, fmt), 1) if a != b), max(1, min(len(src), len(fmt))))
    for tag, start, end, _, _ in difflib.SequenceMatcher(None, src, fmt, autojunk=False).get_opcodes():
        if tag == "equal": continue
        first = max(1, start) if tag == "insert" else start + 1
        for lines in edits:
            if (ov := max(first, lines.start)) in lines and ov <= max(first, end): return ov
    return None

def check_gofumpt(paths: list[str], base: str) -> dict:
    t0, problems = time.monotonic(), []
    try:
        cands = list(_gofumpt_candidates(paths))
        changes = _go_changed_lines(base) if cands else {}
        for p in cands:
            if p in changes and changes[p] != [] and (ln := _gofumpt_violation(p, changes[p])) is not None:
                problems.append(f"{p}:{ln}: run gofumpt -d to inspect formatting")
    except subprocess.CalledProcessError as exc: problems.append(f"{exc.cmd[0]} exited {exc.returncode}: {exc.stderr.decode('utf-8', 'replace').strip()}")
    except (OSError, ValueError, StopIteration) as exc: problems.append(f"Cannot check gofumpt changes: {exc}")
    return {"name": "gofumpt (changed lines)", "status": "FAIL" if problems else "PASS", "elapsed_s": round(time.monotonic() - t0, 2),
            "command": "gofumpt -l (batched) + gofumpt (read only)", "output": "\n".join(problems)[:1500]}

def collect_checks(changed: list[str], env_info: dict, run_all: bool, run_tests: bool, base: str) -> tuple[list[dict], list[str]]:
    py, results, deferred = env_info["python"], [], []
    for args in ([], ["--cached"], [f"{base}...HEAD", "--"]): results.append(_run_step(" ".join(["git", "diff", "--check", *args]), ["git", "diff", "--check", *args]))
    results.extend([_run_step("check_docs.py", [py, "scripts/check_docs.py"]), _run_step("test_check_docs.py", [py, "scripts/test_check_docs.py"]),
                    _run_step("octo_brand.py", [py, "scripts/octo_brand.py", "--base", base])])
    if run_all or set(changed) & {"scripts/octo_brand.py", "scripts/test_octo_brand.py", "scripts/git-hooks/common.sh"}: results.append(_run_step("test_octo_brand.py", [py, "scripts/test_octo_brand.py"]))
    results.extend([_run_step("check_octo_identity.py", [py, "scripts/check_octo_identity.py"]), _run_step("test_octo_build_recipe.py", [py, "scripts/test_octo_build_recipe.py"]),
                    _run_step("check_semantic_ratchet.py", [py, "scripts/check_semantic_ratchet.py"]), _run_step("test_semantic_ratchet.py", [py, "-m", "unittest", "scripts/test_semantic_ratchet.py"])])
    if os.environ.get("OCTO_AI_VERIFY_NO_RECURSE") != "1": results.append(_run_step("test_ai_tools.py", [py, "scripts/test_ai_tools.py"], extra_env={"OCTO_AI_VERIFY_NO_RECURSE": "1"}))
    if run_all or set(changed) & {"scripts/octo_finish.py", "scripts/test_octo_finish.py", "scripts/git-hooks/post-merge"}: results.append(_run_step("test_octo_finish.py", [py, "scripts/test_octo_finish.py"]))
    if run_all or any(p.startswith("deploy/octo/") for p in changed):
        results.append(_run_step("deploy/octo unit tests", [py, "-B", "-m", "unittest", "-v", "test_embedding_adapter", "test_sandbox_limit"], cwd=ROOT / "deploy/octo"))
        if (ROOT / "deploy/octo/test-release-clean.sh").is_file():
            if env_info["bash"] and os.name != "nt": results.append(_run_step("deploy/octo test-release-clean.sh", [env_info["bash"], "test-release-clean.sh"], cwd=ROOT / "deploy/octo"))
            else: deferred.append("deploy/octo/test-release-clean.sh (Linux GNU coreutils test; covered by CI Octo compose config)")
    changed_sh = [p for p in changed if p.endswith(".sh") or p.startswith("scripts/git-hooks/")]
    if env_info["bash"]:
        bash = env_info["bash"]
        for path in (sorted(str(p.relative_to(ROOT)) for p in (ROOT / "scripts/git-hooks").iterdir() if p.is_file()) if run_all else [p for p in changed_sh if (ROOT / p).is_file()]):
            results.append(_run_step(f"bash -n {path}", [bash, "-n", path]))
        if run_all or any(p.startswith("scripts/git-hooks/") for p in changed): results.append(_run_step("test-git-hooks.sh", [bash, "scripts/test-git-hooks.sh"]))
    elif changed_sh or run_all: deferred.append("Shell syntax & git-hook tests (no usable bash on PATH; covered by CI Docs check)")
    if changed_go := [p for p in changed if p.endswith(".go") and (ROOT / p).is_file()]:
        if env_info["go"]: results.extend(check_go_format(changed_go))
        else: deferred.append("Go formatting / vet / build (go toolchain unavailable locally)")
        if env_info["gofumpt"]: results.append(check_gofumpt(changed_go, base))
        else: deferred.append("gofumpt (not installed locally; covered by CI Go Lint)")
        if env_info["golangci_lint"]:
            if env_info["cgo"]: results.append(_run_step("golangci-lint", ["golangci-lint", "run", f"--new-from-merge-base={base}", "./..."]))
            else: results.append(_run_step("golangci-lint (lll fast-only)", ["golangci-lint", "run", "--fast-only", "--enable-only=lll", f"--new-from-merge-base={base}", "./..."])); deferred.append("Type-checked Go linters (no C compiler/CGO locally; covered by CI Go Lint)")
        else: deferred.append("golangci-lint (not installed locally; covered by CI Go Lint)")
    if run_tests:
        if (any(p.startswith("client/") for p in changed) or run_all) and env_info["go"]:
            results.extend([_run_step("client go vet", ["go", "vet", "./..."], cwd=ROOT / "client"), _run_step("client go test", ["go", "test", "-count=1", "./..."], cwd=ROOT / "client")])
        if (any(p.startswith("cli/") for p in changed) or run_all) and env_info["go"]:
            results.extend([_run_step("cli go vet", ["go", "vet", "./..."], cwd=ROOT / "cli"), _run_step("cli go test", ["go", "test", "-count=1", "./..."], cwd=ROOT / "cli")])
        if (any(p.startswith("frontend/") for p in changed) or run_all) and env_info["npm"]:
            results.extend([_run_step("frontend check-i18n", ["npm", "run", "check-i18n"], cwd=ROOT / "frontend"), _run_step("frontend test", ["npm", "test"], cwd=ROOT / "frontend")])
            deferred.append("frontend type-check / build (run in CI Frontend to avoid local OOM)")
    if any(p.endswith(".go") and not p.startswith(("cli/", "client/", "docreader/")) for p in changed) and not env_info["cgo"]: deferred.append("Go server build & tests (requires CGO / C compiler; covered by CI App)")
    for wf in ai_context.collect_impact(changed)["triggered_workflows"]:
        if wf["file"] not in ("docs-check.yml", "octo-identity.yml"): deferred.append(f"CI workflow: {wf['name']} ({wf['file']})")
    return results, deferred

def main() -> int:
    p = argparse.ArgumentParser(description="Diff-aware local verifier and 4-layer report generator.")
    p.add_argument("--all", action="store_true"); p.add_argument("--run-tests", action="store_true"); p.add_argument("--base", default="origin/main"); p.add_argument("--json", action="store_true")
    args = p.parse_args()
    env_info, changed = detect_environment(), ai_context.detect_changed_paths(args.base)
    results, deferred = collect_checks(changed, env_info, args.all, args.run_tests, args.base)
    failed = [r for r in results if r["status"] == "FAIL"]
    report = {"ok": not failed, "environment": {"cgo_available": env_info["cgo"], "go": env_info["go"], "gofumpt": env_info["gofumpt"], "golangci_lint": env_info["golangci_lint"], "bash": bool(env_info["bash"]), "npm": env_info["npm"]},
              "changed_count": len(changed), "checks": results, "deferred_to_ci": deferred,
              "four_layer_summary": {"source_checks": f"{len(results) - len(failed)}/{len(results)} local checks passed", "automated_tests": "executed locally where toolchain allows; remaining suites deferred to CI", "isolated_acceptance": "not run locally", "production_acceptance": "not run"}}
    if args.json: print(json.dumps(report, ensure_ascii=False, indent=2))
    else:
        print(f"Environment: go={env_info['go']} cgo={env_info['cgo']} gofumpt={env_info['gofumpt']} golangci={env_info['golangci_lint']} bash={bool(env_info['bash'])} npm={env_info['npm']}\nChanged paths: {len(changed)}")
        for r in results:
            print(f"  [{r['status']:4s}] {r['name']} ({r['elapsed_s']}s)")
            if r["status"] == "FAIL" and r["output"]:
                for line in r["output"].splitlines()[:12]: print(f"         {line}")
        if deferred: print("Deferred to CI / environment:\n" + "\n".join(f"  - {i}" for i in deferred))
        print(f"4-layer summary: 源码/静态={report['four_layer_summary']['source_checks']} | 隔离验收=not run locally | 真实环境=not run")
    return 1 if failed else 0

if __name__ == "__main__": sys.stdout.reconfigure(encoding="utf-8"); sys.exit(main())
