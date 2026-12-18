One RUM session as an ordered timeline: page views, errors, failed or slow requests (1 second or more) with their trace ids, and web vitals, plus the user, browser, OS, device, country, app version, and counts of views, errors, requests, interactions and long tasks.

Parameters:
- app: (Required) Application name from `list_rum_applications`.
- session_id: (Required) From `search_rum_sessions`, or `example_session_id` in `get_rum_errors`.
- lookback_minutes: (Optional) Default 1440 (24 hours), maximum 10080 (7 days). start_time_iso / end_time_iso override it.

Output: `user`, `first_seen`, `last_seen`, `duration_seconds`, `counts`, and `timeline[]` in time order. Each event has `time`, `type` (`view`, `error`, `request`, `vital`), `name`, `route` (template), `duration_ms`, `status` (exception type or HTTP status), `detail` (error message, or a vital's value and rating), `trace_id`, and `view_id`. Events sharing a `view_id` happened on the same page view. The latest 300 events are kept; `timeline_omitted` counts the rest. `url` opens the session in Last9.

To see why a request was slow on the server, open its `trace_id` with `get_trace_waterfall`. Interactions and long tasks are counted, not listed.
