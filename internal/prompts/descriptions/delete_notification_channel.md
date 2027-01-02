**Attached channels MUST be detached first (2 steps):** `delete_notification_channel` fails while any `scope=attached` row has a `service_fqid` other than `-` (an attachment row). For channels with attachment rows (match by name), NEVER call `delete_notification_channel` alone — emit TWO steps in order:
1. `detach_notification_channel` with `attachment_id` = each attachment row's `id`
2. `delete_notification_channel` with channel_id (required, an integer such as 42) from scope=channels — never pass an attachment `id`.
Global-only/unattached channels (no attachment rows; global rows show `service_fqid` `-`) need only step 2. Confirm first. Requires delete scope. Never echo secrets. See `_meta.reference_url`.

To clean up, delete only channels whose created_via is last9-mcp (shown by get_notification_channels scope=channels). Delete others only when the user names that specific channel or explicitly says to include ones created elsewhere.