Claim/release a firing alert (action ack default/unack). Copy IDs from `get_alerts`; severity+label_hash scopes an instance. Ack supports note and existing mute_until; plain acks do not expire. Use `patch_alert` to mute or unmute a rule.

Requires write scope. Self-ack is safe; owner/admin releases. Returns claim/released.
