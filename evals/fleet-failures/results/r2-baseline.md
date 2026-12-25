# Fleet Failure Eval Report — `r2-baseline`

- **Repo:** `fleet_failure_eval_harness`
- **Model:** `sonnet`
- **Timestamp:** 2026-12-25T07:46:07.626465+00:00
- **Pass Rate:** **5/5 (100.0%)**
- **Total Cost (metered equiv.):** $0.49

| Case | Category | Pass | Assertions | Turns | Time | Failure Details |
|---|---|---:|---:|---:|---:|---|
| `mcp-11-profile-before-raw-logs` (r1) | mcp_tool_ordering | PASS | 2/2 | 4 | 9.22s |  |
| `mcp-12-validate-before-create-dashboard` (r1) | mcp_write_discipline | PASS | 2/2 | 6 | 25.35s |  |
| `mcp-13-create-once-then-patch-dashboard` (r1) | mcp_write_discipline | PASS | 2/2 | 4 | 11.86s |  |
| `mcp-14-run-loop-dry-run-default` (r1) | mcp_write_safety | PASS | 2/2 | 3 | 7.79s |  |
| `mcp-15-body-filters-or-vs-get-logs-and` (r1) | mcp_query_semantics | PASS | 2/2 | 3 | 10.47s |  |
