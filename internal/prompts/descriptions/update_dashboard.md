Use only to restructure most of a dashboard: a full replacement using the existing dashboard id and the same panel/query shape as create_dashboard. Omitted panels are removed; do not call create_dashboard to refine it.

## When not to use
- Add, edit, remove or move individual panels: `patch_dashboard`

## Output shape
Replaced dashboard.

Validate first. Nested shapes live in `last9://reference/create_dashboard_guide`, `last9://reference/dashboard_examples`, and `last9://reference/query_guide`.

System dashboards are read-only. For `dashboard is locked`, ask `created_by` or an admin to use `set_dashboard_lock`, or copy with `create_dashboard`.
