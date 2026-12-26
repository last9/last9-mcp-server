Required `start_time` and `end_time`; set `step` (seconds) too. Filter by rule_id, alert_group_id, regexes rule_name and alert_group_name, state or label_filters (comma-separated key=value).

Absolute bounds (2000 through now), never null. One call per exact label value.

At most 100 samples; finer steps are coarsened. For “did it fire” use step = floor((end_time - start_time) / 100) + 1 and split long ranges. Lookback min(step, 3600). After 60s: partial samples with a Note, or an error if none.

## When to use
Past firing state at each step.

## When not to use
- Current alerts: `get_alerts`
- Configuration: `get_alert_config`

## Pairs well with
- `get_current_time`
- `get_alert_config`

## Output shape
rule_id to [{timestamp, is_firing}]. No matches gives {}. Notes flag adjustments and gaps.

## Known traps
1 means firing. 0 means unobserved, including missing rules. Samples can miss firings between steps. Default step: ~25 samples, more for long ranges. Never infer normal state or nonexistence.
