Search recorded web browser sessions matching an ordered journey of 1–5 steps (`click`, `navigation`, `error`, `request`). Returns only metadata (`session_id`, `last_activity_ms`, `duration_ms`), matched step bounds (`kind`, `stream_id`, `timestamp_ms`, `offset_ms`), pagination state (`next_cursor`, `truncated`), and UI replay deeplinks (`url`); never returns raw rrweb payloads or DOM text.

Parameters:
- `application`, `environment` (required): exact app and environment scope.
- `from`, `to` (required): Unix seconds, increasing, max 30 days; `to` is exclusive on `last_activity_ms` and step `timestamp_ms`.
- `steps` (required): 1–5 ordered steps with `kind` (`click` | `navigation` | `error` | `request`) and optional `target`, `route`, `method`, `status_class`, `error_class` (max 128 bytes each; unanchored regexes rejected), and `within_ms` (max ms after previous step; nonnegative, max 30 days).
- `limit`: max sessions per page (default 50, max 200).
- `cursor`: pass returned `next_cursor` to fetch older pages.

Use `get_session_replay` to inspect full stream bounds for a returned `session_id`.