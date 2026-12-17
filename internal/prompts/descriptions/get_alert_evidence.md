Attribute a firing alert episode to the ranked dimensions (such as `span_name`, `http_status_code`, `http_method`, `net_peer_name`, `exception_type`) that contributed most during its evaluation window, plus scoped log and trace search filters. Read-only and viewer-accessible.

Use this tool before writing manual PromQL breakdowns when investigating a firing alert. Copy `entity_id`, `rule_id`, and `labelset` (the firing instance's `annotations`) from `get_alerts` — do not guess or synthesize `labelset`.

Parameters:
- `entity_id` (Required): Entity UUID (`entity_id`) of the alert group from `get_alerts`.
- `rule_id` (Required): Alert rule UUID (`rule_id`) from `get_alerts`.
- `labelset` (Required): Firing labelset map (for example `{"service_name": "checkout", "env": "prod"}`) from the alert instance's `annotations`. Pass `{}` only if the firing alert has no annotations.
- `from` (Required): Window start in Unix seconds.
- `to` (Required): Window end in Unix seconds (must be after `from`; max 7-day window).

Output shape: returns `evidence` (`dimensions` with `unit`, `value`, `magnitude`, `rank_score`, optional `volume_share`, `value_query`, and `provenance`; `dropped` with per-dimension failure reasons; or `reason: "dimension_map_miss"` when the indicator has no declared mapping), `pointers`, and `related_searches` (pre-scoped log and trace pipelines for the episode window). On `dimension_map_miss`, pivot to `related_searches` with `get_logs` / `get_traces` or inspect the rule's KPI instead of guessing.

## Pairs well with
- `get_alerts` (source of `entity_id`, `rule_id`, `labelset`, and firing timestamps)
- `get_logs` (follow `related_searches` log filters for the episode window)
- `get_traces` (follow `related_searches` trace filters for the episode window)