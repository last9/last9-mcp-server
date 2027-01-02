List label names in `labels` for a required PromQL match_query. Omit time bounds for unknown cadence. If a single named metric has no data in the default 60 minutes, the server retries over 4 days and reports the wider window. Explicit bounds disable retry.

Omit datasource for default. A typo may select the closest name. Ambiguous matches return candidates without querying.
