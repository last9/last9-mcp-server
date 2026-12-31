Change a Loop's lifecycle: `status` (`draft`|`published`), `enabled`, `action_mode` (`simulated`|`live`). Omitted fields stay unchanged; pass at least one.

- `action_mode: "live"` asks the user via form elicitation (even with `confirm_live: true`), or refuses without it / with `--disable_elicitation` and links the Last9 UI. Ask the user first; live loops send real actions.
- `version` is optional; omitted reads the current version (`expectedVersion`) to block concurrent edits. On conflict, re-read with `get_loop` and retry.
- Validation errors list each failing node, field and message.

Order: `run_loop` (dry run) → publish → enable → live. Returns the summary with its new `version`.