One-call frontend health for a RUM application: p75 Core Web Vitals (LCP, INP, CLS, FCP, TTFB) with a good / needs-improvement / poor rating and change against the previous window of the same length, sessions, views, users, error rate, and the worst and most regressed page routes.

Use it to answer "how fast is my web app" or "which pages are slowest" before writing any `get_traces` query.

Parameters:
- app: (Required) Application name from `list_rum_applications`.
- env: (Optional) Exact environment, e.g. production. Default all; pass it when the app reports several, or production and staging mix.
- lookback_minutes: (Optional) Default 60, maximum 10080 (7 days). The previous window is the same length, just before it.
- start_time_iso / end_time_iso: (Optional) RFC3339 bounds; override lookback_minutes.

Output:
- `vitals[]`: `vital`, `unit` (`ms`, or `score` for CLS), `p75`, `rating`, `samples`, `previous_p75`, `change_pct` (positive = slower). Ratings use web.dev thresholds at p75: LCP 2500/4000 ms, INP 200/500 ms, CLS 0.1/0.25, FCP 1800/3000 ms, TTFB 800/1800 ms.
- `traffic`: `sessions`, `views`, `users`, `error_views`, `error_rate_pct` (views with at least one error, as a share of views).
- `worst_routes[]` (highest LCP p75) and `regressed_routes[]` (largest LCP p75 increase): `route`, `lcp_p75_ms`, `lcp_samples`, `lcp_previous_p75_ms`, `lcp_change_pct`, `inp_p75_ms`, `inp_samples`. Only routes with at least 5 LCP samples are ranked. Samples of 100,000 ms (100 seconds) or more are dropped as measurement errors, such as tabs left in the background.
- `url`: the app's RUM performance page. `_warnings` names any part that failed; that part is empty, not zero.

Routes are grouped by template: numeric, hex and UUID segments, and the segment after organizations, accounts, tenants, workspaces, projects, teams, users or customers, become `:id`. Mobile SDKs may not set page routes, so their route lists can be empty.

Errors by issue: `get_rum_errors`.
