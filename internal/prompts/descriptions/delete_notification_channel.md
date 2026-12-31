**Attached channels MUST be detached first (2 steps):** `delete_notification_channel` ALWAYS fails while the channel has any `scope=attached` row. When a `scope=attached` row exists (it has both attachment `id` and `channel_id`), NEVER call `delete_notification_channel` alone — emit TWO steps in order:
1. `detach_notification_channel` with `attachment_id` = the attachment row's `id`
2. `delete_notification_channel` with channel_id (required, an integer such as 42) — never pass the attachment `id` as `channel_id`.
Unattached channels (no `scope=attached` rows) need only step 2. Confirm with the user first. Requires delete scope. Never echo secrets. See `_meta.reference_url`.

To clean up, delete only channels whose created_via is last9-mcp (shown by get_notification_channels scope=channels). Delete others only when the user names that specific channel or explicitly says to include ones created elsewhere.