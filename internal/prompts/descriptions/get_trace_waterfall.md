Inspect one trace's parent-child timing in milliseconds. Self-time removes overlapping direct children once, clipped to the parent. This establishes neither critical path nor cause.

Read `data.spans` for services and IDs. Use selected_span_id for attributes, events and links. Inspect evidence.warnings, partial, truncated and interpretation.evidence_quality. Missing children can inflate self_time_ms, so never attribute that time to the parent. If the selected span is missing, check returned IDs, environment and truncation. For an empty trace widen the window or verify the ID.

The warning “span list truncated to satisfy trace-evidence-sanitizer/v1 serialized-byte limit” also indicates missing spans. Values are redacted on the server under a per-org policy. Check evidence.sanitization and ask an org admin to adjust the policy rather than working around it. Set `region` to match trace discovery; defaults to configured region.
