RUM error issues for an application, grouped by the SDK's error fingerprint: message, exception type, source, occurrences, affected users, sessions and views, first and last seen, releases, top route, top stack frame, and an example session.

Parameters:
- app: (Required) Application name from `list_rum_applications`.
- env: (Optional) Exact environment. Default all.
- source: (Optional) One error source as the SDK labels it: `network` (failed requests), `console`, `global` (unhandled exceptions), `manual`, and others the SDK emits. Default all.
- limit: (Optional) Issues to return, most frequent first. Default 20, maximum 100.
- lookback_minutes: (Optional) Default 60, maximum 10080 (7 days).
- start_time_iso / end_time_iso: (Optional) RFC3339 bounds; override lookback_minutes.

Output: `issue_count` and `error_count` across all issues, and `issues[]` with `fingerprint`, `type`, `message` (the most frequent one), `source`, `count`, `users`, `sessions`, `views`, `first_seen`, `last_seen`, `releases` (app versions, most affected first), `top_route` (route template), `top_frame`, `example_session_id` (the most recent), `url` (that session's RUM page), and two flags:
- `third_party`: a request to another origin, or a top frame on another site, such as an analytics script. Usually noise for the app team.
- `sdk_internal`: the top frame is inside the RUM SDK for a non-network error. Report these to Last9 rather than the app team. Network errors always show an SDK frame, because the SDK wraps requests, and are never flagged.

Traps: `users` is 0 when the app never calls `L9RUM.identify`. A `network` message names the request; group by `top_route` to see where users hit it.
