Check `get_alert_groups` first. Reuse conflicting IDs. For Discover use `create_alert_from_chart`. Confirm name and known data source UUID (defaults to the organization's default data source). No MCP edit or deletion.

Create once and keep the returned id for `create_kpi`, `validate_alert_expression`, `create_alert` and `attach_notification_channel`. Never call create_alert_group again for the same group. On a timeout or connection error the create may or may not have been applied; check by name with get_alert_groups (alert_group_name) before retrying.

`_meta.reference_url` opens Groups filtered to this group ("Open alert group" in `_meta.links`). See `last9://reference/alerting`.
