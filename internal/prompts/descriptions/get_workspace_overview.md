Orient an open-ended investigation with one call.

## When to use
Recommended first call when a request names no service or tool. If it names a service, signal or tool: call its tool directly.

## When not to use
- Resolve ranges with `get_current_time`
- Per-service rates: `get_service_summary`
- Firing instances: `get_alerts`

## Pairs well with
- `get_service_summary`
- `list_rum_applications`
- `get_alerts`

## Output shape
Current time, environments, distinct services and RUM application count across environments, alert groups and firing instances over 15 minutes.

- `telemetry` reflects the last 60 minutes in the default scope. Still query the requested time range, index or datasource.

## Known traps
Failed probes return `null`, which means unknown. Check `errors` before interpreting `telemetry`. False means unseen in the default scope and window. Counts reflect token access across toolsets. Set `region` to probe outside the configured region.
