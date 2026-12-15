List firing and recently fired alert instances from the configured or default datasource.

- state: `firing` or `normal` (fired during the window but resolved by the snapshot). Omit for both. Never send null or "all".
- limit: First N matching instances across rules in returned order (positive integer, default all).
- time_iso: Preferred RFC3339 snapshot time, at or before now with up to 5 seconds of clock skew.
- timestamp: Deprecated Unix seconds alias. For time_iso and timestamp, omit both only for a current-time snapshot.
- window: Seconds before the snapshot (1-3600, default 900).
- lookback_minutes: 1-60 minutes, used only without window.

## When to use
Alerts now or in any past interval up to 1 hour: always one call (default window 15 minutes).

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
Matches grouped by rule with group, state, severity and displayed/total counts. Claims identify the owner and who recorded the claim. Claim and optional mute times are Unix seconds shown in UTC.

## Known traps
Set time_iso to the interval end and window to its length in seconds. For example, between 09:00 and 09:45 UTC → `{"time_iso":"2026-01-05T09:45:00Z","window":2700}`.
