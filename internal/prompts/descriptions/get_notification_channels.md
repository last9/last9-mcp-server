List channels as TSV. Default attached shows attachment IDs, service_fqid (group), severity, legacy services and snoozed_until (UTC or “-”). Unscoped rows are global.

Use scope=channels for channel IDs and effective send_resolved (null if unset). On attachments, resolve notifications follow the channel's own send_resolved. Destinations, headers and certificates are hidden.

timezone_source shows inheritance. include_organization reads the default. preview_timezone shows sample firing, repeat and recovery times without sending. scope=channels adds organization change impact.

## Pairs well with
	- `detach_notification_channel` (takes an attachment id from scope=attached)
	- `attach_notification_channel` (takes a channel id from scope=channels)
