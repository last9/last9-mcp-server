Read-only audit for "what am I not alerting on?" Scope by service, environment or group, otherwise org-wide. Gaps include uncovered_signal (golden signals), all_rules_disabled, no_notification_channel (unrouted severity) and muted_too_long (indefinite or beyond muted_days). Default: 7 days, 0 means the default.

At most 10 gaps per kind are shown. Narrow scope for omitted gaps. Complete requires no gaps, every count is 0, and an alert group matches the scope. Verify names with get_alert_groups.

Use suggested_tool only if available in this session and after user confirmation. Otherwise describe the UI fix. suggested_args holds only
inputs that tool accepts. Fill its other required inputs first.

## Pairs well with
- `create_alert` (uncovered_signal; entity_id)
- `create_alert_from_chart` (uncovered_signal; service_name; chart inputs from describe_alert_chart)
- `attach_notification_channel` (no_notification_channel; alert_group_id, breach or threat severity; channel_id from get_notification_channels)
- `patch_alert` (re-enable or unmute; entity_id, id, is_disabled=false or mute_until=0; rule ids from get_entity_alert_rules)
