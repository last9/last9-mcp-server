List notification channels as TSV. Default attached returns rows (`id` is the attachment id when `service_fqid` is non-empty; empty `service_fqid` is a global channel, not an attachment; channel ids are in scope=channels; detach each non-empty `service_fqid` row before deleting). service_fqid identifies the group, severity the routing and services legacy bindings. snoozed_until is UTC or “-”.

Use scope=channels for channel ids and effective send_resolved (null if unset). Ignore attachment defaults because resolve notifications follow the channel's own send_resolved. Destinations, headers and certificates are hidden.

## Pairs well with
	- `detach_notification_channel` (takes attachment id from scope=attached with non-empty service_fqid; required before deleting an attached channel)
	- `delete_notification_channel` (takes a channel id; refuses attached channels until detached via attachment id)
	- `attach_notification_channel` (takes a channel id from scope=channels)
