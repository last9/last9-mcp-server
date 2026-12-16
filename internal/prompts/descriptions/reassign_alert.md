Copy alert_group_id, rule_id and rule_type from get_alerts.

Hand off a claim from `get_alerts`. For an unowned alert verify IDs and acknowledge_alert first. Requires current owner or admin with write scope. Choose exactly one active editor/admin by owner_email (preferred, case-insensitive) or owner_user_id.

Last9 does NOT notify the new owner. Tell the user to notify them. Returns claim and _meta.reference_url.
