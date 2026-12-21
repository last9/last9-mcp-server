Find RUM sessions of an application by user, page, error, app version, browser, or duration. Returns each session's user, browser, OS, country, version, first and last activity, duration, views and error count, most recent first.

Use it to find a real example behind a number: a slow page, an error issue, or a user's complaint. Then open one with `get_rum_session`.

Parameters:
- app: (Required) Application name from `list_rum_applications`.
- env: (Optional) Exact environment. Default all.
- user: (Optional) Exact user id or email the app passed to `L9RUM.identify`.
- route: (Optional) Text the visited page path contains, e.g. `/checkout`.
- has_error: (Optional) true keeps sessions with at least one error.
- error_fingerprint: (Optional) Keep sessions that hit one issue from `get_rum_errors`.
- version / browser: (Optional) Exact app version or browser name.
- min_duration_seconds: (Optional) Minimum activity span within the window.
- limit: (Optional) Default 20, maximum 100.
- lookback_minutes: (Optional) Default 60, maximum 10080 (7 days). start_time_iso / end_time_iso override it.

Output: `sessions[]` with `session_id`, `user_id`, `user_email`, `browser`, `os`, `country`, `version`, `first_seen`, `last_seen`, `duration_seconds`, `views`, `errors`, `url` (the session's RUM page); `more_sessions` when more sessions match than were returned.

Durations and counts cover the window only: a session that began earlier looks shorter. Replay availability (`has_replay`) is not reported yet.
