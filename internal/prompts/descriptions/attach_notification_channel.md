Pass alert_group_id, channel_id and severity (breach, threat or both).

Route an existing channel (get_notification_channels scope=channels) to a group from get_alert_groups. Requires editor/admin write scope. Reattach after delivery settings change. Never repeat secrets.

Both severities create separate attachments. On partial failure retry the named severity only. Repeating is safe. Use returned attachment IDs with detach_notification_channel. Link in `_meta.reference_url`.