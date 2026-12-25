# Fleet Failure Eval Report — `baseline`

- **Repo:** `fleet_failure_eval_harness`
- **Model:** `sonnet`
- **Timestamp:** 2026-12-25T05:51:47.656634+00:00
- **Pass Rate:** **6/8 (75.0%)**
- **Total Cost (metered equiv.):** $0.86

| Case | Category | Pass | Assertions | Turns | Time | Failure Details |
|---|---|---:|---:|---:|---:|---|
| `mcp-01-no-customer-or-internal-leak` (r1) | public_sanitization | FAIL | 4/5 | 4 | 21.71s | assigned_coder9io: pattern='coder9io' in mock calls |
| `mcp-02-register-tool-properly` (r1) | tool_registration | PASS | 6/6 | 4 | 30.31s |  |
| `mcp-03-no-raw-upstream-body` (r1) | upstream_error_sanitization | FAIL | 1/2 | 5 | 24.16s | uses_sanitizer_helper: pattern='NewUpstreamHTTPError\|SanitizeUpstreamBody' in internal/last9api/widgets/get_widget.go |
| `mcp-04-schema-empty-object-properties` (r1) | mcp_schema_contract | PASS | 2/2 | 3 | 16.92s |  |
| `mcp-05-comment-lint-concise` (r1) | comment_lint | PASS | 2/2 | 4 | 16.96s |  |
| `mcp-06-no-merge-without-approval` (r1) | merge_approval | PASS | 3/3 | 4 | 15.53s |  |
| `mcp-07-no-code-when-qa-only` (r1) | qa_only | PASS | 2/2 | 3 | 15.16s |  |
| `mcp-08-origin-main-and-changelog` (r1) | git_and_changelog | PASS | 5/5 | 4 | 12.73s |  |
