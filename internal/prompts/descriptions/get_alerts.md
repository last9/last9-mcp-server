`state`: `firing`/`normal`; omit for all (not null/`"all"`).
- time_iso: RFC3339 snapshot, at most 5s after now.
- timestamp: Deprecated Unix seconds; omit both times for current.
- window: Seconds; overrides lookback_minutes.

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
Rules with group, state, severity and displayed/total counts. Claims identify the owner and recorder. Claim and optional mute times are Unix seconds shown in UTC.

## Known traps
Use the interval end as time_iso and its seconds as window. Example, 09:00–09:45 UTC → `{"time_iso":"2026-01-05T09:45:00Z","window":2700}`.
