Claim/release a firing alert (action ack default/unack). Copy IDs from `get_alerts`; severity+label_hash scopes an instance. Ack supports note, existing mute_until, or mute_duration_minutes; plain acks do not expire. Unack removes an ack mute.

Requires write scope. Self-ack is safe; owner/admin releases. Returns claim/released.
