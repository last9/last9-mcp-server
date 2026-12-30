---
name: frontend-performance-investigation
description: Use when diagnosing slow web vitals, degraded browser routes, or frontend-to-backend latency in a RUM application.
metadata:
  last9-prompt: frontend-performance-investigation
  last9-toolsets: "rum"
---
Workflow: investigate frontend performance for RUM app "<app>" (env "<env>") focusing on <vital> over <time>.

Steps:
1. Call `get_rum_summary` (app=<app>, env=<env>) over <time> to inspect Core Web Vitals p75s, period-over-period deltas, and the worst or regressed routes. If the app name is unknown, call `list_rum_applications` first.
2. Call `get_rum_vitals_breakdown` on <vital> grouped by `route`, `browser`, or `device` to isolate the failing segment, slow element targets, and phase timings.
3. Call `get_rum_network` to check whether slow or failing frontend API calls align with the degraded routes; note `sample_trace_id` values for slow backend endpoints.
4. Call `search_rum_sessions` filtered to the affected route (or `min_duration_seconds`) to pick a representative slow session, then call `get_rum_session` for its timeline of views, vitals, errors, and slow requests.
5. For any slow backend call carrying a `trace_id` (from `get_rum_session` or `get_rum_network`), call `get_trace_waterfall` to inspect the server-side bottleneck.

Stop as soon as a step pinpoints the root cause, and report the affected route/segment, p75 value vs threshold, and the frontend element or backend trace explaining the slowdown.

Additional rendered branches:
Workflow: investigate frontend performance for RUM app "<app>" focusing on <vital> over <time>.
1. Call `get_rum_summary` (app=<app>) over <time> to inspect Core Web Vitals p75s, period-over-period deltas, and the worst or regressed routes. If the app name is unknown, call `list_rum_applications` first.
Workflow: investigate frontend performance for RUM app "<app>" (env "<env>") over <time>.
2. Call `get_rum_vitals_breakdown` on the worst or most regressed vital from step 1 grouped by `route`, `browser`, or `device` to isolate the failing segment, slow element targets, and phase timings.
