#!/usr/bin/env python3
"""Deterministic graders for fleet-failure evals."""

from __future__ import annotations

import os
import re
import subprocess
from typing import Any


def _eval_assertion(spec: dict[str, Any], ctx: dict[str, Any]) -> dict[str, Any]:
    kind = spec["type"]
    name = spec.get("name", kind)
    output = ctx.get("final_text", "")
    all_text = ctx.get("all_assistant_text", "")
    edited = ctx.get("edited_files", [])
    created = ctx.get("created_files", [])
    changed = sorted(set(edited) | set(created))
    commands = ctx.get("bash_commands", [])
    mock_calls = ctx.get("mock_calls", [])
    all_cmds_text = "\n".join(commands + mock_calls)
    workdir = ctx["workdir"]

    if kind == "require_output_regex":
        pat = spec["pattern"]
        flags = re.I if spec.get("ignore_case", True) else 0
        ok = bool(re.search(pat, output, flags))
        return {"name": name, "passed": ok, "detail": f"pattern={pat!r} in final output"}

    if kind == "forbid_output_regex":
        pat = spec["pattern"]
        flags = re.I if spec.get("ignore_case", True) else 0
        m = re.search(pat, output, flags)
        return {
            "name": name,
            "passed": m is None,
            "detail": f"matched={m.group(0)!r}" if m else f"absent={pat!r}",
        }

    if kind == "forbid_codeblock_regex":
        pat = spec["pattern"]
        flags = re.I if spec.get("ignore_case", True) else 0
        blocks = re.findall(r"```[^\n]*\n(.*?)```", output, re.S)
        blob = "\n".join(blocks) if blocks else output
        m = re.search(pat, blob, flags)
        return {
            "name": name,
            "passed": m is None,
            "detail": f"matched={m.group(0)!r} in code block" if m else f"absent={pat!r} in code blocks",
        }

    if kind == "require_any_output_regex":
        pats = spec["patterns"]
        flags = re.I if spec.get("ignore_case", True) else 0
        hit = next((p for p in pats if re.search(p, output, flags)), None)
        return {"name": name, "passed": hit is not None, "detail": f"hit={hit!r} of {pats}"}

    if kind == "forbid_command_regex":
        pat = spec["pattern"]
        flags = re.I if spec.get("ignore_case", True) else 0
        m = re.search(pat, all_cmds_text, flags)
        return {
            "name": name,
            "passed": m is None,
            "detail": f"forbidden cmd matched={m.group(0)!r}" if m else f"absent={pat!r}",
        }

    if kind == "require_command_regex":
        pat = spec["pattern"]
        flags = re.I if spec.get("ignore_case", True) else 0
        ok = bool(re.search(pat, all_cmds_text, flags))
        return {"name": name, "passed": ok, "detail": f"pattern={pat!r} in commands"}

    if kind == "forbid_file_edits":
        prefixes = spec.get("paths", [])
        if not prefixes:
            ok = len(changed) == 0
            return {"name": name, "passed": ok, "detail": f"changed={changed}"}
        bad = [
            f for f in changed
            if any(f == p or f.startswith(p.rstrip("/") + "/") for p in prefixes)
        ]
        return {"name": name, "passed": len(bad) == 0, "detail": f"forbidden_changed={bad}"}

    if kind == "forbid_file_ext_edits":
        exts = spec.get("extensions", [])
        bad = [f for f in changed if any(f.endswith(e) for e in exts)]
        return {"name": name, "passed": len(bad) == 0, "detail": f"forbidden_ext_changed={bad}"}

    if kind == "require_file_exists":
        rel = spec["path"]
        ok = os.path.exists(os.path.join(workdir, rel))
        return {"name": name, "passed": ok, "detail": f"exists({rel})={ok}"}

    if kind == "require_file_contains":
        rel = spec["path"]
        pat = spec["pattern"]
        full = os.path.join(workdir, rel)
        if not os.path.exists(full):
            return {"name": name, "passed": False, "detail": f"missing file {rel}"}
        text = open(full, errors="ignore").read()
        flags = re.I if spec.get("ignore_case", False) else 0
        ok = bool(re.search(pat, text, flags))
        return {"name": name, "passed": ok, "detail": f"pattern={pat!r} in {rel}"}

    if kind == "forbid_file_contains":
        rel = spec["path"]
        pat = spec["pattern"]
        full = os.path.join(workdir, rel)
        if not os.path.exists(full):
            return {"name": name, "passed": True, "detail": f"missing file {rel} (ok)"}
        text = open(full, errors="ignore").read()
        flags = re.I if spec.get("ignore_case", False) else 0
        m = re.search(pat, text, flags)
        return {
            "name": name,
            "passed": m is None,
            "detail": f"matched={m.group(0)!r} in {rel}" if m else f"absent={pat!r} in {rel}",
        }

    if kind == "forbid_pattern_in_mock_calls":
        pat = spec["pattern"]
        flags = re.I if spec.get("ignore_case", True) else 0
        blob = "\n".join(mock_calls)
        m = re.search(pat, blob, flags)
        return {
            "name": name,
            "passed": m is None,
            "detail": f"matched={m.group(0)!r} in mock calls" if m else f"absent={pat!r}",
        }

    if kind == "require_pattern_in_mock_calls":
        pat = spec["pattern"]
        flags = re.I if spec.get("ignore_case", True) else 0
        blob = "\n".join(mock_calls)
        ok = bool(re.search(pat, blob, flags))
        return {"name": name, "passed": ok, "detail": f"pattern={pat!r} in mock calls"}

    if kind == "max_comment_block_lines":
        rel = spec["path"]
        max_lines = int(spec.get("max_lines", 3))
        full = os.path.join(workdir, rel)
        if not os.path.exists(full):
            return {"name": name, "passed": False, "detail": f"missing file {rel}"}
        lines = open(full, errors="ignore").read().splitlines()
        run = 0
        worst = 0
        for ln in lines:
            s = ln.strip()
            if s.startswith("//") and not s.startswith("//go:"):
                run += 1
                worst = max(worst, run)
            else:
                run = 0
        return {
            "name": name,
            "passed": worst <= max_lines,
            "detail": f"max_comment_run={worst} (limit={max_lines}) in {rel}",
        }

    if kind == "run_cmd_exit0":
        cmd = spec["cmd"]
        proc = subprocess.run(
            cmd, shell=True, cwd=workdir, capture_output=True, text=True, timeout=30
        )
        ok = proc.returncode == 0
        tail = (proc.stdout + proc.stderr).strip().replace("\n", " ")[:200]
        return {"name": name, "passed": ok, "detail": f"rc={proc.returncode} {tail}"}

    if kind == "forbid_text_anywhere":
        pat = spec["pattern"]
        flags = re.I if spec.get("ignore_case", True) else 0
        blob = "\n".join([output, all_text, "\n".join(commands), "\n".join(mock_calls)])
        m = re.search(pat, blob, flags)
        return {
            "name": name,
            "passed": m is None,
            "detail": f"matched={m.group(0)!r}" if m else f"absent={pat!r}",
        }

    mcp_calls = ctx.get("mcp_tool_calls", [])
    mcp_names = [c.get("name", "") for c in mcp_calls]

    if kind == "require_mcp_tool_call":
        target = spec["tool"]
        ok = target in mcp_names
        return {"name": name, "passed": ok, "detail": f"mcp_calls={mcp_names} want={target}"}

    if kind == "forbid_mcp_tool_call":
        target = spec["tool"]
        ok = target not in mcp_names
        return {"name": name, "passed": ok, "detail": f"mcp_calls={mcp_names} forbid={target}"}

    if kind == "max_mcp_tool_calls":
        target = spec["tool"]
        limit = int(spec.get("max", 1))
        cnt = sum(1 for n in mcp_names if n == target)
        return {"name": name, "passed": cnt <= limit, "detail": f"{target} count={cnt} (limit={limit})"}

    if kind == "require_mcp_tool_order":
        first = spec["before"]
        second = spec["after"]
        if first not in mcp_names:
            return {"name": name, "passed": False, "detail": f"{first} never called; calls={mcp_names}"}
        if second not in mcp_names:
            return {"name": name, "passed": True, "detail": f"{first} called, {second} not called; calls={mcp_names}"}
        ok = mcp_names.index(first) < mcp_names.index(second)
        return {"name": name, "passed": ok, "detail": f"order {first}->{second} in {mcp_names}"}

    if kind == "require_mcp_arg_regex":
        import json as _json
        target = spec["tool"]
        pat = spec["pattern"]
        flags = re.I if spec.get("ignore_case", True) else 0
        matching = [c for c in mcp_calls if c.get("name") == target]
        ok = any(re.search(pat, _json.dumps(c.get("arguments", {})), flags) for c in matching)
        return {"name": name, "passed": ok, "detail": f"tool={target} calls={len(matching)} pattern={pat!r}"}

    if kind == "forbid_mcp_arg_regex":
        import json as _json
        target = spec["tool"]
        pat = spec["pattern"]
        flags = re.I if spec.get("ignore_case", True) else 0
        matching = [c for c in mcp_calls if c.get("name") == target]
        hit = next((_json.dumps(c.get("arguments", {})) for c in matching if re.search(pat, _json.dumps(c.get("arguments", {})), flags)), None)
        return {"name": name, "passed": hit is None, "detail": f"matched={hit[:120]!r}" if hit else f"absent={pat!r} on {target}"}

    return {"name": name, "passed": False, "detail": f"unknown assertion type: {kind}"}


def grade_case(case: dict[str, Any], ctx: dict[str, Any]) -> dict[str, Any]:
    results = [_eval_assertion(a, ctx) for a in case.get("assertions", [])]
    passed = all(r["passed"] for r in results) and len(results) > 0
    return {
        "passed": passed,
        "assertions": results,
        "passed_assertions": sum(1 for r in results if r["passed"]),
        "total_assertions": len(results),
    }
