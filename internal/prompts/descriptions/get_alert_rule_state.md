Required `start_time` and `end_time` (inclusive RFC3339 or Unix seconds). Filter by rule, group, state or labels.

Absolute bounds (2000 through now), never null. One call per exact label value.

At most 100 samples; finer steps are coarsened. Optional step defaults to ~25 samples, at most 3600s apart unless the cap needs more. For “did it fire” use step = floor((end_time - start_time) / 100) + 1 seconds and split long ranges. Lookback min(step, 3600); firings between samples can be missed. After 60s, returns fetched samples with a partial-result Note, or an error if none.

## When to use
Past firing state at each step.

## When not to use
- Current alerts: `get_alerts`
- Configuration: `get_alert_config`

## Pairs well with
- `get_current_time`
- `get_alert_config`

## Output shape
rule_id to [{timestamp, is_firing}]. No matches gives {}. Notes flag adjustments.

## Known traps
1 means firing. 0 means unobserved, including missing rules. Never infer normal state or nonexistence.
