---
name: analyze-slow-queries
description: Use when ranking slow database queries and separating query-shape problems from server-resource pressure.
metadata:
  last9-prompt: analyze-slow-queries
  last9-toolsets: "metrics"
---
Workflow: analyze slow database queries on <db_system> (host <host>) over <time>.

Steps:
1. Call get_database_slow_queries (db_system=<db_system>, host=<host>) over <time> to rank the slowest queries.
2. Call get_database_server_metrics (db_system=<db_system>) over <time> to check whether server-side pressure (connections, memory, disk) explains the slowness.

Report the slowest query pattern and whether it is query-shape-bound or server-resource-bound. Map <time> to each tool's lookback minutes or absolute range.

Additional rendered branches:
Workflow: analyze slow database queries (host <host>) over <time>.
1. Call get_database_slow_queries (no db_system filter, so it surveys all database systems, host=<host>) over <time> to rank the slowest queries.
2. From step 1, pick the database system behind the slowest queries, then call get_database_server_metrics (db_system = the system identified in step 1) over <time> to check whether server-side pressure (connections, memory, disk) explains the slowness.
Workflow: analyze slow database queries on <db_system> over <time>.
1. Call get_database_slow_queries (db_system=<db_system>) over <time> to rank the slowest queries.
