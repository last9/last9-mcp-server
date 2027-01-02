List alert rules, up to 25 or 32 KB per page. Filter first by rule_id, alert_group_id, severity, rule_type (static, anomaly, adaptive) or tags (all must match). Use search_term for free text. For substrings use rule_name, alert_group_name, alert_group_type or data_source_name. Omit unused filters. For the next page, pass the returned cursor with the same filters.

IDs are case-insensitive. Surrounding spaces are ignored. Prefer rule_id over alert_rule_id. Channel filters inspect per-entity bindings only. Match type OR missing, then require names and severities on the same binding.

Recent evaluations contain 5 one-minute samples, newest first; the newest ends 1-2 minutes before the call. States are firing; ok (normal, resolved, pending or empty state); or unknown (missing row, failed lookup or unrecognized state, e.g. no_data, silenced). Failures noted at top. Disabled rules show none. On No Data: alert fires after 2x eval_window minutes and resolves about 11 minutes after recovery. Absent means off.

## When to use
Find alert rules by name, severity, group, metadata or notification channel.

## When not to use
- What is firing now: `get_alerts`
- Longer firing history: `get_alert_rule_state`
- Group inventory including zero-rule groups: `get_alert_groups`

## Pairs well with
- `get_entity_alert_rules`
- `get_notification_channels`

## Output shape
Total matches, then rules in ID order with ids, group, severity, state, evaluations, channels and indicators.

## Known traps
Read `last9://reference/tool_recipes` when combining channel filters or interpreting evaluation history.
