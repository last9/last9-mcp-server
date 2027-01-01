Compare a service's profiling hot spots between a baseline window and a comparison window (for example before and after a deployment). Returns per-function self-sample and percentage-point shifts ranked by largest change.

Requires `baseline_start_time_iso`, `baseline_end_time_iso`, `comparison_start_time_iso`, and `comparison_end_time_iso`. Supports `cpu`, `alloc`, `wall`, `lock`, and `heap` profile types.
