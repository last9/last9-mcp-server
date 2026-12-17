Read-only preview before approval. Supply an unsaved dashboard or id plus ordered ops. Saved panel IDs must be distinct and nonempty. Only PromQL and LogJSON execute. Variable defaults follow selected, available then built-in values. Intervals default to 1 minute, rate intervals to 5.

Inspect validation, definition_error, panel status (ok, empty, error) and diff. Removed indices refer to the original. Check `locked:false` or `dashboard is locked`. Omission means unknown. Saved results may differ.

Limits are 24h, 50 panels, 100 queries, 100 ops, 65536 JSON bytes each for input, candidate and resolved queries, 60 seconds execution and 262144 bytes per report. Check truncated for samples beyond 3 or 1024 bytes per target.
