Refine individual panels by ID from get_dashboard. Reserve create_dashboard for net-new dashboards and update_dashboard for full replacement. Validate the complete candidate with `validate_dashboard` and run each panel's query before approval. See `create_dashboard_guide`, `dashboard_examples` and `query_guide`.

Ordered ops fail together at ops[i]. Match query_type to telemetry. For update_panel, id is immutable. `fields.visualization` replaces that whole object. Include `type` and the full `table_config`. Use null for removal. add_panel defaults version to 1. Moves use final position.

No changes means no write. Concurrent edits can be overwritten. Check stored fields, not_stored and not_removed after writing. Diffs shorten values beyond 200 characters. System dashboards are read-only. For `dashboard is locked` ask created_by or an admin to unlock via set_dashboard_lock, or copy with create_dashboard.
