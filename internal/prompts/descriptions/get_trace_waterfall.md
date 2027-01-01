Inspect a trace's parent-child timing (ms). Self-time subtracts overlapping direct children once, clipped to parent; it proves neither critical path nor cause.

Read `data.spans` for IDs; use `selected_span_id` for attributes, events, links. Check `evidence.warnings`, `partial`, `truncated`, `interpretation.evidence_quality` (missing children inflate `self_time_ms`). If empty/missing, check IDs, `environment`, truncation, or widen window.

`span list truncated to satisfy trace-evidence-sanitizer/v1 serialized-byte limit` means spans are missing (`evidence.sanitization` `{"kind":"serialized_spans","count":N}`). Unsupported/partial/truncated/`insufficient` evidence is terminal: report it, never rebuild. Values are redacted on the server under a per-org policy; ask an org admin to adjust the policy rather than working around it. `region` defaults to configured.
