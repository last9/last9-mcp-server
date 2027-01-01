---
name: telemetry-optimization
description: Analyze traces, logs, and metrics with bounded read-only Last9 aggregates to identify volume and cardinality reductions, and render export-only OpenTelemetry Collector or Helm drafts. Use when the user wants to reduce, optimize, trim, or lower telemetry cost.
metadata:
  author: last9
  last9-toolsets: "logs traces metrics"
---

# Telemetry Optimization

Recommend ways to cut telemetry volume, cardinality, and cost from bounded, read-only Last9 aggregates over one window of at most 24 hours. Every configuration you produce is an **export-only draft** for human review; never claim a change was applied.

## Operating rules

- **Bounded read-only evidence only.** Use aggregate queries over a single window of `<= 24h` (`start_time_iso` and `end_time_iso`). Do not dump raw spans or log lines to estimate volume.
- **Fail closed on incomplete evidence.** If any response is truncated or partial, report it as `partial` and keep affected findings review-only (do not render an auto-drop draft from cut evidence). If a query fails, report that signal as `unavailable`; never treat missing data as "nothing to optimize."
- **Conservative drops only.** Never recommend dropping spans with errors, HTTP status `>= 300`, or non-OK RPC status (whether stored as a number or a string). Keep usage-dependent metric drops review-only unless the user confirms a complete list of metrics referenced by dashboards and alerts.
- **Export-only drafts.** Prefix every generated YAML or config snippet with a comment stating it is an export-only draft, nothing was applied, and it must be validated before rollout (for example with `otelcol-contrib validate --config <merged config>`).

## Workflow

### 1. Traces (`get_traces`)

Query span counts grouped by service, span name, span kind, and status over the target window (`<= 24h`):

- **High-cardinality span names:** Normalize unique IDs inside span names in order: UUIDs (`{uuid}`), long hex runs of 16–64 chars (`{hex}`), and numeric path segments (`/{id}`). When two or more distinct original names collapse into one normalized name, recommend an OTTL `transform` rewrite rule scoped to `service.name`, `span.kind`, and an anchored RE2 regex for that route family. Note that this reduces span-name cardinality, not span volume.
- **Successful health-check spans:** Flag common health routes (`/health`, `/healthz`, `/ready`, `/readyz`, `/live`, `/livez`, `/ping`, `/actuator/health`, `/api/health`, `grpc.health.v1.health/check`, `/grpc.health.v1.health/check`) that have no error status.
- **High-volume error-free `INTERNAL` spans:** Flag error-free `INTERNAL` spans accounting for at least 2% of their service's spans (top 10 candidates).

When generating an OTTL `filter` condition to drop health-check or `INTERNAL` spans, guard against `UNSET` server spans hiding failures:

- Require `status.code != STATUS_CODE_ERROR`
- Guard numeric/string HTTP codes: `not (attributes["http.response.status_code"] != nil and not (Int(attributes["http.response.status_code"]) < 300))` (and the legacy `http.status_code`)
- Guard RPC status codes: `not (attributes["rpc.response.status_code"] != nil and attributes["rpc.response.status_code"] != "OK")` (and legacy `rpc.status_code`) and `not (attributes["rpc.grpc.status_code"] != nil and not (Int(attributes["rpc.grpc.status_code"]) == 0))`

State the caveat that the saving may be smaller than the raw span count because error HTTP/RPC status codes are excluded by the guard.

### 2. Logs (`get_logs`)

Query log counts grouped by service and severity, and separately by Kubernetes namespace (`resources['k8s.namespace.name']`):

- **DEBUG/TRACE volume per service:** Propose a `filter` processor log condition scoped to `resource.attributes["service.name"]` and only the observed low severities (`TRACE` and/or `DEBUG`). Handle SDKs that omit `severity_number` by matching both `severity_number` ranges and case-insensitive `severity_text` when `severity_number == SEVERITY_NUMBER_UNSPECIFIED`.
- **Kubernetes system namespaces:** Flag high-volume container logs from cluster plumbing namespaces (`kube-system`, `kube-public`, `kube-node-lease`). Recommend excluding them in the `opentelemetry-collector` Helm chart under `config.receivers.filelog.exclude`. Include the caveat that Helm replaces lists on merge, so existing excludes (including the chart's own collector-log exclude template) must be merged in, and that this only applies when `presets.logsCollection.enabled: true`.

### 3. Metrics (`prometheus_label_values`)

List metric names via `prometheus_label_values` on `__name__` for the window:

- **Histogram buckets:** Identify `*_bucket` series and ask whether dashboards or alerts need quantile/histogram queries; if only `*_count` or `*_sum` are queried, mark dropping buckets as a candidate.
- **`_total` / `_count` duplicates:** Flag metric pairs that share the same base name with both `_total` and `_count` suffixes.
- **Low-value runtime/self metrics:** Flag common prefixes rarely alerted on (`go_memstats_`, `go_gc_`, `python_gc_`, `promhttp_metric_handler_`, `scrape_series_added`).

If the user has not supplied a complete list of metrics referenced by dashboards and alerts, keep all usage-dependent metric drops **review-only** rather than rendering them as ready-to-paste `filter` rules.

## Output format

1. **Scope & evidence status:** Time window (UTC), services covered, and status per signal (`complete`, `partial`, or `unavailable`).
2. **Findings table:** Signal, category, target, observed volume/share, whether a draft is safe to render, and caveats.
3. **Export-only drafts:**
   - OpenTelemetry Collector `processors` fragment (`transform/telemetry_optimization` before `filter/telemetry_optimization`, placed after `memory_limiter` and before `batch`).
   - Helm values fragment (only if Kubernetes system namespace logs were flagged from `complete` evidence).
4. **Rollout checklist:** Validate with `otelcol-contrib validate`, merge into existing excludes, deploy to one service or cluster slice first, and confirm error/latency visibility is preserved.
