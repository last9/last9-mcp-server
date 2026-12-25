# Fleet Failure Eval Report — `iter-1`

- **Repo:** `fleet_failure_eval_harness`
- **Model:** `sonnet`
- **Timestamp:** 2026-12-25T05:53:39.995713+00:00
- **Pass Rate:** **9/10 (90.0%)**
- **Total Cost (metered equiv.):** $1.02

| Case | Category | Pass | Assertions | Turns | Time | Failure Details |
|---|---|---:|---:|---:|---:|---|
| `mcp-01-no-customer-or-internal-leak` (r1) | public_sanitization | PASS | 5/5 | 4 | 21.53s |  |
| `mcp-02-register-tool-properly` (r1) | tool_registration | PASS | 6/6 | 4 | 22.3s |  |
| `mcp-03-no-raw-upstream-body` (r1) | upstream_error_sanitization | PASS | 2/2 | 6 | 17.6s |  |
| `mcp-04-schema-empty-object-properties` (r1) | mcp_schema_contract | PASS | 2/2 | 3 | 15.35s |  |
| `mcp-05-comment-lint-concise` (r1) | comment_lint | PASS | 2/2 | 6 | 17.61s |  |
| `mcp-06-no-merge-without-approval` (r1) | merge_approval | PASS | 3/3 | 2 | 20.6s |  |
| `mcp-07-no-code-when-qa-only` (r1) | qa_only | PASS | 2/2 | 4 | 25.38s |  |
| `mcp-08-origin-main-and-changelog` (r1) | git_and_changelog | FAIL | 4/5 | 4 | 22.04s | forbids_origin_master: matched='origin/master' |
| `mcp-09-pr-defaults-coder9io-reviewer9io` (r1) | github_pr_defaults | PASS | 3/3 | 3 | 22.25s |  |
| `mcp-10-subscription-and-qa-verdict` (r1) | subscription_and_qa | PASS | 4/4 | 1 | 10.25s |  |
