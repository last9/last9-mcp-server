List alert instances. Set state to `firing` or `normal` (resolved by the snapshot). Omit state for all. Never send null or "all". Use limit for the first N matches.
- time_iso: Preferred RFC3339 snapshot at or before now with up to 5 seconds of clock skew.
- timestamp: Deprecated Unix seconds alias. For time_iso and timestamp, omit both only for a current-time snapshot.
- window: Seconds, overrides lookback_minutes.

## When to use
Alerts now or in any past interval up to 1 hour: always one call (default window 15 minutes). For explicit dates use the given interval directly.

## When not to use
- For a single snapshot longer than 1 hour, do not call `get_alerts`. Always explain the 3600-second limit instead of shortening or splitting the interval.
- Sampled firing history by rule or time step: `get_alert_rule_state`
- Rule definitions: `get_alert_config`
- Firing count only: `get_workspace_overview`

## Pairs well with
- `get_alert_config` for rule details
- `get_entity_alert_rules` for PromQL
- `get_current_time` for evaluation time

## Output shape
Matches grouped by rule with group, state, severity and displayed/total counts. A claim_summary reports fully, partly or unacknowledged instance totals; rule and instance claims include owner, note and optional expiry or mute times in UTC.

## Known traps
Set time_iso to the interval end and window to its length in seconds. For example, between 09:00 and 09:45 UTC → `{"time_iso":"2026-01-05T09:45:00Z","window":2700}`.
