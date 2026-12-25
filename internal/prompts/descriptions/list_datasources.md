List Last9 datasources.

## When to use
Discover datasources when the exact name is unknown; skip if given or default.

## When not to use
- Grafana: `grafana_list_datasources`
- Signal presence: `get_workspace_overview`

## Pairs well with
- `prometheus_range_query`
- `prometheus_instant_query`
- `prometheus_label_values`
- `prometheus_labels`

## Output shape
Array of {name, is_default}.

## Known traps
Restart to refresh this list.
