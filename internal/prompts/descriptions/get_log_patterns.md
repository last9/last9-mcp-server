During triage rank one service's message templates instead of paging raw lines (variables become `<*>`). Drill into a sample with get_service_logs or get_logs. Compare windows with get_emerging_log_patterns.

For constant Body use message_field_hint to choose message_field, e.g. attributes['message']. Empty values fall back to Body. Templates and samples are cut at 500 characters. `other` counts templates beyond top_n.

Counts, severity and first/last sightings cover sampled lines only. Searches run newest first in hourly chunks up to 24 requests or sample_size. Failed search chunks return a tool error. A truncated or capped search still returns patterns, but the sample holds only the window's newest lines. Report sample shares only. An empty `patterns` list with `sample_limit_reached` true is not proof of an empty window. Narrow or retry. Do not invent findings. With logs_truncated the total is a lower bound. Only an uncapped empty search establishes no matches.
