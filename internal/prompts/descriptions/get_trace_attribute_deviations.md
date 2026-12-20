Find trace attributes behind a service latency spike or error surge.

`latency` and `errors` split spans within the same target window. Only `time` compares separate target and baseline windows (equal, non-overlapping). Only latency requires positive latency_threshold_ms.

Discover fields with get_trace_attributes_for_pipeline. Preserve scores, units, quality, warnings and partial errors. Correlation never establishes cause.

`candidate_limit_reached` means discovery filled its bounded attribute budget; name candidates to widen it. `minimum_cohort_size_not_met` means nothing is ranked. `attribute_value_limit_reached` drops an attribute whose exclusion is `distinct_value_limit_exceeded`. Policy exclusions use `sensitive_or_high_cardinality_policy`.

Use `get_apm_service_deviations` for operations. See `last9://reference/tool_recipes` before interpreting cohorts. Set `region` to match trace attribute discovery; defaults to configured region.
