**Attached channels MUST be detached first (2 steps):** an attachment is a `scope=attached` row with non-empty `service_fqid` (match by name). While the channel has any, NEVER call `delete_notification_channel` alone — emit TWO steps in order:
1. `detach_notification_channel` with `attachment_id` = each attachment row's `id`
2. `delete_notification_channel` with channel_id (required, an integer such as 42) from scope=channels — never pass an attachment `id` as `channel_id`.
Channels without attachments, incl. global rows (empty `service_fqid`), need only step 2. Confirm with the user first. Requires delete scope. Never echo secrets. See `_meta.reference_url`.

To clean up, delete only channels whose created_via is last9-mcp (shown by get_notification_channels scope=channels). Delete others only when the user names that specific channel or explicitly says to include ones created elsewhere.