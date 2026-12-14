Build a direct Last9 UI URL for a specific resource without querying backend telemetry.

## When to use
- You already have an identifier (such as a `trace_id`, `dashboard_id`, `snapshot_id`, `loop_id`, `database_id`, `rule_id`, `group_id`, or `service`) and need an exact Last9 link for the user.
- A prior query returned IDs without a direct URL for the exact view or time window you want to link to.

## Parameters
- `resource_type` (required): one of `trace`, `logs`, `exception`, `exceptions`, `metrics`, `service`, `database`, `databases`, `alert_monitor`, `alert_rule`, `alert_group`, `alert_groups`, `notification_channels`, `drop_rules`, `remapping_rules`, `dashboard`, `dashboards`, `dashboard_snapshot`, `loop`, `loops`, `profile`, `grafana`, `overview`.
- IDs by `resource_type`: `trace` requires `trace_id` (32-hex) and optional `span_id` (16-hex); `exception` requires `exception_id`; `database` requires `database_id`; `alert_rule` requires `rule_id` or `group_id`; `alert_group` requires `group_name`; `dashboard` requires `dashboard_id`; `dashboard_snapshot` requires `snapshot_id`; `loop` requires `loop_id`.
- `grafana_path`: path beginning with `/` for `grafana` (default: `/dashboards`).
- Time window (used by `trace`, `logs`, `exception`, `exceptions`, `metrics`, `service`, `alert_monitor`, `profile`): `start_time_iso` and `end_time_iso` (RFC3339, preferred) or `lookback_minutes` (minutes >= 1, default: 60).
- Optional scoping: `service`, `env`, `tab`, `query` (PromQL), `index` (log index), `pipeline_json` (JSON array string), `severity`, `profile_type`, `profile_tab`, `namespace`, `cluster`, `runtime`.

## Output
Returns JSON with `resource_type` and `url`, plus `_meta.reference_url`.