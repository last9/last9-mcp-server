One-call health summary for a web or mobile RUM app: p75 vitals (LCP, INP, CLS, FCP, TTFB on web; `app_start_cold`/`warm`/`hot`, `ttid`, `ttfd` on mobile) with good / needs-improvement / poor ratings and change against the previous window, traffic, error rate, and worst/regressed routes or screens.

Use it to answer "how fast is my app" or "which pages/screens are slowest" before writing any `get_traces` query.

Parameters:
- app: (Required) Application name from `list_rum_applications`.
- env: (Optional) Exact environment, e.g. production. Default all; pass it when the app reports several, or production and staging mix.
- lookback_minutes: (Optional) Default 60, maximum 10080 (7 days). The previous window is the same length, just before it.
- start_time_iso / end_time_iso: (Optional) RFC3339 bounds; override lookback_minutes.

Output:
- `vitals[]`: `vital`, `unit` (`ms`, or `score` for CLS), `p75`, `rating`, `samples`, `previous_p75`, `change_pct` (positive = slower). Web ratings: LCP 2500/4000 ms, INP 200/500 ms, CLS 0.1/0.25, FCP 1800/3000 ms, TTFB 800/1800 ms. Mobile ratings: `app_start_cold` 2000/5000 ms, `app_start_warm` 1000/2000 ms, `app_start_hot` 500/1000 ms, `ttid` 500/1500 ms, `ttfd` 1000/3000 ms.
- `traffic`: `sessions`, `views`, `users`, `error_views`, `error_rate_pct` (views with at least one error, as a share of views).
- `worst_routes[]` / `regressed_routes[]` (web) and `worst_screens[]` / `regressed_screens[]` (mobile): slowest and most regressed items with at least 5 samples. Samples >= 100,000 ms are dropped.
- `url`: the app's RUM performance page. `_warnings` names any failed part.

Errors by issue: `get_rum_errors`.
