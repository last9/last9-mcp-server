---
name: coding-agent-otel
description: Configure OpenTelemetry (OTLP) export to Last9 for AI coding agents — Claude Code, Codex CLI, Gemini CLI, and OpenCode — and query token usage, API cost, cache hit rate, commits, and lines of code in Last9 using sparse-counter-safe PromQL.
metadata:
  author: last9
  last9-toolsets: "none"
---

# Coding Agent OpenTelemetry Setup & Queries

Send telemetry from AI coding agents to Last9 via OTLP and query usage, cost, and productivity metrics accurately.

## Last9 OTLP credentials

Retrieve your OTLP endpoint and authorization header from **Last9 app → Integrations → Telemetry → OTLP credentials** (or verify the exact regional endpoint in `https://last9.io/docs/llms.txt`).

Keep credentials out of version control and never echo real tokens into logs or committed configs.

## Agent setup

### Claude Code

Export these environment variables in your shell profile (`~/.zshrc` or `~/.bashrc`):

```bash
export CLAUDE_CODE_ENABLE_TELEMETRY=1
export OTEL_METRICS_EXPORTER=otlp
export OTEL_LOGS_EXPORTER=otlp
export OTEL_EXPORTER_OTLP_PROTOCOL=http/json

export OTEL_EXPORTER_OTLP_ENDPOINT="https://<otlp-endpoint>:443"
export OTEL_EXPORTER_OTLP_HEADERS="Authorization=Basic <your-token>"

export OTEL_RESOURCE_ATTRIBUTES="deployment.environment=local,team=<your-team>"
```

Restart Claude Code after updating your environment.

For custom event tracing (such as emitting spans when Claude Code opens a PR or saves an issue), configure a `PostToolUse` hook in `~/.claude/settings.json` that reads hook input JSON from stdin and posts an OTLP JSON span asynchronously to `$OTEL_EXPORTER_OTLP_ENDPOINT/v1/traces` with `$OTEL_EXPORTER_OTLP_HEADERS`, inheriting tags from `$OTEL_RESOURCE_ATTRIBUTES`.

### Codex CLI

Configure OTLP export in `~/.codex/config.toml`:

```toml
[otel]
environment = "local"
exporter = { otlp-http = { endpoint = "https://<otlp-endpoint>:443/v1/logs", protocol = "json", headers = { Authorization = "Basic <your-token>" } } }
log_user_prompt = false
```

Keep `log_user_prompt = false` unless you explicitly intend to send prompt contents to your observability backend.

### Gemini CLI

Enable telemetry in `~/.gemini/settings.json` (or via environment variables) using OTLP export pointed at your Last9 endpoint:

```json
{
  "telemetry": {
    "enabled": true,
    "target": "local",
    "otlpEndpoint": "https://<otlp-endpoint>:443",
    "otlpProtocol": "http",
    "logPrompts": false
  }
}
```

Pass the auth header via `OTEL_EXPORTER_OTLP_HEADERS="Authorization=Basic <your-token>"` and resource tags via `OTEL_RESOURCE_ATTRIBUTES`.

### OpenCode

Configure the standard OpenTelemetry environment variables so OpenCode (and any OTel-instrumented plugins) export OTLP to Last9:

```bash
export OTEL_EXPORTER_OTLP_ENDPOINT="https://<otlp-endpoint>:443"
export OTEL_EXPORTER_OTLP_HEADERS="Authorization=Basic <your-token>"
export OTEL_EXPORTER_OTLP_PROTOCOL=http/json
export OTEL_RESOURCE_ATTRIBUTES="service.name=opencode,deployment.environment=local,team=<your-team>"
```

Check your installed agent version's documentation if any flag name differs between releases.

## Querying metrics in Last9

Read [references/promql-claude-code.md](references/promql-claude-code.md) before writing PromQL queries for Claude Code metrics.

Two critical rules apply to coding-agent counters in Last9:

1. **Always use `last_over_time`**, never `increase` or `rate`. Coding-agent OTel counters push only 1–3 times per session, so two-point rate functions return `0` for sparse sessions.
2. **Always deduplicate collector pods** with `max without(key_l9_collecor_id)` before aggregating so multi-pod collectors do not double-count.
