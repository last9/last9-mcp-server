List notification channels as TSV. Default attached returns attachment ids. service_fqid identifies the group, severity the routing and services legacy bindings. Unscoped rows are global. snoozed_until is UTC or “-”.

Use scope=channels for channel ids and effective send_resolved (null if unset). Ignore attachment defaults because resolve notifications follow the channel's own send_resolved. Destinations, headers and certificates are hidden.

## Pairs well with
	- `detach_notification_channel` (takes an attachment id from scope=attached)
	- `attach_notification_channel` (takes a channel id from scope=channels)
