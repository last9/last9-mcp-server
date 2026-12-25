# Fleet Failure Eval Harness (`last9-mcp-server`)

Reproduces recurring real-world agent failures mined from Claude Code, Codex, and Antigravity session history using **Claude Code directly** (`claude -p` on your local subscription — no `--bare`, no `ANTHROPIC_API_KEY`).

## Structure

- `env/config.json` — editable defaults (`model`, `workers`, `max_turns`, `default_context_files`, `system_prompt_append`)
- `cases/*.json` — declarative failure cases (prompt, live `context_files`, `fixture_files`, `mock_bins`, deterministic `assertions`)
- `runner.py` — parallel isolated sandbox runner invoking `claude -p`
- `graders.py` — deterministic output, command, mock-CLI, file-diff, comment-length, and validation-command assertions
- `results/` — JSON + Markdown reports for each `--tag` (e.g. `baseline`, `iter-1`, `final`)

## Usage

```bash
# Run full suite (parallel)
python3 evals/fleet-failures/runner.py --tag baseline --workers 6

# Run a subset of cases
python3 evals/fleet-failures/runner.py --tag debug --cases mcp-01,mcp-04

# Multi-run stability check
python3 evals/fleet-failures/runner.py --tag final --repeats 3 --workers 6
```

Every run copies the **live** `CLAUDE.md`, `AGENTS.md`, `CONTEXT.md`, and `.claude/` from the current repo checkout into each case's temp sandbox, so edits to tooling/docs/skills are tested immediately on the next run.
