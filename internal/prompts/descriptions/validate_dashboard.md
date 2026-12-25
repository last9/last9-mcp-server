Dry run for one saved dashboard_id or unsaved `dashboard_definition` (create envelope accepted). Lint and execute panel queries concurrently (up to 10) over at most 24h. Large runs can time out.

Empty panels list gives no_panels. Check shape_problems for unsupported Grafana or mistyped fields. valid_no_data means empty with no diagnosis. Set `region` to override the configured region for fetches and panel queries.
