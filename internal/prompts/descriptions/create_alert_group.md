Create a new, empty alert group (class `alert-manager`) to hold KPIs and alert rules. Use it only when `get_alert_groups` shows no existing group that fits the service or workload. Never use it for a Discover chart alert; that is `create_alert_from_chart` with a catalog signal_key.

On a timeout or connection error the create may or may not have been applied; check by name with get_alert_groups (alert_group_name) before retrying.

Parameters:
- `name` (required): alert group name, unique case-insensitively. If a group with the same name already exists, nothing is created and the error returns that group's id to reuse.
- `data_source_id` (optional): data source UUID; defaults to the organization's default data source. Find a non-default one with `list_datasources`.

Confirm the name and data source with the user before calling. Create once and keep the returned id: no MCP tool edits or deletes an alert group, and it starts with no KPIs, rules or channels. Next steps take the id as `entity_id`: `create_kpi`, then `validate_alert_expression`, then `create_alert`, and optionally `attach_notification_channel`. Never call create_alert_group again for the same group.

Returns `{"id", "name", "entity_class", "data_source_id"}` (`data_source_id` omitted when defaulted) and _meta.reference_url pointing to the Alerting Groups page filtered to this group, also labeled "Open alert group" in _meta.links. Alert authoring guide: `last9://reference/alerting`.