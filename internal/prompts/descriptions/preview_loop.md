Dry-run a starter template or unsaved Loop graph **without creating a draft** or persisting any run rows.

Pass **either** `template_slug` (with optional `inputs`) **or** `graph`, never both. `inputs` requires `template_slug`. `event` (optional object) supplies the trigger payload; omit it to use the starter's default sample event.

Returns `run_id`, `status`, `dry_run: true`, and `steps[]` of `{node_id, label, status, error, warning, output_preview}` where `output_preview` is bounded and sanitized. Use this to show a user what a Loop will do before calling `create_loop`.
