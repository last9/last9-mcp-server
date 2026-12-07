Create a Loop (automation) as a disabled, simulated draft. Create once and keep the returned `loop_id`; never create another to change it.

1. `list_loop_templates`: copy a `slug` and its exact input names.
2. `create_loop` with `template_slug`, `inputs` and a new `client_request_id` (reuse it only to retry this create).
3. run_loop with `dry_run: true`.
4. set_loop_lifecycle to go live, only after the user confirms.

Examples: `{"template_slug": "investigate-last9-alert"}`, `{"template_slug": "daily-last9-dashboard-report", "inputs": {"dashboardId": "<id>"}}`, `{"template_slug": "daily-last9-alert-health-summary"}`.

Without `template_slug`, `name` is required and the loop is empty. Status and mode are fixed; this tool never enables a loop or makes it live.

Returns `loop_id`, `name`, `status`, `enabled`, `action_mode`, `setup_gaps`, `next_step`. Errors name the fix (input names, setup, permissions).