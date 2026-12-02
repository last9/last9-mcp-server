# Experimental MCP Events

Enable poll-mode MCP Events with `--experimental-events` or
`LAST9_MCP_EXPERIMENTAL_EVENTS=true`. The server then advertises
`io.modelcontextprotocol/events` and serves `events/list` and `events/poll`.
The extension is experimental; stream and webhook delivery are not implemented.

| Event | Filters | Payload | Poll source and cursor |
|---|---|---|---|
| `last9.alert.state_changed` | `alert_group_id`, `rule_id`, `state` | Rule and group names and IDs, state, value, threshold signal, source timestamp | The alerts monitor API over the five-minute initial window (at most its one-hour limit). The cursor orders the source transition timestamp and immutable group/rule/instance identity. |
| `last9.change_event.created` | `service_name`, `env`, `event_name` | The metric labels and sampled value returned by `get_change_events` | The same Prometheus change-event query as `get_change_events`. The cursor orders the sample timestamp and event identity. |
| `last9.exception.new_fingerprint` | `service_name`, `env` | `fingerprint`, `exception_id`, `url`, `first_seen` and the remaining `get_exceptions` identity fields | The same instant and bounded range queries as `get_exceptions`. Only fingerprints whose `first_seen` is in the poll window are emitted; the cursor orders `first_seen` and `exception_id`. |

A `null` cursor starts from now and returns a fresh cursor without replay. Every occurrence contains
`eventId`, `name`, `timestamp`, `data`, and `cursor`. Cursors are opaque,
resumable encodings of `(source timestamp, immutable identity)`. Polling uses an
overlapping inclusive source window, then excludes every key at or before the
cursor, which makes retries stable and prevents duplicate delivery.

Event visibility follows `--toolsets`: alert events require `alerts`, change
events require `metrics` or `alerts`, and exception events require `logs`.
Authentication runs through the same MCP receiving middleware and Last9 HTTP
client as tools. With the flag disabled, `events/*` remains unregistered and
returns JSON-RPC `-32601`.
