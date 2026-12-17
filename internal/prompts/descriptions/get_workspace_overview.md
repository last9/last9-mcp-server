Orient.

## When to use
No target: call first. Target: use its tool.

## When not to use
- `get_current_time`
- `get_service_summary`
- `get_alerts`

## Pairs well with
- `get_service_summary`
- `get_alerts`

## Output shape
- `telemetry`: 60 minutes, default scope; still query the requested time range, index or datasource.

## Known traps
Failures: `null`/unknown with `errors`. False: unseen in the default scope/window.