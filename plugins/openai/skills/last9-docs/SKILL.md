---
name: last9-docs
description: Verify Last9 API paths, authentication headers, OTLP ingestion endpoints, OpenTelemetry Collector flags, Helm values, and query syntax against published Last9 documentation before quoting or generating configs. Usable with or without the Last9 MCP server connected.
metadata:
  author: last9
  last9-toolsets: "none"
---

# Last9 Docs Verification

Always verify Last9-specific endpoints, headers, configuration keys, and query syntax against published documentation before writing them into code, configs, or instructions. Do not rely on memory for Last9 URLs, field names, or collector flags.

This skill works **standalone** (with no MCP server connected) and alongside the Last9 MCP server.

## Primary documentation sources

- **LLM index:** `https://last9.io/docs/llms.txt` — start here to locate the exact page URL for a topic.
- **Docs site:** `https://last9.io/docs/` — fetch the specific documentation page referenced by the index to verify exact syntax and flags.
- **MCP docs tool (when connected):** If `search_docs` is available in your session, query it first for quick lookup and verify against the returned documentation page.

If neither web fetch nor `search_docs` is available, explicitly mark the affected endpoints, headers, or flags as **unverified** rather than guessing.

## Verification checklist

Before outputting any Last9 integration, script, collector config, or query, check each applicable item against the docs:

1. **Ingestion endpoint & region:** Confirm the exact regional OTLP endpoint URL and port (and whether the path uses `/v1/traces`, `/v1/metrics`, `/v1/logs`, or a base endpoint depending on protocol/exporter).
2. **Authentication header format:** Confirm the header name and scheme (for example, `Authorization=Basic <token>` for OTLP vs. API bearer/refresh tokens for REST APIs).
3. **REST API paths & methods:** Confirm the exact HTTP method, path (including any required trailing slash), query parameters, and response shape.
4. **OTel Collector & Helm config:** Confirm receiver, processor, and exporter keys and Helm chart value paths match the documented version, and avoid deprecated flags.
5. **Query syntax:** Confirm LogJSON, TraceJSON, and PromQL/MetricsQL syntax (including time window parameters, pipeline stage structure, and attribute referencing).
6. **Environment variables:** Confirm exact variable names and casing (for example, `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_HEADERS`, `OTEL_EXPORTER_OTLP_PROTOCOL`).

## Output discipline

- Cite the documentation URL you verified against when quoting endpoints, headers, flags, or API paths.
- Never invent placeholder endpoints or claim a flag is supported when you did not find it in the docs.
- Clearly separate **verified from docs** items from **unverified (needs check)** items so the user knows what to confirm before deploying.
- Never include real tokens, credentials, or tenant secrets in generated examples; use explicit placeholders such as `<your-token>` or `<org-slug>`.
