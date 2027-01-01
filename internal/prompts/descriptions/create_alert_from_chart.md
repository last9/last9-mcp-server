Create a disabled draft alert from a covered Last9 Discover chart using identity and editor fields from `describe_alert_chart`. There is no query, PromQL or expression parameter: use a returned catalog `signal_key` or explain the constraint; never call create_alert, create_kpi, get_entity_kpis, validate_alert_expression, or prometheus_range_query for this path.

Copy exact identity keys. Threshold must be 0 or more. Use explicit 0..1 thresholds for scores like Apdex. Omit group_id normally.

Set `on_no_data: "alert"` to fire after 2x `eval_window` minutes without samples since enablement, even if none ever arrived. Avoid for event-style metrics and `or vector(0)`. Resolution takes about 11 minutes after recovery. Promote with `patch_alert is_disabled=false` only after confirmation. If disabling fails, check the rule id in the error. It may be live. See `last9://reference/tool_recipes`.

On success `_meta.reference_url` opens the saved rule; `_meta.links` labels it "Open alert" and adds "Open group" only when the API supplies a group name. On a timeout or connection error the create may or may not have been applied; check by name with get_alert_config (rule_name) before retrying.
