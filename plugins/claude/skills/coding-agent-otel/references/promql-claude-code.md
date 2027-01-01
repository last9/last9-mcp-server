# PromQL recipes — Claude Code Engineering Productivity (Last9-aligned)

**Rule:** All queries use `last_over_time` — never `increase` or `rate`. Claude Code OTel counters
push 1–3 times per session (sparse). `increase`/`rate` require ≥2 data points and return 0 on
single-push sessions.

## Metric inventory

| Metric | Type | Key labels |
|--------|------|------------|
| `claude_code_cost_usage_USD_total` | OTel cumulative counter | `user_email`, `model`, `query_source`, `skill_name` |
| `claude_code_token_usage_tokens_total` | OTel cumulative counter | `user_email`, `type` (`input`, `output`, `cacheRead`, `cacheCreation`) |
| `claude_code_lines_of_code_count_total` | OTel cumulative counter | `user_email`, `type` (`added`, `removed`) |
| `claude_code_commit_count_total` | OTel cumulative counter | `user_email` |
| `claude_code_session_count_total` | OTel cumulative counter | `user_email`, `session_id` |
| `claude_code_code_edit_tool_decision_total` | OTel cumulative counter | `user_email`, `tool_name` |

## Pod deduplication wrapper (required)

All queries must wrap the inner metric with `max without(key_l9_collecor_id)` before aggregating.
Without this, multi-pod collector deployments double-count.

```promql
max without(key_l9_collecor_id) (last_over_time(metric{filters}[$window]))
```

## Stat panel recipes (`$__range`)

### Total API cost
```promql
sum(max without(key_l9_collecor_id) (last_over_time(claude_code_cost_usage_USD_total{user_email=~"$user_email"}[$__range])))
```

### Lines added
```promql
sum(max without(key_l9_collecor_id) (last_over_time(claude_code_lines_of_code_count_total{type="added",user_email=~"$user_email"}[$__range])))
```

### Lines removed
```promql
sum(max without(key_l9_collecor_id) (last_over_time(claude_code_lines_of_code_count_total{type="removed",user_email=~"$user_email"}[$__range])))
```

### Net lines
```promql
sum(max without(key_l9_collecor_id) (last_over_time(claude_code_lines_of_code_count_total{type="added",user_email=~"$user_email"}[$__range])))
-
sum(max without(key_l9_collecor_id) (last_over_time(claude_code_lines_of_code_count_total{type="removed",user_email=~"$user_email"}[$__range])))
```

### Commits
```promql
sum(max without(key_l9_collecor_id) (last_over_time(claude_code_commit_count_total{user_email=~"$user_email"}[$__range])))
```

### Sessions (count of distinct session_ids)
```promql
count(group by (session_id) (last_over_time(claude_code_session_count_total{user_email=~"$user_email"}[$__range])))
```

### Cache hit rate (percent, 0–100)
```promql
sum(max without(key_l9_collecor_id) (last_over_time(claude_code_token_usage_tokens_total{type="cacheRead",user_email=~"$user_email"}[$__range])))
/
sum(max without(key_l9_collecor_id) (last_over_time(claude_code_token_usage_tokens_total{type=~"input|cacheRead|cacheCreation",user_email=~"$user_email"}[$__range])))
* 100
```
`unit = "percent"` — value is already 0–100.

### Cost per commit
```promql
sum(max without(key_l9_collecor_id) (last_over_time(claude_code_cost_usage_USD_total{user_email=~"$user_email"}[$__range])))
/
sum(max without(key_l9_collecor_id) (last_over_time(claude_code_commit_count_total{user_email=~"$user_email"}[$__range])))
```

### Lines per dollar
```promql
sum(max without(key_l9_collecor_id) (last_over_time(claude_code_lines_of_code_count_total{type="added",user_email=~"$user_email"}[$__range])))
/
sum(max without(key_l9_collecor_id) (last_over_time(claude_code_cost_usage_USD_total{user_email=~"$user_email"}[$__range])))
```

## Timeseries panel recipes (`$__interval`)

### API cost by user (stacked area — hide unlabelled series)
```promql
sum by (user_email) (max without(key_l9_collecor_id) (last_over_time(claude_code_cost_usage_USD_total{user_email=~"$user_email",user_email!=""}[$__interval])))
```
`user_email!=""` hides the ~40% unlabelled spend from the breakdown chart without affecting stat totals.

### API cost by model
```promql
sum by (model) (max without(key_l9_collecor_id) (last_over_time(claude_code_cost_usage_USD_total{user_email=~"$user_email",user_email!=""}[$__interval])))
```

### Tokens by type
```promql
sum by (type) (max without(key_l9_collecor_id) (last_over_time(claude_code_token_usage_tokens_total{user_email=~"$user_email"}[$__interval])))
```

### Cost by query source
```promql
sum by (query_source) (max without(key_l9_collecor_id) (last_over_time(claude_code_cost_usage_USD_total{user_email=~"$user_email"}[$__interval])))
```

### Cost by skill (filter unlabelled — skill not active for that session)
```promql
sum by (skill_name) (max without(key_l9_collecor_id) (last_over_time(claude_code_cost_usage_USD_total{user_email=~"$user_email",skill_name=~".+"}[$__interval])))
```

### Code edit tool decisions by tool
```promql
sum by (tool_name) (max without(key_l9_collecor_id) (last_over_time(claude_code_code_edit_tool_decision_total{user_email=~"$user_email"}[$__interval])))
```

## Anti-patterns

- **Never** `increase(claude_code_*_total[$__interval])` — returns 0 for single-push sessions.
- **Never** `rate(claude_code_*_total[$__interval])` — same two-point requirement.
