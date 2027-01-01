One-call triage context for a firing alert.

## When to use
- Start here when investigating a firing alert from `get_alerts`. Provide `rule_id` or `rule_name` (and `service_name` when known).

## Returns
- Rule state and firing timeline, 2h pre-firing change events, correlated firing alerts, service/trace deviations, and `next_tools` drill-down pointers.