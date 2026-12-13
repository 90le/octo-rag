#!/usr/bin/env python3
"""Diff-aware pre-commit / pre-PR verification runner with 4-layer reporting.

Usage (pure Python stdlib):
    python3 scripts/ai_verify.py
    python3 scripts/ai_verify.py --all
    python3 scripts/ai_verify.py --run-tests
    python3 scripts/ai_verify.py --json
"""
from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
import time
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(Path(__file__).resolve().parent))
import ai_context  # noqa: E402


def find_working_bash() -> str | None:
    """Locate a real bash (skipping Windows' unconfigured WSL bash.exe stub)."""
    candidates = []
    if os.name == "nt":
        for win_bash in (
            r"C:\Program Files\Git\bin\bash.exe",
            r"C:\Program Files\Git\usr\bin\bash.exe",
        ):
            if Path(win_bash).is_file():
                candidates.append(win_bash)
    which_bash = shutil.which("bash")
    if which_bash and which_bash not in candidates:
        candidates.append(which_bash)
    for cand in candidates:
        try:
            res = subprocess.run([cand, "-c", "exit 0"], capture_output=True, timeout=5)
            if res.returncode == 0:
                return cand
        except (OSError, subprocess.SubprocessError):
            continue
    return None


def detect_environment() -> dict:
    has_go = shutil.which("go") is not None
    has_cgo = any(shutil.which(cc) is not None for cc in ("gcc", "clang", "cc", "x86_64-w64-mingw32-gcc"))
    has_golangci = shutil.which("golangci-lint") is not None
    has_node = shutil.which("node") is not None
    has_npm = shutil.which("npm") is not None
    bash_path = find_working_bash()
    return {
        "os": os.name,
        "python": sys.executable,
        "go": has_go,
        "cgo": has_cgo,
        "golangci_lint": has_golangci,
        "node": has_node,
        "npm": has_npm,
        "bash": bash_path,
    }


def _run_step(name: str, cmd: list[str], cwd: Path = ROOT, extra_env: dict[str, str] | None = None) -> dict:
    t0 = time.monotonic()
    env = dict(os.environ, GIT_OPTIONAL_LOCKS="0")
    if extra_env:
        env.update(extra_env)
    res = subprocess.run(cmd, cwd=str(cwd), capture_output=True, text=True, encoding="utf-8", errors="replace", env=env)
    elapsed = round(time.monotonic() - t0, 2)
    output = (res.stdout + "\n" + res.stderr).strip()
    return {
        "name": name,
        "status": "PASS" if res.returncode == 0 else "FAIL",
        "elapsed_s": elapsed,
        "command": " ".join(cmd),
        "output": output[-1500:] if len(output) > 1500 else output,
    }


def gofmt_batches(paths: list[str], max_bytes: int = 60000):
    """Keep the quoted command below the Windows UTF-16 command line limit."""
    # Leave room for the executable path, flags and terminating NUL.
    batch = []
    size = 0
    for path in paths:
        quoted = subprocess.list2cmdline([path])
        length = len((" " + quoted).encode("utf-16-le", errors="surrogatepass"))
        if batch and size + length > max_bytes:
            yield batch
            batch = []
            size = 0
        batch.append(path)
        size += length
    if batch:
        yield batch


def check_go_format(paths: list[str]) -> list[dict]:
    results = []
    for batch in gofmt_batches(paths):
        result = _run_step("gofmt -l", ["gofmt", "-l", *batch])
        if result["status"] == "PASS" and result["output"]:
            result["status"] = "FAIL"
            result["output"] = "Unformatted Go files:\n" + result["output"]
        results.append(result)
    return results


