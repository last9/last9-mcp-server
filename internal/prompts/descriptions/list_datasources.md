List datasources.

## When to use
Find datasources when name is unknown; skip if named or default.

## When not to use
- Grafana: `grafana_list_datasources`
- Signal presence: `get_workspace_overview`

## Pairs well with
- `prometheus_range_query`
- `prometheus_instant_query`
- `prometheus_label_values`
- `prometheus_labels`

## Output shape
[{name, is_default}].

## Known traps
Cached until restart.
