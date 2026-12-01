Search Last9 read-only tools available in code mode and inspect their typed signatures.

Call this before `execute_code` when you do not already know a tool's exact name or parameter names. Pass a keyword (e.g. `logs`, `traces`, `prometheus`, `alerts`, `dashboards`) to find matching tools, an exact tool name (e.g. `get_logs`) to fetch its full description and JSON input schema, or an empty query to list tools in name order up to `limit` (default 10, maximum 50). Set `include_schema` to include each match's full description and JSON input schema.
