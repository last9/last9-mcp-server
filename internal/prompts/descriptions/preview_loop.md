Dry-run a starter template or unsaved Loop graph **without creating a draft** or saving runs.

Pass **either** `template_slug` (with optional `inputs`) **or** `graph`, never both. Optional `event` is the trigger payload; omit it for the starter's sample event. Optional `name` labels the preview run; omit it to use the starter's name, or "Unsaved loop" for a `graph`.

Returns `run_id`, `status`, `dry_run: true` and `steps[]` of `{node_id, label, status, error, warning, output_preview}`; `output_preview` is bounded and sanitized; `output_previews_truncated: true` means later previews were cut to fit; `steps_omitted` counts trailing steps left out. Use it to show a user what a Loop will do before `create_loop`.
