Create a daily alert-health Loop from template `daily-last9-alert-health-summary` as a disabled, simulated draft. Thin wrapper over `create_loop`.

Pass optional `name`, `params` (exact `required_params` from `list_loop_templates`), and `client_request_id`. Never invent Slack channels or recipients. Review with get_loop; do not enable or go live here.

Returns the same shape as `create_loop`: `loop_id`, status fields, `setup_gaps`, `next_steps`. On a timeout or connection error the create may or may not have been applied; check by name with get_loop before retrying.