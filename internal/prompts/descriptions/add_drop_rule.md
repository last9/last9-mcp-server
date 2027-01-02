Drop logs by metadata only. Use escaped `attributes[\"key\"]` or `resource.attributes[\"key\"]` keys with equals or not_equals. Each filter requires conjunction and. No message or Body content, regex, partial matches, numeric comparisons or OR.

Choose a unique name via get_drop_rules. On a timeout or connection error the create may or may not have been applied; check by name with get_drop_rules before retrying.
