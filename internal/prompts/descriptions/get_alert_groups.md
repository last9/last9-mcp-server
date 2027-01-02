List configured groups, including silent and zero-rule groups. Filters combine with AND. Supply `label_key` and label_value together.

Returns groups with metadata.labels, team, tier (empty if unset) and rule counts. Muted counts as enabled. Use get_alert_config for rules, get_entity_alert_rules for PromQL and get_alerts for live alerts. Never infer configured grouping from firing labels.
