Required name, type and destination (Slack webhook or channel ID, MS Teams webhook URL or app channel ID like 19:...@thread.tacv2, PagerDuty routing key, Opsgenie key, email or webhook URL).

Create once and keep the returned id. To route alerts use attach_notification_channel with a group from get_alert_groups. Edit in the UI. Reuse existing name/type or destination matches via get_notification_channels scope=channels.

Use work addresses on any domain. The API rejects personal-provider addresses. Personal-login organizations accept only the admin address. Requires editor/admin write scope. Never repeat secrets, URLs, headers or certificates. Returns id, name, type, send_resolved and `_meta.reference_url`.

On a timeout or connection error the create may or may not have been applied; check by name with get_notification_channels (scope=channels) before retrying.