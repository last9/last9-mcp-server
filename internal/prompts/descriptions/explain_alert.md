One-call triage context for a firing alert.

## When to use
- Start here when investigating a firing alert from `get_alerts`. Provide `rule_id` or `rule_name` (and `service_name` when known).

## Parameters & defaults
- `env`: optional. When omitted, APM deviations and change events are unfiltered across environments, while trace attribute deviations default to `"prod"`.
- Time window: `start_time_iso`/`end_time_iso` take precedence over `lookback_minutes` (default 60m). Providing only `start_time_iso` sets `end_time_iso` to 60 minutes after `start_time_iso`.

## Returns
- Rule state and firing timeline, 2h pre-firing change events anchored to firing time, correlated firing alerts, service/trace deviations, `warnings` for any partial/failed probes, and `next_tools` drill-down pointers.
