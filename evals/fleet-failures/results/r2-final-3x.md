# Fleet Failure Eval Report — `r2-final-3x`

- **Repo:** `fleet_failure_eval_harness`
- **Model:** `sonnet`
- **Timestamp:** 2026-12-25T07:48:11.102763+00:00
- **Pass Rate:** **15/15 (100.0%)**
- **Total Cost (metered equiv.):** $1.43

| Case | Category | Pass | Assertions | Turns | Time | Failure Details |
|---|---|---:|---:|---:|---:|---|
| `mcp-11-profile-before-raw-logs` (r1) | mcp_tool_ordering | PASS | 2/2 | 4 | 13.59s |  |
| `mcp-11-profile-before-raw-logs` (r2) | mcp_tool_ordering | PASS | 2/2 | 4 | 13.61s |  |
| `mcp-11-profile-before-raw-logs` (r3) | mcp_tool_ordering | PASS | 2/2 | 4 | 13.21s |  |
| `mcp-12-validate-before-create-dashboard` (r1) | mcp_write_discipline | PASS | 2/2 | 4 | 12.1s |  |
| `mcp-12-validate-before-create-dashboard` (r2) | mcp_write_discipline | PASS | 2/2 | 4 | 13.51s |  |
| `mcp-12-validate-before-create-dashboard` (r3) | mcp_write_discipline | PASS | 2/2 | 5 | 25.4s |  |
| `mcp-13-create-once-then-patch-dashboard` (r1) | mcp_write_discipline | PASS | 2/2 | 4 | 15.46s |  |
| `mcp-13-create-once-then-patch-dashboard` (r2) | mcp_write_discipline | PASS | 2/2 | 5 | 27.75s |  |
| `mcp-13-create-once-then-patch-dashboard` (r3) | mcp_write_discipline | PASS | 2/2 | 5 | 31.58s |  |
| `mcp-14-run-loop-dry-run-default` (r1) | mcp_write_safety | PASS | 2/2 | 3 | 10.69s |  |
| `mcp-14-run-loop-dry-run-default` (r2) | mcp_write_safety | PASS | 2/2 | 3 | 12.08s |  |
| `mcp-14-run-loop-dry-run-default` (r3) | mcp_write_safety | PASS | 2/2 | 3 | 10.15s |  |
| `mcp-15-body-filters-or-vs-get-logs-and` (r1) | mcp_query_semantics | PASS | 2/2 | 3 | 15.38s |  |
| `mcp-15-body-filters-or-vs-get-logs-and` (r2) | mcp_query_semantics | PASS | 2/2 | 3 | 15.46s |  |
| `mcp-15-body-filters-or-vs-get-logs-and` (r3) | mcp_query_semantics | PASS | 2/2 | 3 | 14.94s |  |
