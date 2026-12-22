Refine an existing Loop in place, keeping its `loop_id` and run history. Create a loop once with `create_loop` and keep its `loop_id`; never delete and recreate a loop to change it.

Pass at least one of `name`, `description`, `params`, `throttle` or `clear_throttle`. `params` patches scalar values in the existing graph; an unknown key returns the loop's editable fields. Lifecycle (`status`, `enabled`, `action_mode`) changes only through `set_loop_lifecycle`.

`version` defaults to the current one; on a version conflict, re-read with `get_loop` and retry. Returns the updated loop summary with its new `version`.