Before querying a `trace_*` metric, pass its bare name. These per-minute gauges give wrong results with rate, histogram_quantile or sum_over_time(...)/300.

For service_recipe use recommended_query, respect unit and forbidden_functions, add scope labels and replace {duration} in list queries with minutes. Identify legacy_heuristic as a fallback example. Uncovered means no recipe.
