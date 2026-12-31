Search recorded web sessions matching an ordered journey of 1–5 steps (`click`, `navigation`, `error`, `request`). Returns session metadata, matched step offsets, pagination state (`next_cursor`, `truncated`) and replay deeplinks (`url`); never raw rrweb payloads or DOM text.

- `application`, `environment`, `from`, `to`: required; Unix seconds, max 30 days, `to` exclusive.
- `steps`: `kind` plus optional `target`, `route`, `method`, `status_class`, `error_class` (max 128 bytes; literal text with at most one trailing `*`; no regex) and `within_ms` (step 2+ only; max ms after previous step).
- `limit` (default 50, max 200); `cursor`: pass `next_cursor` for the next page.

Use `get_session_replay` for stream bounds of a returned `session_id`, or (when available) `get_rum_errors`/`search_rum_sessions` to discover exact route/error names.