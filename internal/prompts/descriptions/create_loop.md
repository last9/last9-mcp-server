Create a Loop as a disabled, simulated draft. Prefer a template from `list_loop_templates`. Create once and keep the returned `loop_id`; never create another to change it.

1. Call `list_loop_templates` and copy a `slug` plus its exact `required_params` names.
2. Call `create_loop` with `template_slug` and `params` (mapped to API inputs). Optional `client_request_id` may be reused only to retry this create.
3. Review with get_loop. Dry-run and lifecycle changes are separate tools; this create never enables a loop or makes it live.

Job shortcuts: `create_alert_investigation_loop`, `create_dashboard_report_loop`, `create_alert_health_loop`.

Without `template_slug`, `name` is required and the loop graph is empty. Never invent Slack channels or recipients; missing params surface as `setup_gaps`.

Returns `loop_id`, `name`, `status`, `enabled`, `action_mode`, `setup_gaps`, `next_steps`. On a timeout or connection error the create may or may not have been applied; check by name with list_loops (query) before retrying.