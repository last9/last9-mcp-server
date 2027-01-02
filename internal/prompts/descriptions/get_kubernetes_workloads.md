Inspect Kubernetes pod phases and restart counts across clusters and namespaces.

## When to use
- Investigating pod restarts, Pending/Failed workloads, or cluster-wide Kubernetes health.

## Parameters & defaults
- `cluster`, `namespace`, `workload`: optional filters (`workload` matches pod name substrings).
- `lookback_minutes`: restart window in minutes (default 15, max 1440).
- `limit`: max pods returned (default 25, max 100); unhealthy and restarting pods sort first.

## Returns
- Pod list with `cluster`, `namespace`, `pod`, `phase`, `restarts` (omitted when unknown), and deep-link `url`.
