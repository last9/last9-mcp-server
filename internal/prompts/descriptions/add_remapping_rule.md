Required rule_type, name, remap_keys (ordered sources) and target_attribute. logs_extract needs extract_type (json or pattern) and targets log_attributes or resource_attributes. logs_map targets service, severity or resource_deployment.environment. traces_map targets service. For maps use attribute paths in remap_keys, e.g. `["attributes[\"app\"]"]`.

Transform data before storage. Check `get_remapping_rules` for a unique name by rule_type. Discover actual fields first.

- logs_extract takes plain JSON body keys or one regex with named captures. Scope to one precondition when possible to limit ingest delay. Use attributes["k"] or resource.attributes["k"] with equals (default), not_equals or like (regex). Upsert overwrites, insert preserves.
- logs_map and traces_map need one rule per target. First nonempty path wins. Omit extract_type, action, prefix and preconditions.

On a timeout or connection error the create may or may not have been applied; check by name with get_remapping_rules before retrying.

## Pairs well with

- `get_log_attributes`: real log attribute paths for logs_map remap_keys and logs_extract preconditions.
- `get_trace_attributes`: real trace attribute paths for traces_map remap_keys.
- `get_logs`: sample log bodies, to find JSON field names or craft a pattern regex for logs_extract.
