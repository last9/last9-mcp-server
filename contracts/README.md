# Investigation contracts

These artifacts are the repository-neutral compatibility fixtures for ENG-1488.

- `investigation-evidence-v1.schema.json` defines the shared evidence envelope. `contracts.go` embeds it, and both trace evidence tools validate every relayed body against it.
- `trace-attribute-deviations-v1.schema.json` defines the `data` section of `trace-attribute-deviations/v1` evidence: every ranked deviation carries the fields the trace service always emits. `contracts.go` embeds it, and `get_trace_attribute_deviations` requires every relayed body's `data` to satisfy it.
- `trace-waterfall-v1.schema.json` defines what `trace-waterfall/v1` evidence adds to the shared envelope: `data`, the `evidence` span counts and `sanitization`, and the `sanitizer` attestation. `contracts.go` embeds it, and `get_trace_waterfall` requires every relayed body to satisfy it. The span arrays (and `summary.root_span_ids`) may be `null` only when `evidence.returned_spans` is 0, which is how the service encodes a trace with no spans; such a body must then carry `interpretation.evidence_quality: insufficient` and `claim_type: observation`, as the service emits it.
- `investigation-workflow-v1.schema.json` defines supervisor state and events.
- `feature-flags-v1.json` records rollout gates that exist and names the surface enforcing each. Nothing here reads it; it does not gate registration.
- `fixtures/` contains deterministic examples consumed by compatibility tests.
  - `evidence-trace-waterfall.json` is a verbatim copy of the trace service's golden waterfall response, sanitizer block included. `get_trace_waterfall` relays that response unchanged, and its tests use this file as the upstream body. Refresh it when the service's output changes, then refresh the `content_sha256` values in `workflow-cases-v1.json`.
  - `evidence-attribute-deviations-endpoint.json` is a verbatim copy of the deviations endpoint's example response. It is the shared artifact that keeps `get_trace_attribute_deviations`'s description honest; refresh it when the endpoint's response changes.
  - `evidence-trace-deviations.json` is the workflow copy of the exact U1 endpoint golden response in `evidence-attribute-deviations-endpoint.json`; contract tests require byte identity before refreshing its workflow hash.

Compatibility rules:

1. Producers emit exact major versions `investigation-evidence/v1` and `investigation-workflow/v1`.
2. Consumers reject unknown major versions and ignore unknown optional fields within v1.
3. Times use RFC3339, windows are half-open `[start,end)`, and public durations use milliseconds.
4. `request.scope` takes one of two forms: `service_name` + `environment` for cohort analyses, or `trace_id` for trace-scoped analyses. A producer emits the form it was actually asked for and never invents the fields of the other.
5. Evidence is immutable. Workflow references use an evidence ID and SHA-256 content hash.
6. Events are append-only and strictly increase `sequence` within an investigation.
7. Partial, truncated, warning, limitation, and provenance metadata may not be discarded by adapters.
8. `get_trace_attribute_deviations` accepts only evidence whose `data` satisfies `trace-attribute-deviations-v1.schema.json`, and preserves the validated endpoint bytes exactly in text content and exposes the same bytes as `json.RawMessage` structured content. Unknown additive v1 fields survive unchanged; unsupported versions and responses above five deviations fail closed.
9. `get_trace_waterfall` accepts only service-produced evidence attested by `trace-evidence-sanitizer/v1` that satisfies `trace-waterfall-v1.schema.json`, then relays those exact bytes as text and `json.RawMessage` structured content. The service's organization-specific redaction and truncation policy is authoritative. The MCP read is capped at 524288 bytes; an oversized response fails closed with guidance to lower `max_spans` or omit `selected_span_id`.

These schemas are additive foundations, not a production endpoint or supervisor implementation.

# MCP Events subscription contract

`mcp-event-subscriptions-v1.json` is the wire shape of `/mcp_event_subscriptions` shared with the API (ENG-3451): the create request and response, the list response, and the deliver request with its `409` for a replaced callback. `internal/last9api/mcpevents/contract_test.go` sends and decodes these bodies through the real client and fails if any field is dropped, added or renamed. Both repositories pin the file's SHA-256, so change it only together with the API. `authorization_context` matters most: the webhook dispatcher refuses every subscription the list returns without it. Only the list returns it; create does not. `next_retry_at` is optional: while it is in the future the subscription is in delivery backoff, so the dispatcher skips it, and the API refuses deliveries with `429`. The API also returns `created_at` and `updated_at`, which this client ignores.

