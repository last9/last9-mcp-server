List notification channels as TSV. Default attached returns attachment rows (`id` is the attachment id; channel ids are in scope=channels) and global rows (empty `service_fqid`, not attachments). Deleting a channel requires detaching each attachment `id` first; global-only channels delete directly. service_fqid identifies the group, severity the routing and services legacy bindings. snoozed_until is UTC or “-”.

Use scope=channels for channel ids and effective send_resolved (null if unset). Ignore attachment defaults because resolve notifications follow the channel's own send_resolved. Destinations, headers and certificates are hidden.

## Pairs well with
	- `detach_notification_channel` (takes an attachment id from scope=attached; required before deleting an attached channel)
	- `delete_notification_channel` (takes a channel id; refuses attached channels until detached via attachment id)
	- `attach_notification_channel` (takes a channel id from scope=channels)
