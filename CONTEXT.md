# Last9 MCP Server

Domain language for the Last9 Model Context Protocol server — tools that AI agents use to query Last9 observability data.

## Language

**Toolset**:
A named server-side subset of tools. Only tools in the selected toolset(s) appear in `tools/list`. Operators choose toolsets so clients do not pay description tokens for unused tools.
_Avoid_: pack, pack filter, soft suggestion, client-gateway mass tool disable (that is a host workaround, not a toolset)

**Served tool surface**:
The exact set of tools returned by `tools/list` for the current session/configuration — what clients and `dump-tools` observe.
_Avoid_: registered tools (internal registration may be larger than what is served)

**Toolset selection**:
How operators choose which toolsets are active. For this server, selection is CLI flags and/or environment variables only — not MCP initialize parameters. Unknown toolset names fail fast (startup / `dump-tools` error listing valid names).
_Avoid_: initialize-option toolsets (deferred); warn-and-ignore unknown names; silent fallback to `all`

**Default served surface**:
When no toolset selection is set, the served tool surface is **all** registered tools (today’s behavior). Smaller toolsets are opt-in.
_Avoid_: curated-default, investigate-default (those are explicit selections, not the unset case)

**Tool description**:
The always-served text on a tool in `tools/list`: a short firing blurb (what / when / returns) plus **critical rules** needed for correct calls. This is what every client pays tokens for.
_Avoid_: treating `_base.md` + appended instructions as “disclosure” — both still compose into the tool description today

**Critical rules**:
Must-follow constraints in the tool description without which agents invent invalid queries (e.g. logjson/trace DSL shape, units, no bare fields, no invented SQL). Remain on-tool even after progressive disclosure. Cross-cutting only — per-argument constraints belong on the input schema.
_Avoid_: burying these only in optional prompts/resources; dumping per-param docs into the tool description essay

**Parameter schema description**:
Per-argument guidance on the tool input schema (`jsonschema:` tags): ranges, enums, formats, defaults. Complements a short tool description.
_Avoid_: leaving schema fields undescribed after shortening the tool description

**Tool reference**:
Long DSL manuals, stage catalogs, and deep examples that used to bloat tool descriptions. Served as MCP **resources** (not in `tools/list`). Investigation **prompts** may use these resources; prompts are not the storage for the manual.
_Avoid_: stuffing manuals into the tool description; using prompts as a dump for reference docs

**Named toolsets** (v1):
Domain groups that partition the served tool surface: `logs`, `traces`, `metrics`, `alerts`, `dashboards`, `loops`, `profiles`, plus `all` and the composite `investigate` (`logs`+`traces`+`metrics`+`profiles`+discovery helpers+read-only `get_alert_coverage`, no dashboard/alert writes). Operators may combine domain toolsets.
_Avoid_: per-tool toggles as the primary UX; write-only toolset as a v1 requirement

**Description whales**:
The tools whose manuals dominate description tokens and undergo progressive disclosure together: `get_logs`, `get_traces`, and `get_service_logs`.
_Avoid_: treating every slightly long description as a whale; `get_service_traces` is not a whale by default

**Result envelope**:
How a query or read tool says its answer is incomplete: `partial` + `skipped` (stages or chunks that did not complete), `truncated` + `limit` (more matched, detected by fetching limit+1), `continuation` (where the tool paginates), `trimmed_items` (dropped to fit the response budget) and `hints` (next actions). Served only when non-empty: as the `l9_envelope` member of a JSON object payload, else as a trailing `envelope:` text block. Never mirrored into `structuredContent`, which would double the result's bytes. Built with `utils.EnvelopeToolResult`; tools migrate as they are touched.
_Avoid_: ad-hoc completeness keys inside the payload (`l9_result`); silent truncation

