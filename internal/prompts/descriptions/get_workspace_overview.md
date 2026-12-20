## When to use
Recommended first call when a request names no service or tool. If it names a service, signal or tool: call its tool directly.

## When not to use
- `get_current_time`
- `get_service_summary`
- `get_alerts`

## Pairs well with
- `get_service_summary`
- `list_rum_applications`
- `get_alerts`

## Output shape
Counts include RUM apps and 15m alerts.

- `telemetry`: 60m default scope; query the requested time range, index or datasource.

## Known traps
Failed probes return `null`, which means unknown. Check `errors`. False means unseen in the default scope/window. Counts reflect token access. Set `region` to probe outside the configured region.