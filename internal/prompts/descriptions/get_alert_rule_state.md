Required `start_time` and `end_time` (inclusive RFC3339 or Unix seconds). Optional `step` (seconds; defaults to ~25 samples across the window, min 60s). Filter by rule_id, alert_group_id, regexes rule_name and alert_group_name, state or label_filters (comma-separated key=value).

Use absolute inclusive bounds (2000 through now), never null. One call per exact label value.

At most 100 samples; finer steps are coarsened automatically with a note. Lookback min(step, 3600) seconds. Timeout 60s.

## When to use
Past firing state at each step.

## When not to use
- Current alerts: `get_alerts`
- Configuration: `get_alert_config`

## Pairs well with
- `get_current_time`
- `get_alert_config`

## Output shape
rule_id to [{timestamp, is_firing}]. No matches returns {} (with a note for rule/group id or name filters). Partial timeouts return fetched samples with a note.

## Known traps
1 means firing. 0 means unobserved, including missing rules. Samples can miss firings between steps. Never infer normal state or nonexistence.