def collect_checks(changed: list[str], env_info: dict, run_all: bool, run_tests: bool, base: str) -> tuple[list[dict], list[str]]:
    py = env_info["python"]
    results: list[dict] = []
    deferred: list[str] = []

    for args in ([], ["--cached"], [f"{base}...HEAD", "--"]):
        cmd = ["git", "diff", "--check", *args]
        results.append(_run_step(" ".join(cmd), cmd))
    results.append(_run_step("check_docs.py", [py, "scripts/check_docs.py"]))
    results.append(_run_step("test_check_docs.py", [py, "scripts/test_check_docs.py"]))
    results.append(_run_step("check_octo_identity.py", [py, "scripts/check_octo_identity.py"]))
    results.append(_run_step("test_octo_build_recipe.py", [py, "scripts/test_octo_build_recipe.py"]))
    if run_all or set(changed) & {"scripts/upstream_gap.py", "scripts/test_upstream_gap.py"}:
        results.append(_run_step("test_upstream_gap.py", [py, "scripts/test_upstream_gap.py"]))
    if os.environ.get("OCTO_AI_VERIFY_NO_RECURSE") != "1":
        results.append(
            _run_step(
                "test_ai_tools.py",
                [py, "scripts/test_ai_tools.py"],
                extra_env={"OCTO_AI_VERIFY_NO_RECURSE": "1"},
            )
        )

    if run_all or set(changed) & {"scripts/octo_finish.py", "scripts/test_octo_finish.py", "scripts/git-hooks/post-merge"}:
        results.append(_run_step("test_octo_finish.py", [py, "scripts/test_octo_finish.py"]))

    if run_all or any(p.startswith("deploy/octo/") for p in changed):
        results.append(
            _run_step(
                "deploy/octo unit tests",
                [py, "-B", "-m", "unittest", "-v", "test_embedding_adapter", "test_sandbox_limit"],
                cwd=ROOT / "deploy/octo",
            )
        )
        if (ROOT / "deploy/octo/test-release-clean.sh").is_file():
            if env_info["bash"] and os.name != "nt":
                results.append(
                    _run_step(
                        "deploy/octo test-release-clean.sh",
                        [env_info["bash"], "test-release-clean.sh"],
                        cwd=ROOT / "deploy/octo",
                    )
                )
            else:
                deferred.append("deploy/octo/test-release-clean.sh (Linux GNU coreutils test; covered by CI Octo compose config)")

    changed_sh = [p for p in changed if p.endswith(".sh") or p.startswith("scripts/git-hooks/")]
    if env_info["bash"]:
        bash = env_info["bash"]
        targets = (
            sorted(str(p.relative_to(ROOT)) for p in (ROOT / "scripts/git-hooks").iterdir() if p.is_file())
            if run_all
            else [p for p in changed_sh if (ROOT / p).is_file()]
        )
        # Bash parses only the first script operand. Remaining names become $1, $2, ...
        for path in targets:
            results.append(_run_step(f"bash -n {path}", [bash, "-n", path]))
        if run_all or any(p.startswith("scripts/git-hooks/") for p in changed):
            results.append(_run_step("test-git-hooks.sh", [bash, "scripts/test-git-hooks.sh"]))
    elif changed_sh or run_all:
        deferred.append("Shell syntax & git-hook tests (no usable bash on PATH; covered by CI Docs check)")

    changed_go = [p for p in changed if p.endswith(".go") and (ROOT / p).is_file()]
    if changed_go:
        if env_info["go"]:
            results.extend(check_go_format(changed_go))
        else:
            deferred.append("Go formatting / vet / build (go toolchain unavailable locally)")

        if env_info["golangci_lint"]:
            if env_info["cgo"]:
                results.append(
                    _run_step("golangci-lint", ["golangci-lint", "run", f"--new-from-merge-base={base}", "./..."])
                )
            else:
                results.append(
                    _run_step(
                        "golangci-lint (lll fast-only)",
                        ["golangci-lint", "run", "--fast-only", "--enable-only=lll", f"--new-from-merge-base={base}", "./..."],
                    )
                )
                deferred.append("Type-checked Go linters (no C compiler/CGO locally; covered by CI Go Lint)")
        else:
            deferred.append("golangci-lint (not installed locally; covered by CI Go Lint)")

    if run_tests:
        if any(p.startswith("client/") for p in changed) or run_all:
            if env_info["go"]:
                results.append(_run_step("client go vet", ["go", "vet", "./..."], cwd=ROOT / "client"))
                results.append(_run_step("client go test", ["go", "test", "-count=1", "./..."], cwd=ROOT / "client"))
        if any(p.startswith("cli/") for p in changed) or run_all:
            if env_info["go"]:
                results.append(_run_step("cli go vet", ["go", "vet", "./..."], cwd=ROOT / "cli"))
                results.append(_run_step("cli go test", ["go", "test", "-count=1", "./..."], cwd=ROOT / "cli"))
        if any(p.startswith("frontend/") for p in changed) or run_all:
            if env_info["npm"]:
                results.append(_run_step("frontend check-i18n", ["npm", "run", "check-i18n"], cwd=ROOT / "frontend"))
                results.append(_run_step("frontend test", ["npm", "test"], cwd=ROOT / "frontend"))
                deferred.append("frontend type-check / build (run in CI Frontend to avoid local OOM)")

    impact = ai_context.collect_impact(changed)
    if any(p.endswith(".go") and not p.startswith(("cli/", "client/", "docreader/")) for p in changed) and not env_info["cgo"]:
        deferred.append("Go server build & tests (requires CGO / C compiler; covered by CI App)")
    for wf in impact["triggered_workflows"]:
        if wf["file"] not in ("docs-check.yml", "octo-identity.yml"):
            deferred.append(f"CI workflow: {wf['name']} ({wf['file']})")

    return results, deferred