**Log pattern**:
A message template mined from log lines, with variables (ids, numbers, timestamps) replaced by `<*>`. Mined in the MCP server with a Drain-style miner over a bounded sample of lines, because the Last9 API has no log-pattern endpoint; counts are therefore within the sample. Move mining server-side if the API gains one. Prompts that triage an open service window (`on_call_runbook`, `diagnose_error_rate`) check pattern novelty before their first log search, and only on branches that search logs, since novelty samples two windows; prompts already anchored to one signal (an exception, a latency deviation, an attribute question) go straight to their targeted log query.
_Avoid_: reporting sampled pattern counts as total log volume; paging raw lines to find what changed

**Attribute discovery**:
Learning which log/trace field names exist for an org. Done via dedicated discovery tools (`get_log_attributes`, `get_log_attributes_for_pipeline`, and trace analogues) — not by injecting the full catalog into the tool description.
_Avoid_: `{{labels}}` full-catalog injection into served tool descriptions; attribute-name allowlists in descriptions

**Canonical tool snapshot**:
The `dump-tools` output with unset toolsets (`all` surface): the served `tools` array plus the `instructions` that `initialize` returns for the same toolsets. Eval harness and CI contract diffs use this. `dump-tools` also honors toolset selection.
_Avoid_: a separate hand-maintained tools.json that drifts from the server

**Net-new**:
A write against a resource that has no identity yet. The only legal tool is the pair's create tool (e.g. `create_dashboard`). Valid even if the agent never listed existing resources.
_Avoid_: treating “create” as the way to add a panel; requiring `list_dashboards` before the first create

**Refine**:
A write against a resource whose id is already known (returned this turn, or known earlier). The only legal tools are the pair's update tools (e.g. `patch_dashboard` with that id for panel edits, `update_dashboard` to restructure most of it). Panel/layout/query edits in the same turn are refine, not net-new.
_Avoid_: a second `create_dashboard` to “fix” or trim panels; upsert as a single tool (HITL must distinguish new vs mutate)

**Write pair**:
A `(create_*, update_*)` couple for one resource kind. Today: dashboard. A future alert pair or `patch_*` sibling belongs on the same pair, not as a merged upsert.
_Avoid_: one-shot writes that have no update (`add_drop_rule`); snapshot tools (no create on the MCP surface)

## Decisions recorded

- ENG-1510 — toolsets hard-filter `tools/list`; whale manuals move to MCP resources
- ENG-1489 — the aggregate description-token gate (`TestDescriptionTokenBudgets`, `all` ≤ ~12k / `investigate` ≤ ~10k via chars/4) was **deliberately removed**, not lost. A chars/4 ceiling on the summed surface fails whenever a correct description grows, and correctness of a description outranks its size: a wrong unit or a stale warning string changes model behavior, while a few hundred extra chars do not. Per-tool size stays bounded by whale progressive disclosure, toolset filtering, and reference resources. There is deliberately no aggregate ceiling — a description-heavy change is reviewed on whether every claim is true and load-bearing, not against a number.
- ENG-1735 — the dashboard **write pair** stays two tools; no upsert. Datadog collapses create+update into one `upsert_datadog_dashboard` (id present = update), but HITL approval cards must distinguish "creates a new dashboard" from "mutates an existing one", and an upsert makes those the same card. **Net-new** vs **refine** is steered by description copy plus a post-create result nudge, not by a server-side block on a second create — soft steer first, because a hard block would break a turn that legitimately needs two dashboards. `list_dashboards` before the first create is deliberately not required.

## Flagged ambiguities

None yet.

## Example dialogue

Dev: An automation host is paying tens of thousands of tokens just to list tools.  
Expert: Put them on the **investigate** toolset so the **served tool surface** drops. Unset still means **default served surface** = all.  
Dev: And we still need get_logs to stop inventing SQL.  
Expert: Keep **critical rules** in the **tool description**; move the DSL manual to **tool reference**.  
Dev: Where does the logjson manual go?  
Expert: A **tool reference** resource. Keep **critical rules** on the **tool description**; put ranges on the **parameter schema description**.  
Dev: Is get_service_logs a whale too?  
Expert: Yes — with get_logs and get_traces it's in the **description whales** set.  
Dev: What if someone typos the toolset name?  
Expert: **Toolset selection** fails fast — don't silently serve the wrong surface.
