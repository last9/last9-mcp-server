Assess whether a deployment or change likely regressed one service by comparing evidence before and after its timestamp.

A timestamp alone is insufficient. If the service is unknown, call `get_change_events` first and match the deployment by time. Pass that event as `change_event`. If the service is known, pass `service` plus `timestamp` (RFC3339 or Unix seconds). Never combine forms or guess the service. The timestamp is rounded down to the minute. Baseline minutes default 60; baseline and after windows allow 30..120, with at least 5 minutes after the change.

The verdict is one of `regression likely`, `possible change`, `no significant change`, or `insufficient data`; each is a valid answer. Use it without recomputing thresholds. Error rate and p95 are judged against `baseline_band`: the 5 windows right before the change, each as long as the after window, with 100 requests (p95: in `latency_env`). With at least 3, `regression likely` needs the after value above the band's max and median + 3×MAD, and up 1 percentage point (error rate) or 15% (p95) over the median; missing only the MAD bar is `possible change`: keep the change a suspect. Otherwise fallback thresholds judge (a failed band query is named in `notes`): error rate up 1 percentage point or p95 up at least 40%. Throughput (rpm) down at least 50% always counts: error rate and p95 require 100 requests in both windows; throughput requires 100 before and any requests after. Evidence is insufficient if a required window is missing wholly or in any query listed in `deviations.apm.unavailable`.

Scope: the changed service and its top 10 direct callers; with no `env` arg, error rate and throughput sum every env, `""`, while p95 uses `latency_env`. The server-error signal also counts error-status spans and 429s; client-only ones show 0 rpm. Alerts match service by label, else annotation; a new alert still firing at the after window's end (`reason` counts resolved ones) can set the verdict. Trace-attribute deviations explain a verdict but never set one.

`regressions` contains every verdict trigger. Evidence lists keep 10 per list and report dropped counts. Each regression has exactly one of `error_rate_pct`, `latency_p95_ms`, `throughput_rpm`, `alert`, `apm_deviation`, a role (`changed` or `dependent`), and an environment; alert evidence adds `rule_id` and `state`. Missing or partial evidence is unknown, not healthy.

## When to use
Determine whether a known change coincides with a service regression.

## When not to use
- Discover changes first: `get_change_events`

## Pairs well with
- `get_change_events`

## Output shape
Verdict, change summary/comment, scoped before/after windows, regressions (band-judged: `baseline` is the band median), signal evidence with `baseline_band`, limitations and drill-downs.

## Known traps
Read `last9://reference/tool_recipes` before interpreting mixed or partial evidence.
