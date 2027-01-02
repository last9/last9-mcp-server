List monitored hosts with CPU and memory utilization.

## When to use
- Investigating node-level CPU/memory pressure or finding host instances for a cluster.

## Parameters & defaults
- `host`, `cluster`: optional filters (`host` matches hostname or instance substrings).
- `lookback_minutes`: CPU rate window in minutes (default 15, max 1440).
- `limit`: max hosts returned (default 25, max 100); sorted by CPU utilization descending.

## Returns
- Host list with `host`, `instance`, `cluster`, `os`, `cpu_percent` and `memory_percent` (omitted when unknown), and deep-link `url`.
