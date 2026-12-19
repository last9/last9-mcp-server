Copy alert_group_id, rule_id and rule_type from `get_alerts`; optionally scope one instance with severity and label_hash.

Hand off an existing claim. For an unowned alert verify IDs and call `acknowledge_alert` first. Requires current owner or admin with write scope. Choose exactly one active editor/admin by owner_email (preferred, case-insensitive) or owner_user_id. Last9 emails the new owner. Returns claim and _meta.reference_url.