## Local sync check

The API repository keeps its own copy of every `mcp-event-subscriptions-v*.json` and pins its SHA-256, as `contract_test.go` does here. Its sync check compares each copy it holds with the file of the same name on this repository's `main`, or with your working copy for an unmerged edit, and fails unless the two match byte for byte. The API repository's coding instructions document the command. Coding agents run it locally while editing either copy instead of running a dedicated CI workflow.

## Changing the contract on purpose

An additive change may go into the current `-vN.json` in place: a new optional field (such as `next_retry_at`) or a new call section (such as `test_subscription`) that the API already serves. Ship it in the same PR as the client support and its `contract_test.go` assertions, update the pinned SHA-256, and land the API's copy and pin right after it; the sync check fails until both repositories match.

Never edit an existing `-vN.json` in place for a breaking change: removing, renaming or retyping a field, making an optional field required, or changing what a field or status code means. Either side can ship while the other still reads the old shape. Add a new version and move both sides over in this order:

1. **Add `-v2` here.** Commit `contracts/mcp-event-subscriptions-v2.json` next to `-v1.json`, leaving `-v1.json` untouched. The sync check stays green because it only compares versions the API repository holds.
2. **Adopt `-v2` in the API.** Copy the file into the API repository, add API support and tests while keeping `-v1` working, pin the `-v2` SHA-256, and merge. The sync check now compares both versions.
3. **Switch this client to `-v2`.** In `internal/last9api/mcpevents/contract_test.go`, point `subscriptionContractPath` and `subscriptionContractSHA256` at `-v2.json` and set `subscriptionContractVersion` to `mcp-event-subscriptions/v2`, the file's `contract_version`. Update the client until `go test ./internal/last9api/mcpevents/` passes, then ship.
4. **Retire `-v1` in reverse order.** Remove the API repository's `-v1` copy first, so the sync check stops comparing it, then delete `contracts/mcp-event-subscriptions-v1.json` here.

## Fixing a sync-check failure

1. Read the diff and SHA-256 values the failing check prints; it names both files.
2. For accidental drift, make the out-of-date copy match the other byte for byte, update the pinned SHA-256 in the repository you changed, and re-run the check.
3. For an intentional breaking change, revert the in-place edit and follow the versioned rollout above.

## Webhook verification and handshake

When creating or updating a webhook subscription, Last9 verifies your callback endpoint with a challenge request before delivering events.

### 1. Challenge handshake

Last9 sends an HTTP `POST` to your `callback_url` with:

```json
{
  "type": "verification",
  "challenge": "<random-token>"
}
```

The subscription ID is in the `X-MCP-Subscription-Id` header, not the body.

Verify the request signature (below) and respond with HTTP `200 OK` and:

```json
{
  "challenge": "<random-token>"
}
```

### 2. HMAC signature headers (Standard Webhooks)

Every challenge and event delivery `POST` includes these headers:

- `webhook-id`: random message ID (`msg_<hex>`, or `msg_verification_<hex>` for the handshake), separate from `eventId`; a retry of a failed delivery resends the same ID
- `webhook-timestamp`: Unix timestamp in seconds (string)
- `webhook-signature`: `v1,<base64-encoded-hmac-sha256>`
- `X-MCP-Subscription-Id`: subscription ID

The subscription `secret` must be `whsec_` followed by the base64 (padded or unpadded) of 24 to 64 random bytes; `events/subscribe` rejects anything else with `-32602`. The signing key is those decoded bytes. The signed message is:

```
<webhook-id>.<webhook-timestamp>.<raw-request-body>
```

### 3. Replay window

Reject deliveries whose `webhook-timestamp` differs from your server clock by more than **5 minutes** (300 seconds), and deduplicate incoming event deliveries using `eventId` (falling back to `webhook-id`).

### 4. Go verification snippet

```go
func verifyWebhook(secret string, headers http.Header, rawBody []byte, now time.Time) bool {
	id := headers.Get("webhook-id")
	ts := headers.Get("webhook-timestamp")
	sig := headers.Get("webhook-signature")
	unixSec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || math.Abs(float64(now.Unix()-unixSec)) > 300 {
		return false
	}
	encoded, ok := strings.CutPrefix(strings.TrimSpace(secret), "whsec_")
	if !ok {
		return false
	}
	key, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(encoded, "="))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + ts + "."))
	mac.Write(rawBody)
	expected := "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(sig), []byte(expected))
}
```
