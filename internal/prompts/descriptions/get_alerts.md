`state`: `firing`/`normal`; omit for all, never null/`"all"`.
- time_iso: Preferred RFC3339 at/before now; up to 5 seconds of clock skew. For time_iso and timestamp, omit both only for a current-time snapshot.
- timestamp: Deprecated Unix seconds alias.
- window: Seconds; overrides lookback_minutes.

## When to use
Alerts now or in any past interval up to 1 hour: always one call (default window 15 minutes). Use explicit dates directly.

## When not to use
- For a single snapshot longer than 1 hour, do not call `get_alerts`. Always explain the 3600-second limit instead of shortening or splitting the interval.
- Sampled firing history: `get_alert_rule_state`
- Rule definitions: `get_alert_config`
- Firing count: `get_workspace_overview`

## Pairs well with
- `get_alert_config`
- `get_entity_alert_rules`
- `get_current_time`

## Output shape
Rules and counts; times are Unix seconds UTC. claim_summary reports claim coverage; claims include owner, note and optional UTC expiry/mute times.

## Known traps
Example: between 09:00 and 09:45 UTC → `{"time_iso":"2026-01-05T09:45:00Z","window":2700}`.
