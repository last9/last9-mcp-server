Disarm and delete a dynamic capture probe by ID on the configured eBPF sensor (`LAST9_DYNAMIC_PROBES_URL`). Deletion is immediate and discards buffered captures for that probe.

Parameters:
- `probe_id` (required): probe ID returned by `create_dynamic_probe` or `list_dynamic_probes`.