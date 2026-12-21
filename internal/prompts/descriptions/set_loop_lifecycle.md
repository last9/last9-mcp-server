Change a Loop's lifecycle: publish or unpublish (`status`: `draft`|`published`), turn triggers on or off (`enabled`), and switch `action_mode` between `simulated` (actions recorded, not sent) and `live` (actions sent). Omitted fields stay unchanged; pass at least one.

- `action_mode: "live"` is refused unless `confirm_live: true` (default `false`). Ask the user first; a live loop sends real messages and tickets on every run.
- `version` is optional: when omitted the tool reads the current version (as `get_loop` does) and sends it as `expectedVersion`, so a concurrent edit is refused instead of overwritten. On a version conflict, re-read with `get_loop` and retry.
- A graph that fails validation returns each failing node, field and message; fix those nodes before publishing or enabling.

Typical order: `run_loop` (dry run) → publish → enable → live once the user confirms. Returns the updated loop summary with its new `version`.