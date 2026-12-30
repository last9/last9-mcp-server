Create once and keep `id`; attach via attach_notification_channel (group from get_alert_groups); edit in UI. Reuse existing channels via get_notification_channels scope=channels.

Email: work domains only (API rejects personal-provider addresses; personal-login orgs allow only admin). Requires editor/admin write scope. Never echo secrets, URLs, headers or certs.

On a timeout or connection error the create may or may not have been applied; check by name with get_notification_channels (scope=channels) before retrying.