def main() -> int:
    parser = argparse.ArgumentParser(description="Diff-aware local verifier and 4-layer report generator.")
    parser.add_argument("--all", action="store_true", help="Run all offline checks regardless of git diff")
    parser.add_argument("--run-tests", action="store_true", help="Also run Go (client/cli) and frontend unit tests if tools exist")
    parser.add_argument("--base", default="origin/main", help="Merge base ref for diff/lint (default: origin/main)")
    parser.add_argument("--json", action="store_true", help="Emit JSON report")
    args = parser.parse_args()

    env_info = detect_environment()
    changed = ai_context.detect_changed_paths(args.base)
    results, deferred = collect_checks(changed, env_info, args.all, args.run_tests, args.base)
    failed = [r for r in results if r["status"] == "FAIL"]

    report = {
        "ok": len(failed) == 0,
        "environment": {
            "cgo_available": env_info["cgo"],
            "go": env_info["go"],
            "golangci_lint": env_info["golangci_lint"],
            "bash": bool(env_info["bash"]),
            "npm": env_info["npm"],
        },
        "changed_count": len(changed),
        "checks": results,
        "deferred_to_ci": deferred,
        "four_layer_summary": {
            "source_checks": f"{len(results) - len(failed)}/{len(results)} local checks passed",
            "automated_tests": "executed locally where toolchain allows; remaining suites deferred to CI",
            "isolated_acceptance": "not run locally",
            "production_acceptance": "not run",
        },
    }

    if args.json:
        print(json.dumps(report, ensure_ascii=False, indent=2))
    else:
        print(f"Environment: go={env_info['go']} cgo={env_info['cgo']} golangci={env_info['golangci_lint']} bash={bool(env_info['bash'])} npm={env_info['npm']}")
        print(f"Changed paths: {len(changed)}")
        for r in results:
            print(f"  [{r['status']:4s}] {r['name']} ({r['elapsed_s']}s)")
            if r["status"] == "FAIL" and r["output"]:
                for line in r["output"].splitlines()[:12]:
                    print(f"         {line}")
        if deferred:
            print("Deferred to CI / environment:")
            for item in deferred:
                print(f"  - {item}")
        print(
            "4-layer summary: "
            f"源码/静态={report['four_layer_summary']['source_checks']} | "
            f"隔离验收={report['four_layer_summary']['isolated_acceptance']} | "
            f"真实环境={report['four_layer_summary']['production_acceptance']}"
        )
    return 1 if failed else 0


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    sys.exit(main())
