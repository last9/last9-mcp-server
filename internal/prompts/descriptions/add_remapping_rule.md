Required: rule_type, name, remap_keys, target_attribute.
- `logs_extract` (JSON keys or named-capture regex): `extract_type` (`json`/`pattern`), `target_attribute` (`log_attributes`/`resource_attributes`), e.g. `{"rule_type":"logs_extract","extract_type":"json","name":"lvl","remap_keys":["level"],"target_attribute":"log_attributes"}`. Optional `preconditions` (`attributes["k"]`/`resource.attributes["k"]`, `equals`/`not_equals`/`like`). Upsert overwrites, insert preserves.
- `logs_map` (`service`/`severity`/`resource_deployment.environment`) & `traces_map` (`service`): one rule/target, `remap_keys` attribute paths (e.g. `["attributes[\"app\"]"]`); omit extract_type, action, prefix, preconditions.

Check `get_remapping_rules` for unique name by rule_type; discover fields first.

On a timeout or connection error the create may or may not have been applied; check by name with get_remapping_rules before retrying.

## Pairs well with

- `get_log_attributes`: maps/preconditions.
- `get_trace_attributes`: traces_map.
- `get_logs`: sample bodies for logs_extract.
