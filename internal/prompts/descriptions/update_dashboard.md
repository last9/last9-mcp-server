Fully replace an existing dashboard; omitted panels are removed. Log charts require `window_aggregate`, not plain `aggregate`.

Locked dashboards return created_by; use `set_dashboard_lock`.

Payload and query rules: `last9://reference/create_dashboard_guide`.

## When not to use
- Add, edit, remove or move individual panels: `patch_dashboard`
