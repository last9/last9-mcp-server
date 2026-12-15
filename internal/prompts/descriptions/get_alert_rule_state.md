Gets the historical firing state of alert rules over a time range, grouped by rule_id: 1 if firing, 0 otherwise, at each step.

Required (no default window; for "since T" use start_time=T, end_time=now):
- start_time: start of the range (inclusive), Unix epoch seconds (e.g. 1718000000) or RFC3339 (e.g. 2024-06-10T06:13:20Z); epoch ms, µs and ns are converted
- end_time: end of the range (inclusive), same formats
- step: seconds between samples

Optional filters (omit to include all matching rules):
- rule_id: Exact rule ID from `get_alert_config` or `get_alerts`. Selects that rule from each sample after the other filters apply.
- alert_group_id: Filter by alert group ID
- rule_name: Regex filter on rule name
- alert_group_name: Regex filter on alert group name
- label_filters: exact matches, comma-separated key=value, e.g. `cluster=prod,env=staging`. No regex, negation or a|b: one call per value.
- state: Filter by state (e.g. firing)

A rule absent from a sample is reported as is_firing=0: "not observed as firing", not a confirmed normal state.
Samples = floor((end_time - start_time) / step) + 1, at most 100. Each is one upstream call for the state at its timestamp
(lookback min(step, 3600) s), so a firing between two samples is missed: for "did it fire", use the smallest
allowed step, floor((end_time - start_time) / 100) + 1, and split longer ranges. The call gives up after 60s with retry guidance.

## When to use
Whether alert rules were firing at each step of a past range.

## When not to use
- Alerts firing now: `get_alerts`
- Rule configuration: `get_alert_config`

## Pairs well with
- `get_current_time` (epoch bounds)
- `get_alert_config` (rule ids and names)

## Output shape
JSON map of rule_id to `[{timestamp, is_firing}]`.
If a rule_id, alert_group_id, rule_name or alert_group_name filter matches no rules across all samples, returns a tool error with recovery guidance. This does not prove the group or rule is nonexistent. Without these filters, no matches returns `{}`.

## Known traps
`start_time` and `end_time` are absolute times, never durations or offsets like `now-1h`; values before 2000 are rejected. Keep end_time at or before now: a call is rejected before polling if any sample (start_time + n·step) lands after now. At most 100 samples per call; fewer samples answer faster.
