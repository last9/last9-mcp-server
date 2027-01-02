One Web or Mobile RUM vital for an application, broken down by route, screen, browser, OS, device, country, connection type, or app version, with attribution where available.

Use it after `get_rum_summary` names a slow or regressed vital, to find where it is slow and why.

Parameters:
- app: (Required) Application name from `list_rum_applications`.
- vital: (Required) Web: `lcp`, `inp`, `cls`, `fcp`, `ttfb`. Mobile: `ttid`, `ttfd`, `app_start_cold`, `app_start_warm`, `app_start_hot`.
- by: (Optional) `route` (web default), `screen` (mobile `ttid`/`ttfd` default), `browser`, `os`, `device`, `country`, `connection`, `version`.
- env: (Optional) Exact environment. Default all.
- limit: (Optional) Groups to return, slowest p75 first. Default 10, maximum 50. Groups with fewer than 5 samples rank last.
- lookback_minutes: (Optional) Default 60, maximum 10080 (7 days).
- start_time_iso / end_time_iso: (Optional) RFC3339 bounds; override lookback_minutes.

Output:
- `groups[]`: `value`, `p75` (ms, or a score for CLS), `rating`, `samples`, `share_pct` of all samples. Weigh `share_pct` before acting on a slow group with few samples.
- `top_targets[]` (LCP, INP, CLS): the elements most samples point at, with their p75. LCP: `element`, `url` (image or resource). INP: `interaction_target` (CSS selector), `interaction_type`. CLS: `largest_shift_target`, `load_state`.
- `phases_avg_ms` (LCP, INP): average ms per phase. LCP: `time_to_first_byte`, `resource_load_delay`, `resource_load_duration`, `element_render_delay`. INP: `input_delay`, `processing_duration`, `presentation_delay`. The largest phase says where to fix: server, resource discovery, download, rendering, or the event handler.
- `samples`, `group_count`, `url`. `_warnings` names an attribution part that failed.

Samples of 100,000 (100 seconds) or more are dropped as measurement errors.
