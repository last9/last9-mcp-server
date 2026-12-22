Edit an existing Loop without deleting and recreating it, preserving run history. Pass at least one of `name`, `description`, `params`, `throttle`, or `clear_throttle`. Lifecycle changes (`status`, `enabled`, `action_mode`) are never changed here — use `set_loop_lifecycle`.

- `loop_id`: (Required) Loop id from `list_loops` or `create_loop`.
- `name`: New display name (non-blank).
- `description`: New description text.
- `params`: Map of scalar overrides patched into the existing graph (e.g. `channel`, `cron`, `timezone`, `dashboard_id`, `email`, `promql`, `config.<key>`, or `<node_id>.<param>`). Unknown keys return the editable fields on the loop.
- `throttle`: `{key, window_minutes}` where `window_minutes` is 1–525600 minutes.
- `clear_throttle`: `true` to remove throttling (cannot be combined with `throttle`).
- `version`: Optional optimistic-concurrency version. Omitting it reads the current version first; on a 409 conflict, call `get_loop` and retry.