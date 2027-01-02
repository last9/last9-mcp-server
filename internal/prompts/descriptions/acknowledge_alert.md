Claim (ack) or release (unack) a firing alert. Copy IDs from `get_alerts`; severity+label_hash scopes an instance. Plain acks do not expire. Mute rules via `patch_alert`.

Requires write scope. Self-ack is safe; owner/admin releases. Returns claim/released.
