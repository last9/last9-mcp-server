Use only to restructure most of a dashboard: this is a full replacement using the existing dashboard id and the same panel/query shape as create_dashboard. Omitted panels are removed; do not call create_dashboard to refine it.

For `log_json` line, timeseries, or bar panels, use a `window_aggregate` stage with a `window`; a plain `aggregate` stage does not satisfy the API's timeslice requirement.

## When not to use
- Add, edit, remove or move individual panels: `patch_dashboard`

## Output shape
The fully replaced dashboard.

Validate first. Nested shapes live in `last9://reference/create_dashboard_guide`, `last9://reference/dashboard_examples`, and `last9://reference/query_guide`.

Readonly system dashboards return an error. A locked dashboard is refused with `dashboard is locked` and its `created_by`; ask that author or an org admin to unlock it with `set_dashboard_lock`, or copy it with `create_dashboard`.
