# Last9 MCP Server

[![Estimated Claude tokens for the default MCP tool catalog](.github/tare/budget.svg)](#tool-token-budget)

![last9 mcp demo](mcp-demo.gif)

Your AI agent doesn't know what's broken in production. This fixes that.

[Last9 MCP Server](https://last9.io/mcp/) connects Claude, Cursor, Windsurf, and any other MCP-capable AI assistant directly to your production observability data — logs, metrics, traces, exceptions, database queries, alerts, and deployments. The agent stops guessing and starts reading the actual signal.

- [Watch the demo](https://www.youtube.com/watch?v=AQH5xq6qzjI)
- [Announcement post](https://last9.io/blog/launching-last9-mcp-server/)

---

## Start in 30 seconds (Hosted)

No binary to install. No tokens to manage. One URL, OAuth in your browser, done.

Use `https://app.last9.io/api/mcp` in your MCP client.

Or let the CLI configure every AI client it finds (Claude Code, Cursor, VS Code, Codex, Windsurf, Gemini CLI):

```bash
last9-mcp setup --dry-run   # print the plan
last9-mcp setup             # apply it; --clients, --org, --toolsets and --skills narrow or extend it
```

### Claude Code

```bash
claude mcp add --transport http last9 https://app.last9.io/api/mcp
```

Type `/mcp`, select last9, authenticate. That's it.

### Cursor

**Settings > MCP > Add New MCP Server:**

```json
{
  "mcpServers": {
    "last9": {
      "type": "http",
      "url": "https://app.last9.io/api/mcp"
    }
  }
}
```

Click **Connect**, complete OAuth.

### VS Code

Requires v1.99+. Open Command Palette → **MCP: Add Server**, paste the URL, authenticate.

Or directly in `settings.json`:

```json
{
  "mcp": {
    "servers": {
      "last9": {
        "type": "http",
        "url": "https://app.last9.io/api/mcp"
      }
    }
  }
}
```

### Windsurf

**Settings > Cascade > Open MCP Marketplace > gear icon (`mcp_config.json`):**

```json
{
  "mcpServers": {
    "last9": {
      "serverUrl": "https://app.last9.io/api/mcp"
    }
  }
}
```

### Claude Web/Desktop

**Settings > Connectors > Add custom connector.** Name it `last9`, paste the URL, authenticate.

> Requires admin access to your Claude organization.

---

## Agent Skills

Install all public Last9 Agent Skills from this single canonical repository:

```bash
npx skills add last9/last9-mcp-server
```

Install a single skill or target a specific agent:

```bash
npx skills add last9/last9-mcp-server --skill telemetry-optimization
npx skills add last9/last9-mcp-server -a claude-code
```

| Pack | Skills |
| --- | --- |
| **Query & Reference** | `last9-query-languages`, `scoped-log-attribute-discovery`, `last9-cloudwatch`, `last9-logs`, `last9-traces`, `last9-api` |
| **Investigation & Optimization** | `on-call-runbook`, `investigate-latency-spike`, `diagnose-error-rate`, `exception-root-cause-investigation`, `analyze-slow-queries`, `frontend-performance-investigation`, `telemetry-optimization` |
| **Dashboards & Alerts** | `last9-dashboards`, `author-alert` |
| **Instrumentation & Docs** | `otel-instrumentation-audit`, `rum-setup`, `go-agent-install`, `last9-emit-telemetry`, `coding-agent-otel`, `last9-docs` |

Clients supporting the MCP skills extension discover Last9's bundled skills automatically. Claude Code v2.1.334 or later supports the extension; Team and Enterprise administrators must first enable MCP skills in managed settings. Once enabled, connect the server and use commands such as `/last9:investigate-latency-spike`; no separate skill installation is needed. Skills follow the server's selected toolsets, and write-oriented skills are hidden in read-only mode. Standalone skills (`go-agent-install`, `last9-api`, `coding-agent-otel`, `last9-docs`) work even without an MCP server connected and are served under every toolset and read-only mode.

### Plugins

The generated bundles in [`plugins/`](plugins/) combine the Last9 Agent Skills with the hosted MCP connection. The Cursor bundle connects to `https://app.last9.io/api/mcp` with the `investigate` toolset and signs in with OAuth. The Claude Code, Codex, and Amp bundles use your organization's URL: set `LAST9_ORG_SLUG` to the slug in your Last9 URL before installing; if a client does not expand environment variables in MCP URLs, replace `${LAST9_ORG_SLUG}` in its generated `.mcp.json`.

- Claude Code: `claude --plugin-dir ./plugins/claude`
- Cursor: import the repository as a marketplace, then install the `last9` plugin from **Customize**.
- Codex: copy `plugins/codex/.agents` into the repository, or install the published skills with `npx skills add last9/last9-mcp-server`.
- Amp: import `plugins/amp/last9`; its MCP server loads lazily with only the tools referenced by the bundled skills.
- Client-agnostic rendered skills: [`plugins/skills/`](plugins/skills/) contains every skill with Go template directives pre-rendered and no Go source files, for downstream consumers that fetch skills from this repository.
- OpenAI: `plugins/openai` is the plugin submission bundle in the portable Agent Plugins layout (root `plugin.json`, `mcp.json` and `skills/`, no hooks). Its `mcp.json` uses the universal OAuth endpoint with the `investigate` toolset, so it needs no `LAST9_ORG_SLUG`, and `skills/` holds only the skills that toolset serves.

The Codex bundle includes an opt-in `PreToolUse` guard for Codex CLI 0.173.0 and newer. After installing the plugin, review and enable its hook when Codex asks you to trust it. The synchronous hook validates Last9 write arguments against schemas generated from `dump-tools` and explicitly denies arguments that fail validation. Read-only tools bypass the guard, and malformed hook events (invalid JSON, a missing or non-string `tool_name`, or a missing or non-object `tool_input`) are ignored without a traceback. Codex may continue a tool call if the hook crashes or exceeds its five-second timeout, so this guard is defense in depth: it does not replace server-side validation, OAuth scopes, or user approval.

Regenerate all bundles with `make plugins`; generated files under `plugins/` must not be edited directly.

---

## Self-Hosted (STDIO)

Use this when your MCP client doesn't support HTTP transport, or when you need the server running locally.

### Install

**Homebrew:**

```bash
brew install last9/tap/last9-mcp
```

**NPM:**

Requires Node.js 22.23.4+, 24.22.1+ or 26.12.1+: earlier releases accept TLS certificates from the compromised eMudhra intermediates when the installer downloads the binary.

```bash
npm install -g @last9/mcp-server@latest
# or directly:
npx -y @last9/mcp-server@latest
```

**Binary releases** (Windows / manual):

Download from [GitHub Releases](https://github.com/last9/last9-mcp-server/releases/latest):

| Platform        | Archive                                 |
| --------------- | --------------------------------------- |
| Windows (x64)   | `last9-mcp-server_Windows_x86_64.zip`   |
| Windows (ARM64) | `last9-mcp-server_Windows_arm64.zip`    |
| Linux (x64)     | `last9-mcp-server_Linux_x86_64.tar.gz`  |
| Linux (ARM64)   | `last9-mcp-server_Linux_arm64.tar.gz`   |
| macOS (x64)     | `last9-mcp-server_Darwin_x86_64.tar.gz` |
| macOS (ARM64)   | `last9-mcp-server_Darwin_arm64.tar.gz`  |

### Get a Refresh Token

Only **admins** can create tokens.

1. Go to [API Access](https://app.last9.io/settings/api-access)
2. Click **Generate Token** with Write permissions
3. Copy it

### Client Configuration

**Homebrew:**

```json
{
  "mcpServers": {
    "last9": {
      "command": "/opt/homebrew/bin/last9-mcp",
      "env": {
        "LAST9_REFRESH_TOKEN": "<your_refresh_token>"
      }
    }
  }
}
```

**NPM:**

```json
{
  "mcpServers": {
    "last9": {
      "command": "npx",
      "args": ["-y", "@last9/mcp-server@latest"],
      "env": {
        "LAST9_REFRESH_TOKEN": "<your_refresh_token>"
      }
    }
  }
}
```

**Where to paste this:**

| Client             | Location                                                                                                                                |
| ------------------ | --------------------------------------------------------------------------------------------------------------------------------------- |
| Claude Web/Desktop | Settings > Developer > Edit Config (`claude_desktop_config.json`)                                                                       |
| Cursor             | Settings > Cursor Settings > MCP > Add New Global MCP Server                                                                            |
| Windsurf           | Settings > Cascade > MCP Marketplace > gear icon (`mcp_config.json`)                                                                    |
| VS Code            | Wrap in `{ "mcp": { "servers": { ... } } }` in `settings.json` — [details](https://code.visualstudio.com/docs/copilot/chat/mcp-servers) |

<details>
<summary>VS Code STDIO config</summary>

```json
{
  "mcp": {
    "servers": {
      "last9": {
        "type": "stdio",
        "command": "/opt/homebrew/bin/last9-mcp",
        "env": {
          "LAST9_REFRESH_TOKEN": "<your_refresh_token>"
        }
      }
    }
  }
}
```

For NPM: use `"command": "npx"` and add `"args": ["-y", "@last9/mcp-server@latest"]`.

</details>

<details>
<summary>Windows</summary>

After downloading from [GitHub Releases](https://github.com/last9/last9-mcp-server/releases/latest), extract and point to the full path:

```json
{
  "mcpServers": {
    "last9": {
      "command": "C:\\Users\\<user>\\AppData\\Local\\Programs\\last9-mcp-server.exe",
      "env": {
        "LAST9_REFRESH_TOKEN": "<your_refresh_token>"
      }
    }
  }
}
```

The NPM route is easier on Windows — no path management.

</details>

### Deep-Link Targets (`/open/v1`)

`get_resource_link` builds offline versioned `/v2/organizations/{org}/open/v1` URLs from a `target` and typed fields (with `service`, `env`, and RFC3339 `start_time_iso`/`end_time_iso` or `lookback_minutes` top-level, and surface parameters under `params`). Legacy `resource_type` links remain supported unchanged.

| Target | Required | Optional |
| --- | --- | --- |
| `service.overview`, `service.operations` | `service` | `env`, `params.cluster`, time window |
| `service.chart` | `service`, `params.chart` | `params.signal`, `params.series`, `env`, `params.cluster`, time window |
| `operation.detail` | `service`, `params.operation` | `params.operation_type`, `params.operation_name`, `params.operation_value`, `params.net_peer_name`, `env`, `params.cluster`, time window |
| `operation.chart` | `service`, `params.operation`, `params.chart` | `params.signal`, `params.series`, operation identity params, `env`, `params.cluster`, time window |
| `exceptions.overview`, `exceptions.chart` | none (`params.chart` for chart) | `service`, `env`, `params.operation`, `params.operation_type`, `params.exception_type`, `params.exception_type_ref`, `params.signal`, `params.series`, `params.cluster`, time window |
| `database.detail`, `database.chart` | `params.db_system`, `params.host`, `params.source` (`params.chart` for chart) | `params.signal`, `params.series`, `params.cluster`, time window |
| `synthetic.detail`, `synthetic.chart` | `params.check_id` (`params.chart` for chart) | `params.signal`, `params.series`, `params.cluster`, time window |
| `llm.overview`, `llm.chart` | none (`params.chart` for chart) | `env`, `params.signal`, `params.series`, `params.cluster`, time window |
| `coding_agents.overview`, `coding_agents.chart` | none (`params.chart` for chart) | `params.agent`, `params.signal`, `params.series`, `params.cluster`, time window |

Example:

```json
{
  "target": "service.chart",
  "service": "checkout",
  "env": "prod",
  "params": { "chart": "response_time", "signal": "response_time_p95", "cluster": "c1" },
  "start_time_iso": "2026-12-14T10:40:00Z",
  "end_time_iso": "2026-12-28T10:40:00Z"
}
```

### Environment Variables

| Variable                     | Default              | Description |
| ---------------------------- | -------------------- | ----------- |
| `LAST9_REFRESH_TOKEN`        | *(required)*         | Refresh token from [API Access](https://app.last9.io/settings/api-access) |
| `LAST9_DATASOURCE`           | org default          | Datasource/cluster name — useful when you have multiple Levitate clusters |
| `LAST9_FAKE_NOW_ISO`         | *(unset)*            | **For evals/replays only; never set in production.** RFC3339 instant (e.g. `2026-01-02T15:04:05Z`) that replaces the current time when resolving relative windows such as `lookback_minutes`, so runs are reproducible. An invalid value is a startup error. Timeouts, caches and token expiry keep using real time |
| `LAST9_CHANGELOG_FEED_URL`   | *(unset)*            | **For QA only; never set in production.** Overrides the feed URL the `last9.changelog.published` event reads (default `https://last9.io/rss.xml`) |
| `LAST9_DOCS_INDEX_URL`       | *(unset)*            | **For QA only; never set in production.** Overrides the docs index URL `search_docs` reads (default `https://last9.io/docs-index.json`) |
| `LAST9_DOCS_INDEX_TTL`       | `1h`                 | **For QA only; never set in production.** Go duration (e.g. `30s`, `0s`) after which `search_docs` refreshes its cached docs index; an invalid or negative value keeps `1h` |
| `LAST9_API_HOST`             | `app.last9.io`       | Override the API host, also used for dashboard deep links. A bare `host[:port]`; a scheme or path is a startup error |
| `LAST9_EVENTS_CURSOR_KEY`    | random per process   | Signs event cursors. Standard base64 of exactly 32 bytes (`openssl rand -base64 32`); anything else is a startup error. Use a different value for each key. Unset, cursors stop working when the server restarts |
| `LAST9_EVENTS_WEBHOOK_KEY`   | random per process   | Encrypts the caller token stored with a webhook subscription. Same format. To keep deliveries working after a restart, set `LAST9_EVENTS_CURSOR_KEY` too; otherwise they stop until the client subscribes again |
| `LAST9_CONFIRMATION_KEY`     | random per process   | Signs confirmation prompts (deletes and switching a loop to live) and service choices. Same format. Set the same value on every replica, so a prompt can be answered on any of them. Unset, open prompts stop working when the server restarts |
| `LAST9_TOOLSETS`             | all tools            | Comma-separated toolsets to expose (`logs`, `traces`, `metrics`, `alerts`, `dashboards`, `loops`, `profiles`, `rum`, `grafana`, `investigate`, `all`). Alias: `LAST9_MCP_TOOLSETS` |
| `LAST9_MCP_READ_ONLY`        | `false`              | Set `true` to serve only read-only tools; see [Read-only mode](#read-only-mode). A value that is not a boolean is a startup error. Alias: `LAST9_READ_ONLY` |
| `LAST9_MCP_ALLOW_WRITE_TOOLS`| —                    | Comma-separated write tools still served in read-only mode. Alias: `LAST9_ALLOW_WRITE_TOOLS` |
| `LAST9_DISABLE_ELICITATION`  | `false`              | Set `true` to disable server-side questions and delete confirmation prompts. Clients without MCP elicitation support keep their existing delete behavior; `set_loop_lifecycle` refuses `action_mode=live` unless the client confirms via form elicitation |
| `LAST9_MAX_GET_LOGS_ENTRIES` | `5000`               | Max entries for chunked `get_logs` requests |
| `LAST9_USE_LOG_SEARCH_API`   | `false`              | Set `true` to answer `get_logs` and `get_service_logs` with one server-side search call instead of client-side chunking. Each call gets 90 seconds, then returns advice to narrow the window; a 502 or 503 is retried once within it |
| `LAST9_DEBUG_CHUNKING`       | `false`              | Set `true` to log chunk-planning details for `get_logs`, `get_service_logs`, `get_traces` |
| `LAST9_QUERY_GUARDRAIL`      | `off`                | Query cost guardrail for `get_logs`, `get_traces`, `get_service_logs`, `get_service_traces`: `off`, `shadow` (log and hint, never block) or `enforce` (reject over-limit queries before they run) |
| `LAST9_QUERY_GUARDRAIL_RANGE_CAP` | `24h`           | Longest window a query without a service or stream filter may span |
| `LAST9_QUERY_GUARDRAIL_SCOPE_THRESHOLD_BYTES` | `53687091200` (50 GiB) | Estimated scan above which a query needs a service or stream filter |
| `LAST9_QUERY_GUARDRAIL_QUERY_BUDGET_BYTES` | `536870912000` (500 GiB) | Estimated scan above which any query is rejected |
| `LAST9_QUERY_GUARDRAIL_SESSION_BUDGET_BYTES` | `5497558138880` (5 TiB) | Estimated scan per MCP session that adds a warning at 80%; `0` disables |
| `LAST9_DISABLE_TELEMETRY`    | `true`               | Set `false` to enable internal OTel tracing |
| `LAST9_REPORT_TOOL_SIGNALS`  | `false`              | Reporting defaults to false. Self-run HTTP servers opt in explicitly. Hosted enablement is pending backend support and deployment configuration. In HTTP mode it reports content-free struggle patterns. The envelope sends only `schema_version`, `client_name`, `client_version`, and `server_version`; each signal sends only `signal`, `tool_name`, `outcome`, `error_class`, `count`, and `trace_ids`. Timing and argument-change flags remain local; arguments, outputs, prompts, error text, and organization data are never sent |
| `OTEL_SDK_DISABLED`          | —                    | Standard OTel env var. Overrides `LAST9_DISABLE_TELEMETRY` |
| `OTEL_EXPORTER_OTLP_ENDPOINT`| —                    | OTLP collector endpoint (only when telemetry is enabled) |
| `OTEL_EXPORTER_OTLP_HEADERS` | —                    | OTLP auth headers (only when telemetry is enabled) |

### Tool phase timing

With internal telemetry enabled, tool spans carry `last9.phase.<phase>.duration_ms`
(real elapsed milliseconds) and `last9.phase.<phase>.failed` (whether that phase
returned an error). The same fields are emitted as `tool phase completed` debug
logs, with `tool` and `phase`, when the configured logger accepts debug records.
Inputs, query text, credentials and error bodies are not added by these timings.

Tool-signal reporting is independent of OTel telemetry and remains opt-in for self-run
servers. Reports are best-effort, rate-limited, capped per session, and are dropped on
failure without delaying or changing tool results. Calls without an isolated HTTP MCP
session ID and caller identity are not correlated or reported. The caller identity is a
process-local fixed-size digest used only for isolation; it is never sent or logged and
does not change authentication or upstream credential selection.

| Tool | Phases |
| --- | --- |
| `get_log_patterns` | `sample`: fetch and decode the sample; `mine`: pattern mining; `deep_link`: resolve the optional index and build the link |
| `get_logs` | `fetch`: fetch, decode and merge results, including retries and optional count sanity checks; `count_sanity`: the nested optional check; `post_process`: guidance, summary and JSON formatting; `deep_link`: index resolution and link construction |
| `get_service_profile` | `request`: prepare and send the request through the shared API client and read its complete response, before brief formatting |

Only executed phases are recorded, including failed fetches. Optional helpers
that suppress errors retain that behavior; `failed: false` does not certify that
an optional link or count check was available. The nested `count_sanity` duration
is already included in `fetch`; do not add it twice. Fetch time includes client
work, so it is not a measurement of backend execution alone. Compare these phases
on equivalent windows and search paths before tuning sampling or caching.

For a latency investigation, replay the same service, datasource, index, window,
and limits on the baseline and candidate builds. Record the build SHA, tool total,
phase durations, `last9.logs.search_path`, retry attributes when present, and
coverage flags. Compare slow calls as well as typical calls. A slow fetch or
profile request identifies a network/API phase to investigate; backend execution
needs its own correlated evidence before assigning the tail to the backend.
These diagnostics alone do not establish a latency improvement.

### Read-only mode

`--read-only` (or `LAST9_MCP_READ_ONLY=true`) serves only tools annotated `readOnlyHint: true`, so no tool can create, change or delete alert rules, notification channels, dashboards or drop rules, acknowledge or reassign alerts, or mute groups. A tool without annotations counts as a write tool and is hidden.

To keep a few write tools, list them with `--allow-write-tools` (or `LAST9_MCP_ALLOW_WRITE_TOOLS`):

```bash
last9-mcp --read-only --allow-write-tools=acknowledge_alert,mute_alert_group
```

- The server refuses to start if an allowed name is not a write tool (a typo, or a read tool's name); the error lists the valid write tools.
- `--allow-write-tools` without `--read-only` is a startup error, because every write tool is already served.
- Read-only combines with `--toolsets`: a tool is served only when it passes both. `--toolsets=alerts --read-only --allow-write-tools=mute_alert_group` serves the alerts read tools plus `mute_alert_group`; an allowed write tool outside the chosen toolsets stays hidden.
- `--http` mode and `dump-tools` honor the same flags and env vars: `go run . dump-tools --read-only` prints the read-only surface, with the server instructions it serves in `instructions`.
- Read tools' descriptions, schemas and results, and the server instructions, never name a hidden write tool. An allowed write tool can still name its hidden siblings (`create_alert` creates a disabled rule that `patch_alert` enables), so allow such pairs together.

Clients that advertise MCP form elicitation are asked to confirm destructive `delete_*` calls, and `set_loop_lifecycle` calls that switch a loop to live, before Last9 is changed. Declining or dismissing the prompt changes nothing. The confirmation state is signed and bound to the tool arguments. For `delete_*`, clients without form elicitation continue to rely on tool annotations and the calling agent's approval flow, and `--disable_elicitation` / `LAST9_DISABLE_ELICITATION=true` disables the prompt when the client already provides its own. For `set_loop_lifecycle`, switching a loop to `action_mode=live` requires form elicitation: clients without it (including pre-2026-07-28 clients over `--http`) or servers started with `--disable_elicitation` refuse the change even when `confirm_live: true` and return the Last9 UI link so the user can switch it there. In `--http` mode only 2026-07-28 clients, which send capabilities with each request, are asked. A confirmation lasts 15 minutes and works only for the same person, tool and arguments. On servers that do not verify user tokens, all callers count as the same person. Within that time it can be used again, even after a decline. An answer to the go-live question works only while the loop is unchanged since the question; after any change the user is asked again. It works on any replica with the same `LAST9_CONFIRMATION_KEY`.

When `get_service_logs` finds no data for a non-exact service name and the catalog returns two or three close matches, clients that advertise MCP form elicitation are asked to choose the intended service or “None of these.” Accepting a service retries the read with that exact name. Declining, dismissing, or choosing “None of these” runs no additional query. The choice state is signed, valid for 15 minutes, and bound to the person (as described above) and the original arguments; clients without form elicitation receive the existing empty-result guidance unchanged. The same `--disable_elicitation` flag disables these questions.

---

## What It Can Do

### Orientation

- **`get_workspace_overview`** — Recommended first call when a request names no service or tool (one that does goes straight to its tool): environments, which signals (logs, traces, metrics) were seen in the last hour, service and alert-group counts, the RUM applications that sent data, firing alerts, and the current time in one cheap call. A signal not seen in that hour can still have older data, so it stays queryable. A failed sub-call leaves its field `null` and adds an `errors[]` entry. Served under every toolset
- **`get_current_time`** — Current time, plus absolute bounds for `last 2h`, `yesterday` or `since yesterday 9am IST`, in any IANA zone or common abbreviation. Served under every toolset
- **`send_feedback`** — Lets the agent report a clear MCP server defect or missing capability straight to the Last9 team after checking the tool's inputs and guidance; routine query errors, empty results and usage uncertainty are not reported. The server version and, when the client reports it, the client's name and version are attached (over `--http`, from per-request `_meta` clientInfo or the `Mcp-Session-Id` returned by `initialize`). Served under every named toolset and in `--read-only` mode; left out of `investigate`

### Service Health

- **`get_service_summary`** — Ranked fleet `(service, env)` rows: interval request_count, throughput_rpm, HTTP 4xx/5xx counts, and gRPC error counts
- **`get_service_environments`** — Available environments for your services. Run this first — other APM tools need `env` from here
- **`get_service_performance_details`** — Full breakdown: throughput, error rate, p50/p90/p95/avg/max, apdex, availability (summarized by default; full series with `include_series`)
- **`get_service_operations_summary`** — Operations grouped by HTTP endpoints, DB calls, messaging, HTTP clients
- **`get_service_dependency_graph`** — Dependency map with throughput, latency, and error rates for upstream/downstream/infra
- **`get_apm_service_deviations`** — Compare a current window against an equal-duration baseline: regressions/improvements, Apdex reconciliation, and a terminal outcome (fleet or single service)
- **`get_exceptions`** — Server-side exceptions with service and span filters

### Database Observability

Four tools that go directly at your database performance, derived from OpenTelemetry trace spans and, where traces are absent, infrastructure metrics such as CloudWatch. No extra instrumentation needed if you're already using OTel.

- **`get_databases`** — Discover all databases across your infrastructure: DB type, host, throughput (queries/min), p95 latency, error rate, number of dependent services. Also discovers databases from infrastructure metrics such as CloudWatch, with no trace instrumentation needed — those rows carry an activity value instead of trace metrics
- **`get_database_slow_queries`** — The actual slowest query executions, ordered by duration, with trace IDs for drilling into full traces
- **`get_database_queries`** — Query patterns and aggregates: how often a query runs, average/p95 duration, error rate
- **`get_database_server_metrics`** — Server-side metrics from the DB host itself (CPU, connections, buffer hit rates — depends on your DB system)

Supports PostgreSQL, MySQL, MongoDB, Redis, Aerospike, and anything else OTel traces with a `db_system` attribute — plus databases discovered from infrastructure metrics such as CloudWatch, whose rows carry an activity value instead of trace metrics.

### Prometheus / PromQL

- **`prometheus_range_query`** — PromQL range queries over any metric
- **`prometheus_instant_query`** — Instant queries; use rollup functions like `avg_over_time`, `sum_over_time`
- **`prometheus_label_values`** — Label values for a given series
- **`prometheus_labels`** — All labels available for a series

Point these at a different datasource/cluster than the default by setting `LAST9_DATASOURCE`, or per call with `datasource`. An omitted `datasource` uses the default; a unique near miss that the matcher considers safe (such as a case variant) uses its closest match. A missing, extra or transposed letter is not guaranteed to resolve automatically: even one candidate can require confirmation when the edit could affect a region or environment code. Looser or ambiguous matches return candidates and run no query (not an error); unknown names return an error. An additional content block names the datasource used whenever you did not name it exactly. `get_metric_status`, `get_service_profile`, `get_apm_service_deviations`, and `get_log_services` resolve `datasource` the same way.

### Logs

- **`get_logs`** — Full JSON pipeline log queries (aggregations, filters, field extraction)
- **`get_service_logs`** — Log lines for a service, filterable by severity and body content; summarized over 20 lines unless `response_mode` is `raw`
- **`get_log_patterns`** — A service's log lines in a window clustered into message templates, with count, first/last seen, severity mix and a sample
- **`get_emerging_log_patterns`** — Log templates that are new, increased, decreased or disappeared against a baseline window, with counts from both
- **`get_log_services`** — Services that send logs (log-only ones included), with envs, indexes, last seen, an exact `total`, and optional name-similarity ranking
- **`get_log_attributes`** — Global catalog of attributes in the log schema for a time window
- **`get_log_attributes_for_pipeline`** — Log fields actually present for an in-progress pipeline (scoped discovery), each with its exact `filter_field`
- **`get_drop_rules`** — Log drop rules from [Last9 Control Plane](https://last9.io/control-plane)
- **`add_drop_rule`** — Create a new drop rule to cut log volume at the source
- **`get_remapping_rules`** — Remapping rules (`logs_extract`, `logs_map`, `traces_map`) from [Last9 Control Plane](https://last9.io/control-plane)
- **`add_remapping_rule`** — Create a remapping rule that extracts or maps log and trace attributes at ingestion

### Traces

- **`get_traces`** — JSON pipeline trace queries for broad searches and aggregations
- **`get_service_traces`** — Traces by exact trace ID or service name. Use this when you have a trace ID — it's faster
- **`get_trace_attributes`** — Global catalog of attributes in the trace schema
- **`get_trace_attributes_for_pipeline`** — Attributes actually present for an in-progress pipeline (scoped discovery), each with its exact `filter_field`
- **`get_trace_attribute_values`** — Distinct values for a trace attribute, optionally scoped to a pipeline
- **`get_trace_attribute_deviations`** — Ranks attribute values that differ between two bounded span cohorts (slow vs fast, error vs non-error, or two time windows). Correlation, not cause
- **`get_trace_waterfall`** — One exact trace as a parent/child waterfall with interval-union self-time, slowest spans, and graph warnings

### Change Events & Alerts

- **`get_change_events`** — Deployments, config changes, rollbacks. Correlate incidents with what changed
- **`analyze_change_impact`** — Did a change break anything? Compares a service and its direct callers before and after a change: golden signals, APM and trace-attribute deviations, new firing alerts, and a verdict (`regression likely` / `possible change` / `no significant change` / `insufficient data`)
- **`get_alert_groups`** — Configured Compass alert groups with metadata labels, team, tier, and rule counts — including groups with zero rules and groups that are not firing
- **`get_alert_coverage`** — What you are not alerting on: uncovered golden signals, fully disabled or unrouted alert groups, and rules muted too long, each with a suggested fix tool. Read-only.
- **`get_alert_config`** — Alert rule configurations — searchable by name, severity, type, tags, and paged under 32 KB
- **`get_entity_kpis`** — Every KPI (id, name, PromQL, unit) on one alert group, including KPIs no rule uses yet — the ids `create_alert` and `validate_alert_expression` need
- **`create_kpi`** — Create a KPI (PromQL + unit) on an alert group when no existing KPI fits. Create once and keep the returned id
- **`get_alerts`** — Currently firing alerts within a time window
- **`get_alert_rule_state`** — Historical firing state (1/0) per alert rule over a time range, grouped by `rule_id`. Filterable by alert group, rule name, label filters, and state.
- **`get_notification_channels`** — Configured notification channels (Slack, PagerDuty, email, etc.). `scope=channels` lists the channels themselves (ids for attaching); the default `attached` lists per-alert-group attachments
- **`recommend_alert_config`** — Read-only design guidance (lifecycle, validation gates, responder context) before creating an alert rule
- **`validate_alert_expression`** — Dry-run an alert expression against an alert group's KPIs without saving anything
- **`describe_alert_chart`** — Read-only: the alertable signals (key, unit) on a Discover chart (`discover-service`, `discover-exceptions`)
- **`create_alert`** — Create an alert rule (static, or adaptive via `adaptive_std_cmp`) in an existing alert group; always created disabled as a draft. Create once; refine with `update_alert` / `patch_alert`
- **`create_alert_from_chart`** — Create a static-threshold alert rule from a Discover chart in one call. Like `create_alert`, the rule is created disabled as a draft
- **`update_alert`** — Full replacement of a rule's evaluation config (may return a replacement rule ID)
- **`patch_alert`** — Partial change to a rule: enable/pause, `mute_until`, responder `properties`, weekly `recurring_mute_schedule` (or `clear_recurring_mute_schedule`)
- **`delete_alert`** — Permanently delete an alert rule
- **`mute_alert_group`** — Mute (or unmute) every rule in an alert group until a deadline
- **`acknowledge_alert`** — Take ownership of a firing alert, or release it
- **`reassign_alert`** — Hand an already-acknowledged alert to another user
- **`create_notification_channel`** — Create a Slack, PagerDuty, Opsgenie, email, or generic webhook channel
- **`attach_notification_channel`** — Route an existing channel to an alert group for `breach`, `threat`, or both
- **`detach_notification_channel`** — Remove one channel-to-alert-group attachment
- **`delete_notification_channel`** — Permanently delete a channel that has no attachments

The alert write tools (`create_kpi`, `create_alert`, `update_alert`, `patch_alert`, `delete_alert`, `create_alert_from_chart`, `mute_alert_group`, `acknowledge_alert`, `reassign_alert`, `create_notification_channel`, `attach_notification_channel`, `detach_notification_channel`, `delete_notification_channel`) need a token with write scope; `delete_alert`, `detach_notification_channel` and `delete_notification_channel` need delete scope instead. They are exposed only in the `alerts` toolset.

Rules, channels and attachments these tools create are marked `created_via: last9-mcp` together with the MCP client's name and version (on rules, the `_l9_created_via_` and `_l9_created_via_client_` annotations, which `patch_alert` and `update_alert` keep and callers cannot set). `get_entity_alert_rules` and `get_notification_channels` show the marker, and `delete_alert`, `detach_notification_channel` and `delete_notification_channel` tell agents to clean up only marked resources unless the user names one.

### Custom Dashboards

- **`list_dashboards`** — Custom dashboards filtered by name and paged under 32 KB: IDs, names, last-updated times, authors and lock state
- **`get_dashboard`** — Full dashboard definition by ID, including panels and queries
- **`preview_dashboard`** — Read-only preview of an unsaved dashboard or patch: resolved queries, bounded per-panel results and a net panel diff; never saves
- **`validate_dashboard`** — Read-only lint + execute + classify for a saved dashboard id or an inline `dashboard_definition` over a ≤24h window. Never creates or updates dashboards
- **`create_dashboard`** — Create a net-new custom dashboard once (panels, queries, metadata). After the id is returned, edit panels with `patch_dashboard`.
- **`update_dashboard`** — Restructure most of an existing dashboard by ID (full replacement; readonly system dashboards return an error). For individual panel edits use `patch_dashboard`
- **`patch_dashboard`** — Targeted edits to an existing dashboard by ID (add/update/remove/move panel, set title, set variable); returns a compact diff, not the full dashboard
- **`delete_dashboard`** — Delete a custom dashboard by ID
- **`set_dashboard_lock`** — Lock or unlock a custom dashboard by ID (author or org admin only); a locked dashboard refuses update, patch and delete
- **`list_dashboard_snapshots`** — Frozen point-in-time snapshots for a dashboard (metadata only)
- **`get_dashboard_snapshot`** — Full frozen snapshot including panel data for RCA / shareable views
- **`delete_dashboard_snapshot`** — Delete a frozen snapshot by ID

Dashboard authoring is available through MCP `prompts/list` and `prompts/get`, without installing a skill. All three prompts take no arguments:

- **`create_dashboard_guide`** — Discovery, layout and panel selection; validate the complete candidate and run each panel's query before approval, create once, patch targeted edits, then read back.
- **`dashboard_examples`** — A complete example covering service RED, endpoint latency, status classes, host health, log counts and trace panels, with dependent variables.
- **`query_guide`** — Counter/gauge/histogram and derived trace metric semantics, instant versus range, rate windows, percentage bounds, and logjson/tracejson rules.

The same content is readable at `last9://reference/create_dashboard_guide`, `last9://reference/dashboard_examples`, and `last9://reference/query_guide`. Prompts and resources remain discoverable under every toolset; executing the workflow needs the relevant tools (for mixed-signal authoring, use `--toolsets=dashboards,investigate`, which also serves `list_datasources`). Read-only sessions can prepare and validate but cannot save. Check tool availability before following a step.

Panel checks currently use `prometheus_range_query`, `prometheus_instant_query`, `get_logs` and `get_traces` alongside `validate_dashboard`. The validator's unsupported query types and simplified defaults do not establish rendering parity. The separate query-check step will switch to `query_panel` after #475 lands.

### Continuous Profiling

Requires continuous profiling enabled for the org. Discover services first with `get_profile_services`, then pull a flamegraph or ranked functions.

- **`get_profile_services`** — Services that have profiling data in the window (index before querying)
- **`get_flamegraph`** — Nested flamegraph tree for one service (`cpu` default; also `alloc`, `wall`)
- **`get_top_functions`** — Self-sample ranking of hottest functions for one service
- **`get_profile_summary`** — Short natural-language triage of the profile for one service

### Grafana Dashboards

Read-only tools against the org's Grafana instance (via Last9's Grafana proxy). Credential fields are never returned to the model. Enable with `LAST9_TOOLSETS=grafana` (or leave toolsets unset for all tools).

- **`grafana_search_dashboards`** — Search dashboards by title substring (paginated; `truncated: true` when the cap is hit)
- **`grafana_get_dashboard`** — Dashboard summary by uid (panels, variables, PromQL targets); `full_json=true` for raw Grafana JSON
- **`grafana_list_folders`** — Folder tree
- **`grafana_list_folder_dashboards`** — Dashboards in one folder (paginated)
- **`grafana_list_datasources`** — Datasource inventory without credentials

### Fuzzy Name Resolution

- **`did_you_mean`** — When the agent isn't sure about an entity name, this returns the closest matches from your catalog (services, environments, hosts, databases, K8s deployments/namespaces, jobs). Up to 3 suggestions with similarity scores. The server calls this automatically before most tools when a name lookup returns empty.

### Service Profile

- **`get_service_profile`** — What a service's telemetry actually looks like, before you query it: which signals exist, language and runtime, deployment environments, the shape of its logs, and a recommended ingest fix where one applies. Lets the agent skip trace tools when a service has no traces, and parse severity from the log body when `SeverityText` is empty instead of filtering on it and finding nothing.

---

## How It Works

**Deep links on every response.** Every tool returns a `deep_link` field — a direct URL into the Last9 dashboard for that exact query and time range. The agent can hand you the link; you click it; you're there.

**Toolsets.** By default the server exposes every tool. Automation hosts that only need investigation (logs/traces/metrics/profiles) can set `LAST9_TOOLSETS=investigate` (or pass `--toolsets=investigate`) so `tools/list` stays small without client-side mass-disable. Named packs: `logs`, `traces`, `metrics`, `alerts`, `dashboards`, `loops`, `profiles`, `rum`, `grafana`, `investigate`, `all`. Unknown names fail fast. `get_current_time` and `get_workspace_overview` are served under every toolset. In HTTP mode a request can narrow this further with the `X-Last9-Toolsets` header (see [Per-request toolsets](#per-request-toolsets)). The `alerts` pack also serves the read-only `prometheus_range_query` and `get_dashboard`, which the `author-alert` prompt calls. The `metrics` pack alone does **not** include `list_datasources` or `did_you_mean` — use `investigate` (or combine toolsets) when you need those discovery helpers.

**Code Mode direct tools.** Code Mode hides read tools behind `search_tools` and `execute_code` by default. Set `--code-mode-direct-tools=get_service_summary,get_alerts,list_datasources,get_current_time` (or `LAST9_MCP_CODE_MODE_DIRECT_TOOLS`) to keep selected admitted read tools on `tools/list` as well. The flag wins when both are set. Names are case-sensitive; blanks are ignored and duplicates are collapsed. A valid tool outside the active `--toolsets` is omitted, so this option never widens the admitted surface. Direct and sandbox calls share the same handler and guards. Write tools remain direct and cannot run inside the sandbox.

**Discovery caching.** `tools/list` and `server/discover` carry private five-minute cache hints because the served tool surface can depend on caller permissions, toolsets, read-only mode and Code Mode. Prompt and reference-resource lists and resource reads carry public one-hour hints because their content is identical for every caller and changes only when the server is deployed.

**Tool reference resources.** Long logjson/tracejson/service-logs/metrics manuals are MCP resources (`last9://reference/logjson`, `last9://reference/tracejson`, `last9://reference/service_logs`, `last9://reference/metrics`, `last9://reference/investigation`, `last9://reference/alerting`), not always-on tool description text. The alerting manual covers the alert expression grammar, static vs adaptive fields, units, what `validate_alert_expression` checks, and latency / error-rate / saturation rule templates. Critical query rules stay on the tool description so agents that never call `resources/read` still get correct construction guidance. Discover org-specific fields with `get_log_attributes` / `get_log_attributes_for_pipeline` (and the trace equivalents)—they are not injected into descriptions.

**Chunked large results.** `get_logs` and `get_traces` handle large result sets through chunking rather than truncating. The default limit is 5000 entries for logs; configurable via `LAST9_MAX_GET_LOGS_ENTRIES`.

**Query cost guardrail.** Before `get_logs`, `get_traces`, `get_service_logs` and `get_service_traces` (by service) query, the server checks, in order: the window of a query with no service or stream filter is within the range cap; a scan estimated above the scope threshold has such a filter; the estimate is within the per-query budget. It also warns once an MCP session's estimated scans reach 80% of the session budget (keyed by `Mcp-Session-Id` over HTTP, one session per process over stdio; up to 10,000 sessions are tracked, dropping the least recently seen). Each warning or rejection appears in the result envelope `hints` with a stable reason code (`range_too_wide`, `unscoped_query`, `scan_budget_exceeded`, `session_budget_80pct`) and guidance on how to narrow the query. In `shadow` mode queries always run; in `enforce` mode a rejected query returns a tool error and is never sent. When the scan estimate is unavailable or takes over 2s, only the range cap applies: the scope threshold and the budgets are skipped (hint `estimate_unavailable`), and the query is never blocked for the missing estimate itself. A query with a service or stream filter, such as a `get_service_logs` or `get_service_traces` call, skips the range cap and the scope threshold but still faces the per-query budget (and the session warning) whenever an estimate is available; only without an estimate does it run unchecked, even in `enforce` mode. Only a filter in the query itself waives the range cap: when the estimate alone reports a query as scoped, that waives the scope threshold, not the range cap. Guarded `get_logs` count queries skip the optional Prometheus `l9_sanity` baseline so every executed scan has a matching estimate; `off` mode retains that check. One lookup precedes the check: `get_service_logs` with `http_status_class` or `http_status_code` but no `http_status_field` first discovers the status field, because discovery can add the parse stage the estimate has to price; pass `http_status_field` to skip it.

---

## Development

### Tool token budget

[tare-mcp](https://github.com/marketplace/actions/tare-mcp) estimates how much context the default tool list takes up in Claude with all toolsets and writes enabled. The badge excludes server instructions, tool results and conversation history.

CI checks [four token budgets](.github/tare/tare.config.json) and verifies the default catalog badge.

| Tool catalog | Writes enabled | Read-only |
| --- | ---: | ---: |
| Standard | 64,000 | 47,000 |
| Code Mode | 25,000 | 3,000 |

Each pull request gets an Actions summary comparing the proposed merge with its base. It shows the cost of each catalog, the remaining budget and the largest changes by tool or schema field. For same-repository PRs, CI updates one comment when costs change or a budget fails. Fork and Dependabot PRs get the summary only.

After changing tool definitions, run `make tare-badge` with Go and Node.js 24.22.1, then commit any changes to `.github/tare/budget.svg`. The check runs locally without Last9 credentials.

<details>
<summary>HTTP mode, curl testing, building from source</summary>

### Run in HTTP Mode

```bash
export LAST9_REFRESH_TOKEN="your_refresh_token"
export LAST9_HTTP=true
export LAST9_PORT=8080
./last9-mcp-server
```

Server starts at `http://localhost:8080/mcp`.

To keep event cursors and webhook subscriptions across restarts, set both `LAST9_EVENTS_CURSOR_KEY` and `LAST9_EVENTS_WEBHOOK_KEY`. If you run more than one replica, give every replica the same keys.

### Test with curl

The Streamable HTTP handler runs in **stateless** mode, so any request is served independently. An `initialize` handshake and an `Mcp-Session-Id` header are optional — clients that send them still work, and clients can also skip straight to `tools/list` / `tools/call`. `initialize` returns an `Mcp-Session-Id` that encodes the client's `clientInfo` name and version (each cut to 100 characters), so any replica can attribute the client's later requests without shared state. The ID is checked for format only, not signed, so like `clientInfo` the identity it carries is self-reported; a malformed ID is ignored. Every tool is an independent request/response query; the server issues no server→client notifications, so `GET /mcp` (the SSE stream) returns `405`.

```bash
# List tools — a session handshake is optional in stateless mode
curl -s -X POST http://localhost:8080/mcp \
    -H "Content-Type: application/json" \
    -H "Accept: application/json, text/event-stream" \
    -d '{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {}}'

# Call a tool
curl -s -X POST http://localhost:8080/mcp \
    -H "Content-Type: application/json" \
    -H "Accept: application/json, text/event-stream" \
    -d '{
      "jsonrpc": "2.0",
      "id": 2,
      "method": "tools/call",
      "params": {
        "name": "get_service_logs",
        "arguments": {
          "service_name": "your-service-name",
          "lookback_minutes": 30,
          "limit": 10
        }
      }
    }'
```

### Per-request toolsets

In HTTP mode a request can narrow its tool surface with the `X-Last9-Toolsets` header, or the `toolsets` query parameter for clients that cannot set headers (`/mcp?toolsets=logs,traces`). A non-blank header wins when both are sent. The value takes the same comma-separated names as `--toolsets`. The request sees the intersection with the startup `--toolsets`: it can narrow, never widen, and `all` or an empty value keeps the startup set. An unknown name returns `400` naming it. `tools/list`, `tools/call` and the `initialize` instructions all follow the effective set; `get_current_time` and `get_workspace_overview` stay in every set.

```bash
curl -s -X POST http://localhost:8080/mcp \
    -H "Content-Type: application/json" \
    -H "Accept: application/json, text/event-stream" \
    -H "X-Last9-Toolsets: logs,alerts" \
    -d '{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {}}'
```

A gateway that has verified the caller's token can send its scopes in `X-Last9-User-Scopes` (space or comma separated, for example `read` or `read write`). When they lack `write`, the request gets the `--read-only` surface for its toolsets and mode, including any `--allow-write-tools` removed, and the instructions, as on any `--read-only` server, tell the agent how to get write access. A missing or blank header, or one that includes `write`, leaves the request unchanged, and the header never re-enables tools hidden by `--read-only`. It hides tools only; the gateway must still enforce scope on every call.

Each distinct effective set is served by its own server, built on its first request (tens of milliseconds); a request restating the startup set reuses the startup server. Each per-mode and read-only-variant cache retains at most eight inactive servers. A server handling an active request stays pinned until that request completes. When the cache exceeds the limit, it removes the least-recently-used inactive server and shuts it down immediately; requesting that set again rebuilds it.

### Build from Source

```bash
git clone https://github.com/last9/last9-mcp-server.git
cd last9-mcp-server
go build -o last9-mcp-server
LAST9_HTTP=true ./last9-mcp-server
```

`LAST9_HTTP=true` is for local development. For actual usage, the [hosted HTTP endpoint](#start-in-30-seconds-hosted) is easier.

</details>

---

## Tool Reference

<details>
<summary>All parameters, time input standards, and details</summary>

### Time Input

- Absolute times (`start_time_iso`/`end_time_iso`, or `time_iso`) take precedence over `lookback_minutes`.
- For relative windows: use `lookback_minutes`.
- For absolute windows: use RFC3339/ISO8601 — `2026-02-09T15:04:05Z`.
- Legacy `YYYY-MM-DD HH:MM:SS` is accepted for compatibility only.
- Resolve phrases like `since yesterday 9am IST` to RFC3339 bounds with `get_current_time`.

### get_workspace_overview

No parameters. Probes the last 60 minutes concurrently, each sub-call with a short timeout, and returns `current_time`, `lookback_minutes`, `environments`, `telemetry` (`logs`/`traces`/`metrics` booleans), `service_count` (distinct services `get_service_summary` ranks, every env), `rum_application_count` (distinct RUM application names, every env), `rum_applications` (`[{name, env, platform}]`, one entry per app, env and platform; pass `name` as `app` to the RUM tools), `alert_group_count`, `firing_alert_count` and `errors` (`[{field, error}]`). A field whose sub-call failed is `null` (unknown), never `0` or `false`. The probes are not narrowed by `--toolsets`: toolsets filter which tools are served, and the API token scopes what the server can read.

### get_current_time

- `range` (string, optional): `last 2h`, `past 30 minutes`, `last 7d` (s, m, h, d = 24h, w = 7d; at most 366d); `today`; `yesterday`; `since <point>`; `<point> to <point>`. A point is RFC3339, or `today` / `yesterday` / a weekday (`monday`, `mon`: its latest occurrence, today included) / `YYYY-MM-DD` with an optional `9am`, `9:30pm` or `14:30`. A trailing zone overrides `timezone` for both bounds; a zone anywhere else is an error. Omit for just `now`.
- `timezone` (string, optional): IANA name or abbreviation (IST = Asia/Kolkata, PST/PDT, EST/EDT, UTC, GMT). Default UTC. Unknown zones are an error, and so is the ambiguous `CST` (pass `America/Chicago` or `Asia/Shanghai`).

Returns `now` (and `start`/`end` with `range`) as `{iso, epoch_seconds, local}`; `local` appears only for a non-UTC zone.

### send_feedback

Use this only after checking the tool's inputs and guidance reveals a clear Last9 MCP server defect or missing capability. Do not report routine query errors, empty results or uncertainty about how to use a tool.

- `category` (string, required): `bug`, `wrong_result`, `missing_capability`, `confusing_description`, `slow`, `praise` or `other`.
- `summary` (string, required): One sentence, at most 300 characters.
- `details` (string, optional, omitted by default): At most 4000 characters. Never include secrets or customer data.
- `tool_name` (string, optional, omitted by default): The Last9 tool the feedback is about, at most 100 characters.

Returns `feedback_id` only after a complete acknowledgement. A failed call may still have delivered the report; do not send the same feedback again. Limited to 20 reports per user per hour.

### get_exceptions

- `limit` (integer, optional): Max exceptions. Default: 20.
- `lookback_minutes` (integer, optional): Default: 60.
- `start_time_iso` / `end_time_iso` (string, optional): Absolute time range.
- `service_name` (string, optional): Filter by service.
- `span_name` (string, optional): Filter by span name.
- `env` (string, optional): Filter by environment.

Each row carries `fingerprint` (8 hex chars hashing `exception_type:service_name:span_name`, identical to Discover Exceptions and stable across deploys), `exception_id` (`<fingerprint>-<service_name>-<span_name>`, plus `-<env>` only when `env` is not given), `url` (opens the row in Discover Exceptions for the window), `count` (summed trace-derived exception counters), and optionally `first_seen` / `last_seen` (first and last query step inside the window with occurrences, using at most 60 steps; base steps round up to whole minutes to keep the cap, and a shorter tail bucket is evaluated at the window end; the queried and reported window is normalized inward to whole seconds so the link covers the same evidence; omitted when unavailable).

### get_service_summary

- `start_time_iso` / `end_time_iso` (string, optional)
- `service_name` (string, optional): Exact service name; surrounding spaces are trimmed. Omit or leave empty to rank every service; a blank value is refused. Returns counts only; `get_service_performance_details` has latency, apdex and error rate.
- `env` (string, optional): PromQL regex. Defaults to `.*`. Exact match needs anchors (e.g. `^prod$`).
- `sort_by` (string, optional): `request_count` (default), `throughput_rpm`, `http_4xx_count`, `http_5xx_count`, or `grpc_error_count`.
- `limit` (integer, optional): Max ranked rows. Omit or 0 means 10; values above 100 clamp to 100.

### get_service_environments

- `start_time_iso` / `end_time_iso` (string, optional)

> All other APM tools require an `env` value. Use `""` if this returns empty.

### get_service_performance_details

Returns a per-series summary by default: `points`, `missing_points` (availability buckets with no traffic, excluded from the stats), `min`, `p50`, `p90`, `p99` (nearest-rank), `max`, `mean`, `last`, `baseline_mean` (mean of the first half of the valid points, not of the window), `delta_pct` (second half of the valid points vs baseline; absent if baseline is 0) and up to 3 `change_points` (`timestamp`, `before_mean`, `after_mean`), for up to 4 series per metric and every response-time quantile (highest mean first; `series_omitted` counts the rest). A series with `points: 0` carries no statistics, and `baseline_mean`/`delta_pct` need at least 6 points (3 per half). `full_series` marks that raw points are available via `include_series`.

- `service_name` (string, required)
- `lookback_minutes` (integer, optional): Default: 60.
- `start_time_iso` / `end_time_iso` (string, optional)
- `env` (string, optional): Defaults to `prod`.
- `top_n` (integer, optional): Max entries per top-operations/top-errors list. Default: 5, or 10 with `include_series=true`. Max 100.
- `include_series` (boolean, optional): Return every point of every series instead of the summary. Default: false.

### get_service_operations_summary

- `service_name` (string, required)
- `lookback_minutes` (integer, optional): Default: 60.
- `start_time_iso` / `end_time_iso` (string, optional)
- `env` (string, optional): Defaults to `prod`.

### get_service_dependency_graph

- `service_name` (string, optional)
- `lookback_minutes` (integer, optional): Default: 60.
- `start_time_iso` / `end_time_iso` (string, optional)
- `env` (string, optional): Defaults to `prod`.

### get_apm_service_deviations

- `service_name` (string, optional): Omit for fleet scope; provide for one service and its operation correlations.
- `lookback_minutes` (integer, optional): Current window. Default: 60.
- `start_time_iso` / `end_time_iso` (string, optional): Explicit current window.
- `baseline_start_time_iso` / `baseline_end_time_iso` (string, optional): Explicit baseline. Defaults to the immediately preceding equal-duration window.
- `datasource` (string, optional): Omit for the default; approximate names resolve as for the Prometheus tools. The response names the default or closest match used; ambiguous names return candidates without querying.
- `env` (string, optional): Defaults to `prod`.
- `max_services` / `max_operations` (integer, optional): Default 10, max 10 each.

### get_databases

- `env` (string, optional): Filter by environment. Accepts a regular expression. Default: all.
- `lookback_minutes` (integer, optional): Default: 60. Window may not exceed 7 days.
- `start_time_iso` / `end_time_iso` (string, optional)

### get_database_slow_queries

- `db_system` (string, optional): e.g. `postgresql`, `mysql`, `mongodb`, `redis`.
- `host` (string, optional): Database host (`net_peer_name`).
- `service_name` (string, optional): Calling service name.
- `env` (string, optional)
- `min_duration_ms` (float, optional): Minimum query duration in ms.
- `lookback_minutes` (integer, optional): Default: 60.
- `start_time_iso` / `end_time_iso` (string, optional)
- `limit` (integer, optional): Default: 20.

### get_database_queries

- `db_system` (string, optional)
- `host` (string, optional)
- `service_name` (string, optional)
- `env` (string, optional)
- `lookback_minutes` (integer, optional): Default: 60.
- `start_time_iso` / `end_time_iso` (string, optional)
- `limit` (integer, optional): Default: 20.

### get_database_server_metrics

- `db_system` (string, required): e.g. `postgresql`, `mysql`, `mongodb`, `redis`, `aerospike`.
- `host` (string, optional)
- `lookback_minutes` (integer, optional): Default: 60.
- `start_time_iso` / `end_time_iso` (string, optional)

### prometheus_range_query

- `query` (string, required): The PromQL query.
- `start_time_iso` / `end_time_iso` (string, optional): Defaults to last 60 min.
- `lookback_minutes` (float, optional): Default: 60.
- `step` (integer seconds, optional): Spacing between returned samples, e.g. `120` for one every two minutes. Omitted or `0` keeps the default resolution; must be at most the window and leave at most 11000 points. Every point adds to the response, so a fine step over a wide window can return hundreds of KB.

### prometheus_instant_query

- `query` (string, required)
- `time_iso` (string, optional): Defaults to now.
- `lookback_minutes` (float, optional)

### prometheus_label_values

- `match_query` (string, optional): PromQL filter.
- `label` (string, required): Label name.
- `lookback_minutes` (float, optional): Default: 60.
- `start_time_iso` / `end_time_iso` (string, optional)

When no ISO bounds are given, `lookback_minutes` is unset or 60, and `match_query` names one metric (`metric{...}` or `{__name__="metric"}`), an empty 60-minute result is retried once over 4 days; a second text block says which window the result covers.

### prometheus_labels

- `match_query` (string, optional): PromQL filter.
- `lookback_minutes` (float, optional): Default: 60.
- `start_time_iso` / `end_time_iso` (string, optional)

Retries an empty single-metric lookup over 4 days, like `prometheus_label_values`. A result holding only `__name__` counts as empty.

### get_logs

- `logjson_query` (array, required): JSON pipeline query.
- `lookback_minutes` (integer, optional): Default: 5.
- `start_time_iso` / `end_time_iso` (string, optional)
- `limit` (integer, optional): Server default: 5000.
- `index` (string, optional): `physical_index:<name>` or `rehydration_index:<block_name>`.
- `response_mode` (string, optional): `summary` (default; also for `null`) or `raw`. A raw-line result over 20 lines comes back as `summary`: `lines_summarized`, `severity_counts` (top six labels, the rest in `other_severities`), `first_timestamp`/`last_timestamp`, a 10-bucket `histogram` over the query window (over the returned lines, with `truncated: true`, when the limit cut the result), and the top `patterns` (`template`, `count`, up to two `samples`) with the rest totalled in `other`, at most 4000 characters; top-level metadata that still does not fit is dropped and named in `dropped_fields`. `raw` returns the lines. Aggregate results are never summarized.

For log-based service inventory, query `physical_index_service_count` first:

```promql
sum by (name, service_name, env) (physical_index_service_count{destination="logs"})
```

Use `service_name` as `ServiceName`, `env` as the environment when present, and `name` as the physical index name. If `name="default"`, omit `index`; for a non-default physical index selected by the user, pass `index: "physical_index:<name>"`. If the backend rejects explicit physical index filtering, retry without `index` and report that explicit physical index filtering is unavailable for that backend.

### get_service_logs

- `service_name` (string, required)
- `lookback_minutes` (integer, optional): Default: 60.
- `limit` (integer, optional): Default: 100, or 20 with `response_mode: "raw"`.
- `env` (string, optional)
- `severity_filters` (array, optional): e.g. `["error", "warn"]`. OR logic.
- `body_filters` (array, optional): e.g. `["timeout", "failed"]`. OR logic.
- `start_time_iso` / `end_time_iso` (string, optional)
- `index` (string, optional)
- `response_mode` (string, optional): `summary` (default; also for `null`) or `raw`. Over 20 lines, `logs` is replaced by the same `summary` as `get_logs`, with the other fields kept; `raw` returns the entries.

Multiple filter types combine with AND. Each array uses OR internally.
Use `get_logs` for broad aggregate counts first; use `get_service_logs` only after narrowing to a service/env/index and a small sample set.

### get_log_patterns

- `service_name` (string, required)
- `env` (string, optional)
- `start_time_iso` / `end_time_iso` (string, optional)
- `lookback_minutes` (integer, optional): Default: 60.
- `severity_filters` / `body_filters` (array, optional): OR logic, as in `get_service_logs`. Set `severity_filters` only when `get_service_profile` reports `severity_set` `all`; with `none` or `partial` it drops lines whose severity is in the body.
- `index` (string, optional)
- `sample_size` (integer, optional): Lines sampled from the window, newest first. Default: 1000, maximum: 5000.
- `top_n` (integer, optional): Templates returned by count. Default: 20, maximum: 100. The rest are totalled in `other`.

Clustering runs in the MCP server over the sampled lines, so counts, `first_seen` and `last_seen` are within the sample; `window.sample_limit_reached` says when the sample may miss matching lines (it holds `sample_size` lines and the API does not report an exact `total_matching_lines` equal to that, or the search was `logs_truncated`), in which case it holds only the window's newest lines. Each `template` and `sample` is cut at 500 characters, ending in `…`, so a body that does not cluster (such as JSON without a `message` field) cannot fill the response. A search with failed chunks is a tool error; a truncated or capped search still returns patterns, flagged by `sample_limit_reached`. An empty `patterns` list means nothing matched only while `sample_limit_reached` is false; when it is true the search stopped early and may have missed matching lines.

### get_emerging_log_patterns

Takes every `get_log_patterns` parameter (the time range is the current window), plus:

- `baseline_start_time_iso` / `baseline_end_time_iso` (string, optional): Set both or neither. Default: the window of equal length immediately before the current one.
- `min_count` (integer, optional): Lines a changed pattern needs in the window it is larger in: current for `new`/`increased`, baseline for `decreased`/`disappeared`. Default: 3 (or `sample_size` if smaller), maximum: `sample_size`.
- `change_factor` (number, optional): Frequency ratio, greater than 1, that a pattern seen in both windows must reach (`increased`) or fall to the inverse of (`decreased`). Default: 2.

Both thresholds must hold, so a high-volume template whose frequency did not change by `change_factor` is never reported. Returns only changed templates (`new`, `increased`, `decreased`, `disappeared`) with `current` and `baseline` counts; `unchanged_patterns` counts templates in both windows that changed by less than `change_factor`, and `below_min_count_patterns` counts changes dropped for having fewer than `min_count` lines. Frequencies are compared per minute while both samples hold every matching line, per minute estimated from a capped sample's exact `total_matching_lines`, and otherwise as shares of the sample, where `increased`/`decreased` describe composition rather than rate (`comparison_basis`). An empty `patterns` list means no change above both thresholds, not unchanged logs: rarer changes are counted in `below_min_count_patterns`, and a window with `sample_limit_reached` compares samples, not whole windows.

### get_log_services

- `query` (string, optional): Name to rank by; adds `similarity` (percent, word order ignored) and sorts by it, then name.
- `env` / `index` (string, optional): Exact environment and physical index filters.
- `lookback_minutes` (number, optional): Default: 60. Unset or 60, with no ISO bounds and nothing found, retried once over 4 days (noted).
- `start_time_iso` / `end_time_iso` (string, optional)
- `limit` (integer, optional): 1-100, default 10. `total` counts every matching service; `truncated` says `limit` cut the rows.
- `datasource` (string, optional)

### get_log_attributes

- `lookback_minutes` (integer, optional): Default: 15.
- `start_time_iso` / `end_time_iso` (string, optional)
- `region` (string, optional)
- `index` (string, optional)

### get_log_attributes_for_pipeline

- `pipeline` (array, required): Prior filter stages to scope discovery, e.g. `[{"type":"filter","query":{"$eq":["ServiceName","<service>"]}}]`.
- `lookback_minutes` (integer, optional): Default: 15.
- `start_time_iso` / `end_time_iso` (string, optional)
- `region` (string, optional)
- `index` (string, optional)

### get_drop_rules

No parameters. Lists drop rules via `GET /otel_settings/drop?region=...`.

### add_drop_rule

- `name` (string, required)
- `filters` (array, required): Each filter: `key`, `value`, `operator` (`equals`/`not_equals`), `conjunction` (`and`).
- Filter keys must use `attributes["key_name"]` or `resource.attributes["key_name"]` (required by the Last9 API).
- Creates the rule via `POST /otel_settings/drop?region=...&cluster_id=...`.

### get_remapping_rules

- `rule_type` (string, required): `logs_extract`, `logs_map` or `traces_map`.
- `region` (string, optional): Default: the configured datasource region.
- Lists rules via `GET /otel_settings/remapping/{rule_type}?region=...`.

### add_remapping_rule

Creates one rule per call; map rules need one call per `target_attribute`.

- `rule_type` (string, required): `logs_extract`, `logs_map` or `traces_map`.
- `name` (string, required)
- `remap_keys` (array, required): Source fields. `logs_extract` with `json`: body field names; with `pattern`: exactly one regex with a named capture group. Map rules: attribute paths, first non-empty wins.
- `target_attribute` (string, required): `logs_extract`: `log_attributes` or `resource_attributes`. `logs_map`: `service`, `severity` or `resource_deployment.environment`. `traces_map`: `service`.
- `extract_type` (string, `logs_extract` only, required there): `json` or `pattern`.
- `action` (string, `logs_extract` only): `upsert` (default) or `insert`.
- `prefix` (string, `logs_extract` only)
- `preconditions` (array, `logs_extract` only): At most one `{key, value, operator}`; `operator` is `equals` (default), `not_equals` or `like` (regex).
- `region` (string, optional): Default: the configured datasource region.
- Creates the rule via `POST /otel_settings/remapping/{rule_type}?region=...`. Never retried; after a timeout, check with `get_remapping_rules`.

### get_traces

Use for broad searches and aggregations. For exact trace ID lookup, use `get_service_traces`.

- `tracejson_query` (array, required)
- `start_time_iso` / `end_time_iso` (string, optional)
- `lookback_minutes` (integer, optional): Default: 60.
- `limit` (integer, optional): Default: 5000.

### get_service_traces

Exactly one of `trace_id` or `service_name` is required.

- `trace_id` (string, optional): Default lookback: 72 hours.
- `service_name` (string, optional): Default lookback: 60 min.
- `lookback_minutes` (integer, optional)
- `start_time_iso` / `end_time_iso` (string, optional)
- `limit` (integer, optional): Default: 10.
- `env` (string, optional)

### get_trace_attributes

- `lookback_minutes` (integer, optional): Default: 15.
- `start_time_iso` / `end_time_iso` (string, optional)
- `region` (string, optional)

### get_trace_attributes_for_pipeline

- `pipeline` (array, required): Prior filter stages to scope discovery, e.g. `[{"type":"filter","query":{"$eq":["ServiceName","<service>"]}}]`.
- `lookback_minutes` (integer, optional): Default: 15.
- `start_time_iso` / `end_time_iso` (string, optional)
- `region` (string, optional)

### get_trace_attribute_values

- `tag_name` (string, required): Attribute name from `get_trace_attributes` (e.g. `resource_department` or `attributes['http.method']`).
- `pipeline` (array, optional): Prior filter stages to scope the values; omit for global values.
- `lookback_minutes` (integer, optional): Default: 15.
- `start_time_iso` / `end_time_iso` (string, optional): Historical RFC3339 bounds; take precedence over `lookback_minutes`.
- `region` (string, optional)

### get_trace_attribute_deviations

- `comparison_mode` (string, required): `latency`, `errors`, or `time`.
- `service_name` (string, required)
- `environment` (string, required): Exact `deployment.environment` value.
- `operation` (string, optional)
- `filters` (array, optional): Trace JSON filter conditions.
- `candidate_attributes` (array, optional): Maximum 8; omit for bounded discovery.
- `latency_threshold_ms` (number, optional): Required for `latency` mode; rejected for other modes.
- `start_time_iso` / `end_time_iso` (string, optional)
- `lookback_minutes` (integer, optional): Default: 15. Maximum: 15.
- `baseline_start_time_iso` / `baseline_end_time_iso` (string, optional): Required for `time` mode; non-overlapping and equal in duration to the target window.
- `minimum_cohort_size` (integer, optional): Default: 100. Minimum: 20.
- `minimum_value_support` (integer, optional): Default: 20. Minimum: 10.
- `limit` (integer, optional): Default: 10. Maximum: 10.

Requires the companion backend capability to be enabled.

### get_trace_waterfall

- `trace_id` (string, required)
- `environment` (string, optional)
- `start_time_iso` / `end_time_iso` (string, optional)
- `lookback_minutes` (integer, optional): Default: 4320 (72 hours).
- `selected_span_id` (string, optional): Returns attributes, events, and links for that span only.
- `max_spans` (integer, optional): Default: 500. Maximum: 1000; the org's redaction policy may cap it lower.

Returns the trace service's `investigation-evidence/v1` envelope unchanged; the waterfall is under `data`. The service builds the waterfall and redacts values under a per-org policy (credentials, query literals, URLs, emails, IPs, user identifiers) before it leaves the backend: `sanitizer` names the policy that ran and `evidence.sanitization` counts what it redacted or truncated. If something needed is redacted, ask an org admin to adjust the policy rather than working around it. The tool refuses a response with no `sanitizer` block, a `sanitizer.version` other than `trace-evidence-sanitizer/v1`, a body that repeats a JSON key, or a body over 512 KiB (lower `max_spans`). Requires the companion backend capability to be enabled.

### get_change_events

- `start_time_iso` / `end_time_iso` (string, optional)
- `lookback_minutes` (integer, optional): Default: 60.
- `service_name` (string, optional)
- `env` (string, optional)
- `event_name` (string, optional): Call without this first to get `available_event_names`.

Broad results over 30,000 bytes are refused; narrow the window or add a service, environment, or event-name filter. `lookback_minutes` must be positive when provided.

Each event carries `summary` (its `summary` label, else `title`, else `commit_message`) and `change_comment` (`change_comment`, else `comment`); an event with no summary label has `summary_missing: true`.

### analyze_change_impact

Pass exactly one of `change_event` or `service` + `timestamp`.

- `change_event` (object, optional): One element of `get_change_events` `change_events[]`, unchanged. Uses `metric.service_name` (falling back to legacy `metric.service`), `metric.deployment_environment` and the earliest `values[].timestamp` as fractional Unix seconds. Its `summary` and `change_comment` (else the same labels) are echoed in the report as `change_summary` and `change_comment`.
- `service` (string, optional): Required with `timestamp` when `change_event` is omitted.
- `timestamp` (string, optional): RFC3339 or unix seconds, rounded down to the minute.
- `env` (string, optional): Exact environment. Default: the event's, else all.
- `baseline_minutes` (integer, optional): Default: 60. Clamped to 30..120.
- `after_minutes` (integer, optional): Default: `baseline_minutes`. Clamped to 30..120 and capped at now.

Error rate and p95 are judged against a baseline band: the 5 windows right before the change, each as long as the after window, counting those with at least 100 requests (p95: in `latency_env`), and reported as `baseline_band` (`windows`, `window_minutes`, `min`, `max`, `median`, `mad`) on `error_rate_pct` and `latency_p95_ms`. With at least 3 such windows, `regression likely` needs the after value above the band's max, above median + 3×MAD, and up at least 1 percentage point (error rate) or 15% (p95) over the median; above the max and that move but not median + 3×MAD is `possible change`, which keeps the change a suspect. With fewer windows, or when the band query fails (named in `notes`), the fixed thresholds judge. The band is one range query per signal stepped by the window length, not one query per window.

`regression likely` when any holds: error rate or p95 past its band, else error rate up at least 1 percentage point or p95 up at least 40%; throughput (rpm) down at least 50% for the service or one of its top 10 callers, ranked by throughput over both windows together (only with at least 100 requests before the change and, but for throughput, after it; p95 counts only `latency_env`'s requests); an alert for them starts firing after the change and is still firing at the end of the after window (matched case-insensitively by alert group name or a `service`, `service_name` or `service.name` label, else annotation (never free text such as a summary); with `env`, alerts labelled with another environment, ignoring case, are dropped and unlabelled ones are marked `env_match: unlabelled`); a regression from `get_apm_service_deviations`. `insufficient data` when the after window is under 5 minutes (including a change in the future), the service has too few requests, or golden signals, the direct-caller lookup, alerts or `get_apm_service_deviations` failed, wholly or in any query listed in `deviations.apm.unavailable`: missing evidence never yields `no significant change`, and a regression found anyway names what failed. `no significant change` is a valid answer, not a failure. Trace-attribute deviations run only when `env` is set, over at most 15 minutes each side; they explain a verdict but never set one, so skipping them or failing to fetch them leaves it unchanged. Each list keeps 10 items and reports how many it dropped; a failed upstream call leaves an `error` on its section only. Golden-signal latency comes from one environment in both windows, named in `latency_env`: with no `env`, the busiest. Golden-signal error rate counts 5xx and gRPC errors; `deviations.apm` also counts error-status spans and 429s. A caller's signals are its own server spans, so client-only callers show 0 rpm.

`regressions` lists one entry per trigger behind `regression likely`, in `reason`'s order, and is `[]` for the other verdicts. Each has `service`, `role` (`changed` or `dependent`), `env`, `metric` (exactly one of `error_rate_pct`, `latency_p95_ms`, `throughput_rpm`, `alert`, `apm_deviation`) and `baseline`/`after` in the metric's unit (a regression judged by a band reports the band's median as `baseline`) (%, ms, rpm, or the APM signal's own value; null for `alert`). An `alert` item adds `rule_id` and `state`, the instance's state in the newest alerts-monitor slice of the after window that lists it, always `firing`: an alert that started after the change but resolved by the end of the after window is not a regression, so it files no ticket; it stays in `alerts.started` with its `state`, and `reason` counts it. `env` is the environment the metric was measured in: the requested `env`, else error rate and throughput sum every environment (`env: ""`) while p95 uses the busiest, `latency_env`; an alert uses its own env label and an APM deviation its own env. Every regression is service-wide, so none names an endpoint.

### get_alert_groups

Configured Compass alert-group inventory for changeboard / label-coverage audits. Includes groups with zero rules and groups that are not firing. Does not return PromQL.

- `alert_group_name` / `alert_group_type` / `data_source_name` (string, optional): Case-insensitive substring match.
- `team` / `tier` (string, optional): Exact case-insensitive match on configured metadata.
- `label_key` + `label_value` (string, optional): Must be set together. Exact case-insensitive match on one `metadata.labels` pair — both key and value.

Returns compact JSON `{"count":N,"groups":[...]}` with `id`, `name`, `type`, `entity_class`, `team`, `tier`, `metadata.labels`, and rule counts. Empty `team` / `labels` means unset.

### get_alert_coverage

Answers "what am I not alerting on?" for a service, an environment, one alert group, or the whole organization when no scope is given. Read-only: it never creates, changes, or unmutes anything. Also served in the `investigate` toolset.

- `service` (string, optional): Service name.
- `environment` (string, optional): Deployment environment (for example `prod`).
- `entity_id` (string, optional): Alert group (entity) UUID, as returned by `get_alert_groups`.
- `muted_days` (integer, optional): Whole days, 1 to 3650. Default: 7; 0 means the default. A rule muted longer than this is a `muted_too_long` gap.

Values are trimmed; blank strings are ignored. Gap kinds: **uncovered_signal** (no enabled rule on latency, error_rate, throughput, or saturation; names a disabled rule that would cover it), **all_rules_disabled** (an alert group whose rules are all disabled), **no_notification_channel** (a rule whose severity no channel on its alert group routes), **muted_too_long** (muted indefinitely or for more than `muted_days`; `muted_since` is the rule's last update and `mute_until` is omitted for an indefinite mute).

Returns compact JSON `{scope, generated_at, complete, summary, counts, groups}`. `groups` holds one `{kind, count, gaps, omitted}` entry per kind present, listing at most 10 gaps per kind (`omitted` counts the rest; narrow the scope to see them); each gap carries `suggested_tool` (`create_alert`, `create_alert_from_chart`, `attach_notification_channel`, or `patch_alert`) and `suggested_args`, holding only inputs that tool accepts (`patch_alert`: `entity_id`, `id` and `is_disabled=false` or `mute_until=0`; `attach_notification_channel`: `alert_group_id` and a `breach`/`threat` `severity`; `create_alert`: `entity_id`; `create_alert_from_chart`: `service_name`); the gap's own `entity_id`, `rule_id` and `signal` are listed beside them. Call the suggested tool only if it is available in the session and the user confirms. `complete` is true only when the API lists no gaps, every count is 0, and at least one alert group matches the scope (exact `service_name` / `env` labels, checked against `get_alert_groups`' list); a scope matching none, a failed lookup, or counts with no listed gaps are not complete, and `summary` says why.

### get_alert_config

- `search_term` (string, optional): Free-text search across name, group, data source, tags.
- `rule_name` (string, optional)
- `severity` (string, optional)
- `rule_type` (string, optional): `static` or `anomaly`.
- `alert_group_name` / `alert_group_type` / `data_source_name` (string, optional)
- `tags` (array, optional): All must match (AND logic).
- `limit` (integer, optional): Rules per page, 1–25. Default: 25.
- `cursor` (string, optional): The cursor from the previous page, with the same filters. Omit for the first page.

The response starts with the total number of matching rules and lists them in rule ID order. A page ends at `limit` rules, or earlier to stay under 32 KB (a single larger rule is still returned whole), and then gives the `cursor` for the next page. Paging resumes after the last rule ID listed, so patching or deleting listed rules between pages does not skip the rest. A cursor used with different filters is refused.

Each rule lists `Recent Evaluations`: 5 one-minute samples, newest first, each labelled by the UTC minute it ends; the newest ends 1–2 minutes before the call, since the monitor fills the latest minute late. `firing`; `ok` = the monitor reported the rule not firing (normal, resolved, pending or empty state, as `is_firing=0` in `get_alert_rule_state`); `unknown` = no monitor row for the rule (not evaluated yet, or that minute's lookup failed, noted at the top of the response), or a row whose state is none of firing, normal, resolved, pending or empty (e.g. `no_data`, `silenced`). Disabled rules show none.

### get_entity_kpis

Read-only; in the `alerts` and `investigate` toolsets. Lists every KPI on one alert group, including KPIs no alert rule uses yet. Use the returned ids in `expression_args` / `indicators_used`; never invent one.

- `entity_id` (string, required): Alert group/entity UUID, from `get_alert_groups` or `get_alert_config`.

Returns JSON `{"entity_id","count","kpis":[{"id","name","description","query","unit"}]}`, sorted by name. `unit` is a display label: thresholds compare against the raw query value. When no KPI fits, create one with `create_kpi`. An empty group's result names `create_kpi` only when the session serves it; with `--read-only` (unless `--allow-write-tools=create_kpi`) or the `investigate` toolset it says KPI creation needs a writable `alerts` session instead.

### create_kpi

Creates a KPI on an existing alert group; `alerts` toolset only. Use it only when `get_entity_kpis` has no KPI with the query you need. Check the query returns data with `prometheus_range_query` first: the API rejects only a query that does not parse, and saves a valid query for a metric that does not exist.

- `entity_id` (string, required): Alert group/entity UUID.
- `name` (string, required): Unique within the alert group; a second create with the same name is rejected as a conflict.
- `query` (string, required): PromQL. To alert on a dashboard panel, take the panel's PromQL from `get_dashboard`.
- `unit` (string, required): Unit of the query's raw value, e.g. `seconds`, `ms`, `percent`, `ratio`, `count`, `req/s`. It is a label only and converts nothing, so thresholds compare against the raw value.
- `description` (string, optional)
- `data_source_id` (string, optional): Defaults to the alert group's data source.

No MCP tool deletes or edits a KPI (use the Last9 UI), so confirm name, query and unit before creating. Create once and keep the returned id for `expression_args` / `indicators_used`; on a name conflict, reuse the existing KPI's id from `get_entity_kpis`. On a timeout or connection error the create may or may not have been applied: check by name with `get_entity_kpis` before retrying. Returns `{"id","name","query","unit"}`.

### get_alerts

- `time_iso` (string, optional): Evaluation time in RFC3339.
- `window` (integer, optional): Lookback in seconds. Default: 900. Range: 60–86400.
- `lookback_minutes` (integer, optional): Range: 1–1440.

### get_alert_rule_state

- `start_time` (integer or string, required): Start of the range (inclusive): Unix epoch seconds (`1718000000`) or RFC3339 (`2024-06-10T06:13:20Z`). Epoch milliseconds, microseconds and nanoseconds are converted to seconds; values before 2000-01-01 are rejected. There is no default window: a call without `start_time` or `end_time` returns an error naming them.
- `end_time` (integer or string, required): End of the range (inclusive), in the same formats.
- `step` (integer or duration string such as `"5m"`, optional): Resolution in seconds between samples. When omitted, the step gives about 25 samples (at least 60s, or the whole span when it is under a minute), but no more than 3600s unless the 100-sample cap needs a wider one, and always ends with a sample at `end_time`. An explicit `0` is rejected. Samples run from `start_time` every `step` seconds and always end with one at `end_time`, so there are `ceil((end_time - start_time) / step) + 1` of them, capped at 100: a finer step is raised to `ceil((end_time - start_time) / 99)` and a note says so. Each sample is the rule's state at its timestamp (lookback `min(step, 3600)` seconds), so a firing that starts and resolves between two samples is missed, and any step over 3600s adds a note that the range should be split; to answer "did it fire", use the smallest allowed step, `ceil((end_time - start_time) / 99)`. Ranges up to 7 days are fetched in one request to the alert history API. Longer ranges, and backends without that API (HTTP 404, 405 or 501), fall back to one request per sample, 5 at a time; if those take longer than 60s, the fetched samples are returned with a partial-result note and unfetched timestamps are omitted; if none were fetched, the tool returns an error with retry guidance.
- `alert_group_id` (string, optional): Filter by alert group ID.
- `rule_name` (string, optional): Regex filter on rule name.
- `alert_group_name` (string, optional): Regex filter on alert group name.
- `label_filters` (string, optional): Exact label matches as comma-separated `key=value` pairs, e.g. `cluster=prod,env=staging` (`key:value` is also accepted). Regex (`=~`), negation (`!=`, `!~`) and alternatives (`a|b`) are rejected: make one call per value.
- `state` (string, optional): Filter by state (e.g. `firing`).

Returns a JSON map of `rule_id -> [{timestamp, is_firing}]`. A timestamp at which a rule is absent from the upstream response is reported as `is_firing=0` — this means "not observed as firing", not a confirmed normal state. With `state`, the history API omits samples in the other state instead. Filters that match no rule return `{}` without an error. Adjustments (a coarsened step, an `end_time` up to 15 minutes in the future clamped to now), lookback gaps and partial results are reported in a second `Note:` text block.

### get_notification_channels

- `scope` (string, optional): `attached` (default) returns one row per alert-group attachment; the `id` is an attachment id, as taken by `detach_notification_channel`. `channels` returns the org's channels (`id`, `name`, `type`, `send_resolved`, `created_via`); the `id` is a channel id, as taken by `attach_notification_channel`. Destinations, headers, and certificates are never returned.

Returns configured notification channels (Slack, PagerDuty, email, webhooks, etc.) as a TSV table. Attachment rows (`service_fqid` set) show `global` false and `services` `-`; `services` lists only legacy service bindings. On attachment rows `send_resolved` is the row's stored default, not what delivery uses; resolve notifications follow the channel's own `send_resolved` (`scope=channels`). Both scopes include `created_via` (`last9-mcp` for rows an MCP agent created, else `-`).

### recommend_alert_config

Read-only. Returns lifecycle guidance, validation gates, and responder-context requirements; it is not evidence by itself, so ground thresholds with telemetry tools.

- `signal` (string, required): Metric or user-impact signal, including unit and dimensions.
- `objective` (string, required): Symptom or user impact to detect.
- `rule_type` (string, optional): `static` (default) or `anomaly`.
- `severity` (string, optional): `breach` (default) or `threat`.
- `environment` (string, optional): Environment and traffic profile.

### validate_alert_expression

Dry-runs an expression without saving. Use before `create_alert` / `update_alert`.

- `entity_id` (string, required): Alert group/entity UUID.
- `expression` (string, required): Arithmetic over indicators named by their KPI's exact name, e.g. `errors / requests`. At most 3 indicators. Write names with spaces, dots or dashes as-is (`Test Alert / errors`), exactly as `create_alert` saves them.
- `indicators_used` (object, required, non-empty): Indicator name to KPI UUID owned by `entity_id`; list the group's KPI ids and names with `get_entity_kpis`. Use each KPI's exact name: this dry-run accepts any name, but `create_alert` and `update_alert` reject `expression_args` keys that are not the bound KPI's name.

Only the arithmetic expression is checked (pass the inner metric expression, not an `adaptive_std_cmp(...)` wrapper); `condition` / `alert_condition` are not. The at-least-one-timeseries check runs only when more than one indicator is used.

Returns `{"valid":true}` or `{"valid":false,"reason":"..."}`; an invalid expression is a normal result, not a tool error.

### describe_alert_chart

Read-only. Lists the alertable signals (`key`, `unit`, `eval_query`, `query_kind`) on a covered Discover chart. Viewer-role tokens are rejected.

- `surface` (string, required): `discover-service` or `discover-exceptions`; any other surface, including custom dashboards, is rejected before calling the API (use `create_alert` with a KPI instead).
- `chart_key` (string, required): e.g. `apdex`, `error_rate`, `response_time`, `exception_count`.
- `service_name` (string, required)
- `env` (string, optional)
- `attributes` (object, optional): Extra identity dimensions, using the key names this tool reports.

### create_alert

Creates a rule in an existing alert group, always disabled (a draft, even if `is_disabled=false` is passed). Call `recommend_alert_config` first, then promote with `patch_alert` `is_disabled=false` only after the user confirms. Create once and keep the returned rule ID. A `rule_name` the alert group already uses (case-insensitive) is refused without creating anything, naming the existing rule's id.

- `entity_id` (string, required): Alert group/entity UUID.
- `alert_rule` (object, required): Complete typed rule body, including `primary_indicator` and `expression_args` bound to real KPIs of the entity. Each `expression_args` key must be the exact name of the KPI it binds (not a placeholder such as `x`), and `primary_indicator` and `expression` use those names. Static rules require `condition`, `alert_condition`, and `eval_window` (0–60 minutes). Adaptive rules use `expression` = `adaptive_std_cmp(<primary_indicator>, sensitivity, window)`; the three fields are then optional (defaults `expr > 0`, `count_true(result) >= 1`, `1`). `algorithm` cannot be set. Responder context goes in `properties` (description, runbook, annotations, `query_mode`).

Notification routing is configured on the alert group, not the rule.

### create_alert_from_chart

Creates a static-threshold rule from a chart described by `describe_alert_chart`. Like `create_alert`, the rule is created disabled as a draft and does not fire; promote it with `patch_alert` `is_disabled=false` only after the user confirms. The chart API creates rules enabled, so the tool disables the rule right after creating it; if that fails, the result is an error naming the rule id, which may be live.

- `surface` / `chart_key` / `service_name` / `signal_key` / `name` (string, required)
- `env` (string, optional)
- `attributes` (object, optional)
- `threshold` (number, optional): In the signal's unit; must be 0 or more. Score-unit signals such as apdex need an explicit value.
- `threshold_operator` (string, optional): `>` (default), `<`, `>=`, `<=`, `==`, `!=`.
- `eval_window` (integer, optional): Minutes, 1–60. Default: 5.
- `bad_minutes` (integer, optional): 1–`eval_window`. Default: 3.
- `severity` (string, optional): `breach` or `threat`.
- `description` (string, optional)
- `group_id` (string, optional): Normally omit.

### update_alert

Full replacement of a rule's evaluation config. Retrieve the rule first with `get_alert_config` or `get_entity_alert_rules`. Refuses without changing anything when the rule does not exist or belongs to another alert group. May soft-delete and recreate the rule, so use the returned replacement ID afterwards.

- `entity_id` (string, required)
- `id` (string, required): Alert rule UUID.
- `alert_rule` (object, required): Complete configuration; same shape as `create_alert`.

### patch_alert

Partial change that preserves the rule ID. At least one change is required. Refuses without changing anything when the rule does not exist or belongs to another alert group.

- `entity_id` (string, required)
- `id` (string, required): Alert rule UUID.
- `is_disabled` (boolean, optional): `false` promotes/enables, `true` pauses.
- `mute_until` (integer, optional): Unix epoch deadline; `0` unmutes.
- `properties` (object, optional): `description`, `runbook`, `annotations`, `query_mode`. Each field sent replaces the stored one; omitted or blank fields keep their stored value. `annotations` replaces the whole map, so send every key to keep; `{}` clears it.
- `recurring_mute_schedule` (object, optional): Replaces the weekly schedule: `enabled` (default false), `timezone` (IANA name, required), and `windows` (1–20 of `weekdays` as `sun`..`sat`, `start_time` / `end_time` as 24-hour `HH:MM`). An end at or before the start ends the next day. Send every window to keep.
- `clear_recurring_mute_schedule` (boolean, optional): Removes the schedule entirely; cannot be combined with `recurring_mute_schedule`. Differs from `enabled=false`, which keeps the windows stored.

Viewer-role users may only change `mute_until`. Rule-level mute changes are rejected while the group or entity is muted. Read changes back with `get_entity_alert_rules`, which shows `mute_until`, `recurring_mute_schedule` and `properties`.

### delete_alert

Permanently deletes a rule. Verify with `get_alert_config` and get explicit user confirmation first. Refuses without deleting anything when the rule does not exist or belongs to another alert group.

- `entity_id` (string, required)
- `id` (string, required): Alert rule UUID.

### mute_alert_group

Mutes every current and future rule in a group; to mute one rule use `patch_alert` with `mute_until`. Requires editor access.

- `entity_id` (string, required): Alert group/entity UUID.
- `until` (integer, required): Unix epoch seconds when the mute ends. `0` unmutes; a negative value such as `-1` mutes indefinitely.

### acknowledge_alert

Takes ownership of a firing alert, or releases it. Does not resolve or mute the alert. Acknowledging an alert you already own is a safe no-op. `ack` refuses without recording anything unless `get_alerts` lists that exact alert (all three ids) within the last hour.

- `alert_group_id` / `rule_id` / `rule_type` (string, required): Copy from the alert in `get_alerts`.
- `action` (string, optional): `ack` (default) or `unack`. Only the owner or an org admin can unack.
- `mute_until` (integer, optional): `ack` only. Records a mute you already applied with `mute_alert_group` or `patch_alert`; does not mute anything.

### reassign_alert

Hands an alert that already has an owner to another user; acknowledge it first if it has none. When nothing is reassigned because the alert has no owner, it says whether `get_alerts` lists that alert in the last hour at all. Last9 does not notify the new owner.

- `alert_group_id` / `rule_id` / `rule_type` (string, required): Copy from the alert in `get_alerts`.
- `owner_email` (string, optional): Preferred; matched case-insensitively against active org users.
- `owner_user_id` (string, optional): Provide exactly one of `owner_email` or `owner_user_id`.

### create_notification_channel

Creates a channel; it routes nothing until attached with `attach_notification_channel`. Create once and keep the id; there is no update tool. Returns only `id`, `name`, `type`, and `send_resolved`.

- `name` (string, required): Unique per type; no colon.
- `type` (string, required): `slack`, `msteams`, `pagerduty`, `opsgenie`, `email`, or `generic_webhook`.
- `destination` (string, required): Slack Incoming Webhook URL (or channel ID with `slack_app_mode`), Microsoft Teams workflow webhook URL on `*.logic.azure.com`, `*.api.powerplatform.com` or `*.webhook.office.com` (or a `19:...@thread.tacv2` / `19:...@thread.skype` channel ID with `msteams_app_mode`), PagerDuty routing key, Opsgenie API key, comma-separated work email addresses on any domain, not only the org's (the API rejects personal-provider addresses such as Gmail, and an org on a personal login accepts only its admin's address), or an HTTPS webhook URL.
- `slack_app_mode` (boolean, optional): Slack only. Default: false.
- `msteams_app_mode` (boolean, optional): `msteams` only. Default: false.
- `msteams_team_id` (string, optional): `msteams` with `msteams_app_mode` only.
- `mention_handles` (string, optional): Comma-separated, e.g. `user|U123ABC|name`, `special|here`, `special|channel`. For `msteams`: `user|<Entra user object GUID>|name` or `tag|<id>|name`.
- `webhook_headers` (object, optional): `generic_webhook` only.
- `webhook_ca_certificate` (string, optional): `generic_webhook` only; one PEM CA certificate up to 64 KiB.
- `send_resolved` (boolean, optional): Default: true.

### attach_notification_channel

Routes an existing channel to one alert group. Idempotent. Attachments copy the channel's delivery settings (headers, certificate, mentions) at attach time; if the channel's settings change later, reattach.

- `channel_id` (integer, required): A channel id (`get_notification_channels` with `scope=channels`), not an attachment id.
- `alert_group_id` (string, required): From `get_alert_groups`.
- `severity` (string, required): `breach`, `threat`, or `both`. `both` makes two attachments; if the second fails, the first stays attached and the error names the severity to retry.

### detach_notification_channel

Removes one attachment. Requires a delete-scope token; a write-scope token cannot detach.

- `attachment_id` (integer, required): The `id` from `get_notification_channels` with `scope=attached`. Channel ids are refused.
- `alert_group_id` (string, optional): Refuses if the attachment belongs to a different group.

### delete_notification_channel

Permanently deletes a channel that has no attachments; detach its attachments first. Requires a delete-scope token. Confirms the deletion by re-listing channels.

- `channel_id` (integer, required): The `id` from `get_notification_channels` with `scope=channels`. Attachment ids are refused.

### did_you_mean

- `query` (string, required): The name to search for — partial, misspelled, or abbreviated.
- `type` (string, optional): Restrict to entity type: `service`, `environment`, `host`, `database`, `k8s_deployment`, `k8s_namespace`, `job`.

Returns up to 3 closest matches with similarity scores. Use this before any tool call where the entity name is uncertain. If a previous call returned empty results, try this before retrying.

### get_service_profile

- `service_name` (string, required): Service to derive a telemetry profile for.
- `datasource` (string, optional): Datasource name. Omit for the default; an approximate name resolves as for the Prometheus tools.

Returns a short investigation brief followed by the full profile as raw JSON: signal presence (`logs`/`traces`/`metrics` as `present`, `absent`, or `unknown`), language and runtime, deployment environments, log `signal_shape` (`log_format`, `severity_set`, `level_field`, `trace_context_in_logs`), and a recommended ingest fix where one applies. When the backend reports `freshness`, the brief adds a `last seen` line with `freshness.logs.last_seen` and `freshness.traces.last_seen` (RFC3339, or `none` when null), and a `traces stale` warning when `freshness.traces_stale` is `true`: spans stopped while logs continued, so investigate a regression around `freshness.traces.last_seen`, not missing setup. Derived upstream and cached with a ~15 minute TTL.

Call it before any service-scoped investigation so tool selection matches the service's actual telemetry — skip trace tools when `traces` is `absent`, and when `severity_set` is `none` or `partial` parse severity from `level_field` in the log body rather than using `severity_filters`. `metrics` is always `unknown` and `dependencies` is unpopulated in v1. When `logs` and `traces` are both `absent`, confirm the name with `did_you_mean` before concluding the service is unmonitored.

### list_dashboards

- `name` (string, optional): Case-insensitive substring of the dashboard name. Narrows the list and `total`.
- `limit` (integer, optional): Dashboards per page, 1–200. Default: 100.
- `cursor` (string, optional): `next_cursor` from the previous page; pass the same `name` with it.

Returns `{"dashboards": [{"id", "name", "updated_at", "created_by", "locked"}], "total", "next_cursor"}`, most recently updated first. `created_by` is omitted when empty; `locked` is omitted when the API does not report `readonly`. `updated_at` is Unix epoch seconds as a string. A page ends early to stay under 32 KB; `next_cursor` is absent on the last page.

### get_dashboard

- `id` (string, required): Dashboard UUID.
- `region` (string, optional): Region for panel query population. Defaults to configured datasource region.

The result adds top-level `locked` (`false` when the API omits it) and `created_by` (the author's user id).

To alert on a panel, see `last9://reference/alerting`.

### validate_dashboard

Read-only. Never creates or updates dashboards. Accept exactly one of `dashboard_id` or `dashboard_definition`.

- `dashboard_id` (string, optional): Saved dashboard UUID to validate.
- `dashboard_definition` (object, optional): Inline unsaved dashboard body (true dry run). A `{dashboard, metadata}` create envelope is unwrapped to its `dashboard` object.
- `start_time_iso` / `end_time_iso` (string, optional): Validation window (RFC3339). Must be ≤ 24h.
- `region` (string, optional): Region for panel query execution.

Returns `dashboard_validation/v1`: per-panel lint + execute classification (`data` / `no_data` / `invalid` / `error`). Day-1 empty results classify as `valid_no_data` without diagnose probes. A dashboard with no panels returns `success: false` with `error: "no_panels"`. Panel fields from other formats (Grafana `gridPos`, `title`, `type`, and `targets` on panels that need queries) and mistyped fields are listed per panel in `shape_problems`, counted in `summary.panels_invalid_shape`, and make `overall` `fail`.

### preview_dashboard

Read-only client-side preview. Pass either `dashboard` (the unsaved dashboard object from a create request) or `id` plus `ops` (the same ordered operations as `patch_dashboard`). Required `start_time_iso` and `end_time_iso` are RFC3339 timestamps spanning at most 24 hours. Optional `variables` contains scalar overrides; otherwise dashboard values and built-in defaults apply.

```json
{
  "id": "dashboard-id",
  "ops": [{"op": "update_panel", "panel_id": "panel-id", "fields": {"name": "Request latency"}}],
  "start_time_iso": "2026-10-01T08:00:00Z",
  "end_time_iso": "2026-10-01T09:00:00Z"
}
```

Returns `saved: false`, a definition/query `validation` summary (including `definition_error` for a create-schema mismatch), and `panels` with `ok` / `empty` / `error` status, resolved queries and target diagnostics. PromQL and LogJSON execute; unsupported query types and unresolved variables make the panel an error. Valid non-query panels are `ok`; invalid panel definitions are `error`. Patch `diff` includes net `panels_added`, `panels_changed` (including moves) and `panels_removed`, plus ordered operation changes. IDs and zero-based indices identify panels; removed indices refer to the original dashboard. Saved panels must have distinct, nonempty IDs.

Limits: 50 panels, 100 queries, 100 operations, 65536 JSON bytes each for input and candidate dashboard, and a 60-second execution deadline. Resolved queries over 65536 JSON bytes are rejected before execution. Evidence keeps at most three samples and 1024 JSON bytes per target, with `truncated: true` when samples are omitted. A JSON report over 262144 bytes fails with guidance to reduce the input.

No dashboard is created or updated. This checks the candidate against the create schema and queries using the existing validator; it does not guarantee backend acceptance or rendering. Backend-assigned IDs, defaults, discarded fields or concurrent edits can change the saved result. The preview uses the same local patch operations and panel-version defaults as a write.

### create_dashboard

Net-new only. After this call returns `dashboard.id`, edit panels with `patch_dashboard` (or restructure with `update_dashboard`) — do not create again to add, trim, or fix panels.

- `dashboard` (object, required): Dashboard definition with `name` and `panels[]`. Each panel requires `name`, `version`, `layout` (`x`, `y`, `w`, `h`), `visualization.type`, and `queries[]`.
- `metadata` (object, optional): Dashboard metadata — `_category` and `_type` fields (e.g. `{"_category":"custom","_type":"metrics"}`).

### update_dashboard

Use only to restructure most of a dashboard; for adding, editing, removing or moving individual panels use `patch_dashboard`. Full replacement by id (same body as create): every panel must be re-sent exactly.

- `id` (string, required): Dashboard UUID to update.
- `dashboard` (object, required): Full replacement dashboard body (same shape as create).
- `metadata` (object, optional): Replacement metadata. Readonly system dashboards return a recoverable tool error.

### patch_dashboard

Prefer this over `update_dashboard` for small refinements: unchanged panels are never re-sent. Reads the dashboard, applies `ops` in order and writes it back, so an edit made elsewhere between the read and the write is overwritten. Returns `{dashboard_id, changes[]}`; ops the dashboard already satisfies are left out, and if none changes anything nothing is written. The diff is checked against a re-read after the write: panel `fields` show stored values, `not_stored` lists keys the API dropped and `not_removed` keys it kept despite a `null`. Diff values over 200 characters are shortened in place, keeping their JSON type.

- `id` (string, required): Dashboard UUID to patch.
- `ops` (array, required): Ops applied in order; if any is invalid nothing is written and the error names it as `ops[i]`.
  - `add_panel`: `panel` (full panel object; `version` defaults to 1), optional `index` (0-based insert position, default append).
  - `update_panel`: `panel_id`, `fields` (top-level panel keys to replace; `null` removes a key; `id` cannot change).
  - `remove_panel`: `panel_id`.
  - `move_panel`: `panel_id`, `index` (0-based position after the move).
  - `set_title`: `title` (the dashboard name).
  - `set_variable`: `variable`; replaces the variable with the same `target`, otherwise appends it.

### delete_dashboard

- `id` (string, required): Dashboard UUID to delete. Readonly system dashboards cannot be deleted.

### set_dashboard_lock

- `id` (string, required): Dashboard UUID.
- `locked` (boolean, required): `true` locks the dashboard, `false` unlocks it.

Write tool; call it only when the user explicitly asks. Only the dashboard's author or an org admin can lock or unlock it, and built-in dashboards are always read-only. Returns `{"id", "locked"}` with the resulting state. While locked, `update_dashboard`, `patch_dashboard` and `delete_dashboard` send no write and return a recoverable tool error starting `dashboard is locked` that names the author and suggests unlocking or copying the dashboard with `create_dashboard`.

### list_dashboard_snapshots

- `dashboard_id` (string, required): Dashboard UUID whose snapshots to list.

Returns metadata only (`id`, `name`, `expires_at`, etc.). Use `get_dashboard_snapshot` for frozen panel data.

### get_dashboard_snapshot

- `id` (string, required): Snapshot UUID.

Returns the full frozen snapshot including `dashboard_definition`, `panel_data`, `time_range`, and `variables`.

### delete_dashboard_snapshot

- `id` (string, required): Snapshot UUID to delete.

### get_profile_services

- `lookback_minutes` / `start_time_iso` / `end_time_iso` (optional): Window; prefer lookback or explicit ISO bounds (default 60m).
- `region` (string, optional): Region override.

Returns services that have profiling data in the window. Call this before `get_flamegraph` / `get_top_functions` / `get_profile_summary`.

### get_flamegraph

- `service` (string, required): Service name from `get_profile_services`.
- `profile_type` (string, optional): `cpu` (default), `alloc`, or `wall`. Pin a type when comparing windows.
- `env` / `cluster` / `namespace` / `runtime` (string, optional): Scope filters.
- `limit` (number, optional): Max aggregated stack rows (default 1000, max 10000).
- `lookback_minutes` / `start_time_iso` / `end_time_iso` / `region` (optional).

Returns a nested flamegraph tree (`name` / `value` / `self` / `children`). `truncated: true` means the API row limit was hit.

### get_top_functions

Same filters as `get_flamegraph`. Returns self-sample ranking of hottest functions. May be truncated; check `truncated`.

### get_profile_summary

Same filters as `get_flamegraph`. Returns a short natural-language triage of the profile for the service.

### grafana_search_dashboards

- `query` (string, optional): Title substring. Empty lists broadly (subject to the 5,000-row cap).

Returns `{"dashboards":[…], "truncated":bool}` with `uid`, `title`, `uri`, `url`, `type`, `tags`. Use `uid` with `grafana_get_dashboard`.

### grafana_get_dashboard

- `uid` (string, required): Grafana dashboard uid.
- `full_json` (boolean, optional): When true, return raw Grafana JSON instead of the filtered summary.

Default summary: version, tags, templating variables, and each panel's type/datasource/gridPos/promQL targets. Unknown plugin panel types appear in `unsupportedPanelTypes`.

### grafana_list_folders

No parameters. Returns the folder tree.

### grafana_list_folder_dashboards

- `folder_uid` (string, required): Grafana folder uid.

Returns `{"dashboards":[…], "truncated":bool}` for dashboards in that folder (paginated up to 5,000).

### grafana_list_datasources

No parameters. Returns a safe projection of datasources (no credential fields).

</details>

---

## Testing

Run the test goroutine analyzer without executing the application tests:

```bash
make lint-test
```

This runs Go's `testinggoroutine` analyzer over all packages, including their
`*_test.go` files, and checks it against unsafe and safe fixtures. Both CI test
workflows run `go vet -testinggoroutine ./...` as a separate step, so cached
package test results cannot bypass lint enforcement.

The root package also runs the analyzer as a test. Use `go test -count=1 ./...`
for the full suite with that check uncached: Go's test cache does not track
internal package source files read by the analyzer subprocess. A plain
`go test ./...` can reuse the root test's passing result after those files change.

`Fatal`, `Fatalf`, and `FailNow` on `testing.T` or `testing.B` must run in the
parent test goroutine. Workers should send errors back for the parent to assert:

```go
errs := make(chan error, 1)
go func() { errs <- doWork() }()
if err := <-errs; err != nil {
    t.Fatal(err)
}
```

The analyzer catches direct calls in `go func` closures; it is not a general
interprocedural check for assertions hidden behind arbitrary helper calls.
Integration tests skip unless `TEST_REFRESH_TOKEN` is set.

## MCP Registry publishing

`server.json` defines the registry entry `io.github.last9/last9-mcp-server`:
hosted Streamable HTTP at `https://app.last9.io/api/mcp` with browser OAuth,
plus local npm installation with a required secret `LAST9_REFRESH_TOKEN`.
The matching `mcpName` in `package.json` verifies npm package ownership.

The release workflow publishes registry metadata after npm succeeds on a merged
version-bump PR. Both jobs check out the release tag. The registry job replaces
the manifest's server and package versions with that release version, verifies
the pinned publisher binary's Sigstore signature, validates the manifest, and
authenticates through GitHub Actions OIDC. No additional publishing secret is needed.

The checked-in manifest is a template; its versions are rendered during release.
Adding this configuration without bumping `package.json` does not publish anything.
The first registry publication needs a new npm release containing `mcpName`;
do not manually publish the template against an older npm release without that marker.
If registry publication fails after npm succeeds, rerun the failed registry job
for the same release rather than cutting another package release.

Validate metadata without authenticating or publishing using the pinned
`mcp-publisher` version from the release workflow:

```bash
mcp-publisher validate
```

See the [official publishing guide](https://modelcontextprotocol.io/registry/github-actions)
for publisher installation and verification. Registry metadata does not replace
hosted OAuth, tenant authorization, or client-specific marketplace review.

---

[![MseeP.ai Security Assessment Badge](https://mseep.net/pr/last9-last9-mcp-server-badge.png)](https://mseep.ai/app/last9-last9-mcp-server)
