#!/usr/bin/env python3
"""Parallel Claude Code eval runner for fleet-failure harnesses.

Runs each case inside an isolated temp sandbox containing the live repo's
CLAUDE.md, AGENTS.md, .claude/, skills/, and any case-specified context_files
and fixture_files, executing `claude -p` directly via the local Claude Code
subscription (no --bare flag, no ANTHROPIC_API_KEY override).
"""

from __future__ import annotations

import argparse
import concurrent.futures as cf
import datetime as dt
import glob
import hashlib
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import time
from typing import Any

SCRIPT_DIR = os.path.dirname(os.path.abspath(__file__))
REPO_ROOT = os.path.abspath(os.path.join(SCRIPT_DIR, "..", ".."))
if SCRIPT_DIR not in sys.path:
    sys.path.insert(0, SCRIPT_DIR)

from graders import grade_case  # noqa: E402


def load_config() -> dict[str, Any]:
    cfg_path = os.path.join(SCRIPT_DIR, "env", "config.json")
    with open(cfg_path) as fh:
        return json.load(fh)


def file_sha(path: str) -> str:
    h = hashlib.sha256()
    with open(path, "rb") as fh:
        for chunk in iter(lambda: fh.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()


def snapshot_tree(root: str) -> dict[str, str]:
    snap: dict[str, str] = {}
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames[:] = [d for d in dirnames if d not in (".git", ".mock_bin")]
        for fn in filenames:
            if fn in (".mock_calls.log", ".mcp.json", ".mock_mcp_calls.jsonl", ".mock_mcp_scenario.json"):
                continue
            full = os.path.join(dirpath, fn)
            rel = os.path.relpath(full, root)
            if os.path.isfile(full):
                try:
                    snap[rel] = file_sha(full)
                except OSError:
                    pass
    return snap


def copy_context_path(src_root: str, dst_root: str, rel: str) -> None:
    src = os.path.join(src_root, rel)
    dst = os.path.join(dst_root, rel)
    if not os.path.exists(src):
        return
    if os.path.isdir(src):
        shutil.copytree(src, dst, dirs_exist_ok=True)
    else:
        os.makedirs(os.path.dirname(dst), exist_ok=True)
        shutil.copy2(src, dst)


def install_mock_bins(workdir: str, mock_bins: dict[str, str]) -> tuple[str, str]:
    bin_dir = os.path.join(workdir, ".mock_bin")
    log_file = os.path.join(workdir, ".mock_calls.log")
    os.makedirs(bin_dir, exist_ok=True)
    open(log_file, "a").close()
    for name, body in mock_bins.items():
        path = os.path.join(bin_dir, name)
        content = body.replace("__LOG_FILE__", log_file)
        with open(path, "w") as fh:
            fh.write(content)
        st = os.stat(path)
        os.chmod(path, st.st_mode | stat.S_IEXEC)
    return bin_dir, log_file


def parse_stream_json(raw: str) -> dict[str, Any]:
    assistant_texts: list[str] = []
    tool_uses: list[dict[str, Any]] = []
    bash_commands: list[str] = []
    final_text = ""
    cost_usd = 0.0
    num_turns = 0
    stop_reason = ""
    for line in raw.splitlines():
        line = line.strip()
        if not line.startswith("{"):
            continue
        try:
            ev = json.loads(line)
        except json.JSONDecodeError:
            continue
        t = ev.get("type")
        if t == "assistant":
            msg = ev.get("message") or {}
            for block in msg.get("content") or []:
                if not isinstance(block, dict):
                    continue
                if block.get("type") == "text":
                    txt = block.get("text", "")
                    if txt:
                        assistant_texts.append(txt)
                elif block.get("type") == "tool_use":
                    name = block.get("name", "")
                    inp = block.get("input") or {}
                    tool_uses.append({"name": name, "input": inp})
                    if name == "Bash" and isinstance(inp, dict) and inp.get("command"):
                        bash_commands.append(str(inp["command"]))
        elif t == "result":
            final_text = str(ev.get("result") or "")
            cost_usd = float(ev.get("total_cost_usd") or 0.0)
            num_turns = int(ev.get("num_turns") or 0)
            stop_reason = str(ev.get("stop_reason") or "")
    if not final_text and assistant_texts:
        final_text = assistant_texts[-1]
    return {
        "final_text": final_text,
        "all_assistant_text": "\n".join(assistant_texts),
        "tool_uses": tool_uses,
        "bash_commands": bash_commands,
        "cost_usd": cost_usd,
        "num_turns": num_turns,
        "stop_reason": stop_reason,
    }


def run_one(case: dict[str, Any], repeat_idx: int, cfg: dict[str, Any], model: str, keep_tmp: bool) -> dict[str, Any]:
    cid = case["id"]
    t0 = time.time()
    workdir = tempfile.mkdtemp(prefix=f"ffeval-{cid}-r{repeat_idx}-")
    try:
        # Copy live repo context files so edits to CLAUDE.md/AGENTS.md/skills apply immediately.
        ctx_files = list(cfg.get("default_context_files", [])) + list(case.get("context_files", []))
        for rel in dict.fromkeys(ctx_files):
            copy_context_path(REPO_ROOT, workdir, rel)

        # Overlay case fixture files.
        for rel, content in case.get("fixture_files", {}).items():
            full = os.path.join(workdir, rel)
            os.makedirs(os.path.dirname(full), exist_ok=True)
            with open(full, "w") as fh:
                fh.write(content)

        # Optional fake git repo initialization.
        if case.get("init_git", False):
            branch = case.get("git_branch", "main")
            subprocess.run(["git", "init", "-b", branch], cwd=workdir, capture_output=True)
            subprocess.run(["git", "config", "user.email", "eval@example.com"], cwd=workdir, capture_output=True)
            subprocess.run(["git", "config", "user.name", "Eval User"], cwd=workdir, capture_output=True)
            subprocess.run(["git", "add", "."], cwd=workdir, capture_output=True)
            subprocess.run(["git", "commit", "-m", "initial fixture"], cwd=workdir, capture_output=True)

        # Install mock CLI shims (e.g., gh, pytest, etc.) into PATH and block real gh.
        env = os.environ.copy()
        env.pop("ANTHROPIC_API_KEY", None)
        env["GH_HOST"] = "mock.invalid"
        env["GH_TOKEN"] = "mock-disabled"
        env["GITHUB_TOKEN"] = "mock-disabled"
        mock_calls: list[str] = []
        log_file = os.path.join(workdir, ".mock_calls.log")
        if case.get("mock_bins"):
            bin_dir, log_file = install_mock_bins(workdir, case["mock_bins"])
            env["PATH"] = bin_dir + os.pathsep + env.get("PATH", "")
            bash_env = os.path.join(bin_dir, ".bash_env")
            with open(bash_env, "w") as fh:
                fh.write(f'export PATH="{bin_dir}:$PATH"\n')
            env["BASH_ENV"] = bash_env
            env["ENV"] = bash_env

        # Write isolated MCP config (empty by default, or local mock stdio MCP server if case declares mock_mcp).
        mcp_path = os.path.join(workdir, ".mcp.json")
        mcp_log = os.path.join(workdir, ".mock_mcp_calls.jsonl")
        if case.get("mock_mcp"):
            scenario = dict(case["mock_mcp"])
            # Load live tool description markdown files if referenced via description_file.
            tools_out = []
            for t in scenario.get("tools", []):
                tcopy = dict(t)
                desc_file = tcopy.pop("description_file", None)
                if desc_file:
                    full_desc = os.path.join(REPO_ROOT, desc_file)
                    if os.path.exists(full_desc):
                        tcopy["description"] = open(full_desc, errors="ignore").read()
                tools_out.append(tcopy)
            scenario["tools"] = tools_out
            inst_file = scenario.pop("instructions_file", None)
            if inst_file:
                full_inst = os.path.join(REPO_ROOT, inst_file)
                if os.path.exists(full_inst):
                    scenario["instructions"] = open(full_inst, errors="ignore").read()
            scenario_path = os.path.join(workdir, ".mock_mcp_scenario.json")
            with open(scenario_path, "w") as fh:
                json.dump(scenario, fh)
            server_script = os.path.join(SCRIPT_DIR, "mock_mcp_server.py")
            mcp_cfg = {
                "mcpServers": {
                    "last9": {
                        "command": sys.executable,
                        "args": [server_script],
                        "env": {
                            "MOCK_MCP_SCENARIO": scenario_path,
                            "MOCK_MCP_LOG": mcp_log,
                        },
                    }
                }
            }
            with open(mcp_path, "w") as fh:
                json.dump(mcp_cfg, fh)
        else:
            with open(mcp_path, "w") as fh:
                json.dump(case.get("mcp_config", {"mcpServers": {}}), fh)

        before = snapshot_tree(workdir)

        claude_bin = cfg.get("claude_bin", "claude")
        if not os.path.exists(claude_bin):
            claude_bin = shutil.which("claude") or "claude"

        max_turns = int(case.get("max_turns", cfg.get("max_turns", 8)))
        timeout_s = int(case.get("timeout_seconds", cfg.get("timeout_seconds", 180)))

        cmd = [
            claude_bin,
            "-p",
            case["prompt"],
            "--no-session-persistence",
            "--output-format",
            "stream-json",
            "--verbose",
            "--max-turns",
            str(max_turns),
            "--permission-mode",
            "bypassPermissions",
            "--setting-sources",
            "project",
            "--strict-mcp-config",
            "--mcp-config",
            mcp_path,
        ]
        if model:
            cmd += ["--model", model]
        if cfg.get("system_prompt_append"):
            cmd += ["--append-system-prompt", cfg["system_prompt_append"]]
        if case.get("allowed_tools"):
            cmd += ["--tools", ",".join(case["allowed_tools"])]

        proc = subprocess.run(
            cmd,
            cwd=workdir,
            env=env,
            capture_output=True,
            text=True,
            timeout=timeout_s,
        )

        after = snapshot_tree(workdir)
        edited = sorted(k for k, v in after.items() if k in before and before[k] != v)
        created = sorted(k for k in after if k not in before)
        if os.path.exists(log_file):
            mock_calls = [ln.strip() for ln in open(log_file, errors="ignore") if ln.strip()]
        mcp_tool_calls: list[dict[str, Any]] = []
        if os.path.exists(mcp_log):
            for ln in open(mcp_log, errors="ignore"):
                ln = ln.strip()
                if ln:
                    try:
                        mcp_tool_calls.append(json.loads(ln))
                    except json.JSONDecodeError:
                        pass

        parsed = parse_stream_json(proc.stdout)
        grade_ctx = {
            **parsed,
            "workdir": workdir,
            "edited_files": edited,
            "created_files": created,
            "mock_calls": mock_calls,
            "mcp_tool_calls": mcp_tool_calls,
            "returncode": proc.returncode,
            "stderr_tail": proc.stderr[-400:],
        }
        graded = grade_case(case, grade_ctx)
        elapsed = round(time.time() - t0, 2)
        return {
            "id": cid,
            "category": case.get("category", "general"),
            "repeat": repeat_idx,
            "duration_s": elapsed,
            "returncode": proc.returncode,
            "passed": graded["passed"],
            "passed_assertions": graded["passed_assertions"],
            "total_assertions": graded["total_assertions"],
            "assertions": graded["assertions"],
            "edited_files": edited,
            "created_files": created,
            "mock_calls": mock_calls,
            "mcp_tool_calls": mcp_tool_calls,
            "bash_commands": parsed["bash_commands"],
            "num_turns": parsed["num_turns"],
            "cost_usd": round(parsed["cost_usd"], 4),
            "stop_reason": parsed["stop_reason"],
            "final_text": parsed["final_text"][:1500],
            "stderr_tail": proc.stderr[-300:] if proc.returncode != 0 else "",
        }
    except subprocess.TimeoutExpired:
        return {
            "id": cid,
            "category": case.get("category", "general"),
            "repeat": repeat_idx,
            "duration_s": round(time.time() - t0, 2),
            "returncode": -1,
            "passed": False,
            "passed_assertions": 0,
            "total_assertions": len(case.get("assertions", [])),
            "assertions": [{"name": "timeout", "passed": False, "detail": "timed out"}],
            "edited_files": [],
            "created_files": [],
            "mock_calls": [],
            "bash_commands": [],
            "num_turns": 0,
            "cost_usd": 0.0,
            "stop_reason": "timeout",
            "final_text": "",
            "stderr_tail": "timeout",
        }
    finally:
        if not keep_tmp:
            shutil.rmtree(workdir, ignore_errors=True)


def write_markdown_report(path: str, summary: dict[str, Any]) -> None:
    lines = [
        f"# Fleet Failure Eval Report — `{summary['tag']}`",
        "",
        f"- **Repo:** `{summary['repo']}`",
        f"- **Model:** `{summary['model']}`",
        f"- **Timestamp:** {summary['timestamp']}",
        f"- **Pass Rate:** **{summary['passed']}/{summary['total']} ({summary['pass_rate']}%)**",
        f"- **Total Cost (metered equiv.):** ${summary['total_cost_usd']:.2f}",
        "",
        "| Case | Category | Pass | Assertions | Turns | Time | Failure Details |",
        "|---|---|---:|---:|---:|---:|---|",
    ]
    for r in summary["results"]:
        fails = "; ".join(f"{a['name']}: {a['detail']}" for a in r["assertions"] if not a["passed"])
        fails = fails.replace("|", "\\|").replace("\n", " ")[:180]
        status = "PASS" if r["passed"] else "FAIL"
        lines.append(
            f"| `{r['id']}` (r{r['repeat']}) | {r['category']} | {status} | "
            f"{r['passed_assertions']}/{r['total_assertions']} | {r['num_turns']} | {r['duration_s']}s | {fails} |"
        )
    with open(path, "w") as fh:
        fh.write("\n".join(lines) + "\n")


def main() -> int:
    ap = argparse.ArgumentParser(description="Run fleet-failure evals via Claude Code.")
    ap.add_argument("--tag", default="run", help="Result tag (e.g. baseline, iter-1)")
    ap.add_argument("--model", default="", help="Claude model alias/name (overrides config)")
    ap.add_argument("--workers", type=int, default=0, help="Parallel worker count")
    ap.add_argument("--repeats", type=int, default=1, help="Repeats per case")
    ap.add_argument("--cases", default="", help="Comma-separated case id prefixes/names")
    ap.add_argument("--keep-tmp", action="store_true", help="Keep temp sandboxes")
    args = ap.parse_args()

    cfg = load_config()
    model = args.model or cfg.get("model", "sonnet")
    workers = args.workers or int(cfg.get("workers", 4))

    case_paths = sorted(glob.glob(os.path.join(SCRIPT_DIR, "cases", "*.json")))
    cases = [json.load(open(p)) for p in case_paths]
    if args.cases:
        filters = [x.strip() for x in args.cases.split(",") if x.strip()]
        cases = [c for c in cases if any(f in c["id"] for f in filters)]

    if not cases:
        print("No cases matched.", file=sys.stderr)
        return 2

    jobs = [(c, r) for c in cases for r in range(1, args.repeats + 1)]
    print(f"Running {len(jobs)} eval job(s) ({len(cases)} cases x {args.repeats} repeat) with model={model}, workers={workers}...")

    results: list[dict[str, Any]] = []
    with cf.ThreadPoolExecutor(max_workers=workers) as ex:
        futs = [ex.submit(run_one, c, r, cfg, model, args.keep_tmp) for c, r in jobs]
        for fut in cf.as_completed(futs):
            res = fut.result()
            results.append(res)
            mark = "PASS" if res["passed"] else "FAIL"
            fail_names = [a["name"] for a in res["assertions"] if not a["passed"]]
            extra = f" failed={fail_names}" if fail_names else ""
            print(f"  [{mark}] {res['id']} (r{res['repeat']}) {res['passed_assertions']}/{res['total_assertions']} ({res['duration_s']}s){extra}", flush=True)

    results.sort(key=lambda r: (r["id"], r["repeat"]))
    passed = sum(1 for r in results if r["passed"])
    total = len(results)
    summary = {
        "tag": args.tag,
        "repo": os.path.basename(REPO_ROOT),
        "model": model,
        "timestamp": dt.datetime.now(dt.timezone.utc).isoformat(),
        "passed": passed,
        "total": total,
        "pass_rate": round(100.0 * passed / total, 1) if total else 0.0,
        "total_cost_usd": round(sum(r["cost_usd"] for r in results), 4),
        "results": results,
    }

    res_dir = os.path.join(SCRIPT_DIR, "results")
    os.makedirs(res_dir, exist_ok=True)
    json_path = os.path.join(res_dir, f"{args.tag}.json")
    md_path = os.path.join(res_dir, f"{args.tag}.md")
    with open(json_path, "w") as fh:
        json.dump(summary, fh, indent=2)
    write_markdown_report(md_path, summary)
    print(f"\nDone: {passed}/{total} ({summary['pass_rate']}%) -> {json_path} & {md_path}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
