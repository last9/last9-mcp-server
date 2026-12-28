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

`mcp-event-subscriptions-v1.json` is the wire shape of `/mcp_event_subscriptions` shared with the API (ENG-3451): the create request and response, the list response, and the deliver request with its `409` for a replaced callback. `internal/last9api/mcpevents/contract_test.go` sends and decodes these bodies through the real client and fails if any field is dropped, added or renamed. Both repositories pin the file's SHA-256, so change it only together with the API. `authorization_context` matters most: the webhook dispatcher refuses every subscription the list returns without it. Only the list returns it; create does not. `next_retry_at` is optional: while it is in the future the subscription is in delivery backoff, so the dispatcher skips it, and the API refuses deliveries with `429`. The API also returns `created_at` and `updated_at`, which this client ignores.
