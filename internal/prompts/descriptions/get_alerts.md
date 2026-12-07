
	Get Last9 alerts firing or recently fired within the window ending at the snapshot time.
	Parameters:
	- limit: Optional positive integer. Show the first N matching instances across rules in their returned order. Omit for all. Counts show displayed and total matches.
	- state: Filter alert instances by `firing` or `normal` before grouping by rule. For all states, omit the state key entirely (e.g. `{"window":900}`). Never send null or "all". A normal instance fired in the window but is no longer firing.
	- time_iso: RFC3339 snapshot; up to 5 seconds of clock skew allowed. Preferred over timestamp; omit both only for a current-time snapshot.
	- timestamp: Unix-seconds snapshot; up to 5 seconds of clock skew allowed. Deprecated alias; omit both only for a current-time snapshot.
	- window: Seconds to look back from the snapshot time (default 900, range 1-3600). For a snapshot between two times, set time_iso to the end and window to end minus start, e.g. between 09:00 and 09:45 UTC → `{"time_iso":"2026-01-05T09:45:00Z","window":2700}`.
	- lookback_minutes: Window in minutes (range: 1-60). Used only when window is omitted.
	
	Uses the configured (or default) datasource.
	
	Each rule includes its ID, name, state, severity and alert instances. Each instance includes
	its state, label hash, current value, metric degradation, group labels and annotations.
	
	An acknowledged or owned rule also carries a claim block (omitted when unclaimed):
	- owner_user_id / owner_name / owner_email: the responder who owns the rule
	- claimed_by_user_id: the user who recorded the claim
	- claimed_at: when the claim was made (Unix seconds, shown as UTC)
	- muted_until: mute deadline chosen while acknowledging (Unix seconds, shown as UTC); omitted without a mute

	## When to use
	Alerts now or in any past interval up to 1 hour: always one call (default window 15 minutes).

	## When not to use
	- A single snapshot longer than 1 hour (e.g. 90 minutes, 2 hours): do not call `get_alerts`; explain the 3600-second limit instead of shortening or splitting the interval
	- Sampled firing history with start_time, end_time, step and optional rule_name: `get_alert_rule_state`
	- Rule definitions: `get_alert_config`
	- Only a count of firing alerts: `get_workspace_overview`

	## Pairs well with
	- `get_alert_config` (rule details)
	- `get_entity_alert_rules` (PromQL behind a rule)
	- `get_current_time` (evaluation time)

	## Output shape
	Text listing each alert rule with its group, state, severity and alert instances.

	## Known traps
	time_iso is the end of the interval, never its start.
