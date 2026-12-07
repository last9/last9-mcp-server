Start one run of a Loop. `dry_run` defaults to `true`: the graph is walked and every step reported without sending actions. Pass `dry_run: false` only when the user wants a real run; it then acts in the loop's `action_mode`.

`event` (optional object) is the trigger payload the run starts from, e.g. a sample alert; omit it to use the loop's default.

Returns `run_id`, `status`, `dry_run`, and `steps[]` of `{node_id, label, status, error, warning}`. Errors and warnings name setup gaps such as a disconnected connector or an unverified recipient; fix them, then dry-run again. Never returns secrets.