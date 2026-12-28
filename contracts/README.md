# Investigation contracts

These artifacts are the repository-neutral compatibility fixtures for ENG-1488.

- `investigation-evidence-v1.schema.json` defines the shared evidence envelope.
- `investigation-workflow-v1.schema.json` defines supervisor state and events.
- `feature-flags-v1.json` records rollout gates that exist and names the surface enforcing each. Nothing here reads it; it does not gate registration.
- `fixtures/` contains deterministic examples consumed by compatibility tests.
  - `evidence-trace-waterfall.json` is a verbatim copy of the trace service's golden waterfall response, sanitizer block included. `get_trace_waterfall` relays that response unchanged, and its tests use this file as the upstream body. Refresh it when the service's output changes, then refresh the `content_sha256` values in `workflow-cases-v1.json`.
  - `evidence-attribute-deviations-endpoint.json` is a verbatim copy of the deviations endpoint's example response. It is the shared artifact that keeps `get_trace_attribute_deviations`'s description honest; refresh it when the endpoint's response changes.
  - `evidence-trace-deviations.json` is a hand-written cross-surface seed, not producer output.

Compatibility rules:

1. Producers emit exact major versions `investigation-evidence/v1` and `investigation-workflow/v1`.
2. Consumers reject unknown major versions and ignore unknown optional fields within v1.
3. Times use RFC3339, windows are half-open `[start,end)`, and public durations use milliseconds.
4. `request.scope` takes one of two forms: `service_name` + `environment` for cohort analyses, or `trace_id` for trace-scoped analyses. A producer emits the form it was actually asked for and never invents the fields of the other.
5. Evidence is immutable. Workflow references use an evidence ID and SHA-256 content hash.
6. Events are append-only and strictly increase `sequence` within an investigation.
7. Partial, truncated, warning, limitation, and provenance metadata may not be discarded by adapters.

These schemas are additive foundations, not a production endpoint or supervisor implementation.

# MCP Events subscription contract

`mcp-event-subscriptions-v1.json` is the wire shape of `/mcp_event_subscriptions` shared with the API (ENG-3451): the create request and response, the list response, and the deliver request with its `409` for a replaced callback. `internal/last9api/mcpevents/contract_test.go` sends and decodes these bodies through the real client and fails if any field is dropped, added or renamed. Both repositories pin the file's SHA-256, so change it only together with the API. `authorization_context` matters most: the webhook dispatcher refuses every subscription the list returns without it. Only the list returns it; create does not. The API also returns `created_at` and `updated_at`, which this client ignores.

## Local sync check

The API repository keeps its own copy of `mcp-event-subscriptions-v1.json` in `api/testdata/mcp_events/` and pins its SHA-256, as `contract_test.go` does here. Its sync check, `bash .github/scripts/check_mcp_events_contract.sh` run from an API checkout (added in last9/last9#13387), takes every `mcp-event-subscriptions-v*.json` it holds, fetches the file of the same name from this repository's `main`, and fails unless the two copies match byte for byte. To check an unmerged edit here, point it at your working copy: `MCP_EVENTS_CONTRACT_BASE_URL=file:///path/to/last9-mcp-server/contracts bash .github/scripts/check_mcp_events_contract.sh`. Coding agents run that check locally while editing either copy (see `AGENTS.md` and the API repository's `api/CLAUDE.md`) instead of running a dedicated CI workflow.

## Changing the contract on purpose

Never edit an existing `-vN.json` in place: the sync check fails until both repositories match, and either side can ship in between. Add a new version and move both sides over in this order:

1. **Add `-v2` here.** Commit `contracts/mcp-event-subscriptions-v2.json` next to `-v1.json`, leaving `-v1.json` untouched. The sync check stays green because it only compares versions the API repository holds.
2. **Adopt `-v2` in the API.** Copy the file into the API repository, add API support and tests while keeping `-v1` working, pin the `-v2` SHA-256, and merge. The sync check now compares both versions.
3. **Switch this client to `-v2`.** In `internal/last9api/mcpevents/contract_test.go`, point `subscriptionContractPath` and `subscriptionContractSHA256` at `-v2.json` and set `subscriptionContractVersion` to `mcp-event-subscriptions/v2`, the file's `contract_version`. Update the client until `go test ./internal/last9api/mcpevents/` passes, then ship.
4. **Retire `-v1` in reverse order.** Remove the API repository's `-v1` copy first, so the sync check stops comparing it, then delete `contracts/mcp-event-subscriptions-v1.json` here.

## Fixing a sync-check failure

1. Read the diff and SHA-256 values the failing check prints; it names both files.
2. For accidental drift, make the out-of-date copy match the other byte for byte, update the pinned SHA-256 in the repository you changed, and re-run the check.
3. For an intentional wire change, revert the in-place edit and follow the versioned rollout above.
