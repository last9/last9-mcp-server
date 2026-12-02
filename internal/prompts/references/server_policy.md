# Last9 server policy

Start with `get_workspace_overview` when a request names no service or tool. It reports the last hour only, so an absent signal does not prove that older or differently scoped data is absent. Use `get_current_time` for relative dates.

Discover service, environment, attribute, metric, label, datasource and dashboard names before querying. Reuse exact discovered values. Prefer service-scoped and computed tools over raw log, trace or PromQL queries.

For raw queries, put the time window in the tool's time arguments, never in a pipeline `Timestamp` filter. Read the tool's referenced query manual before building a non-trivial query. After parsing logs, address extracted fields as `attributes['name']`, not bare names.

Before writes, use the available validation or preview tool. Create an object once, retain its id and refine it with an update or patch tool. Confirm before overwriting, deleting, dropping or remapping data. Alert rules are created disabled and should be enabled only after validation.
