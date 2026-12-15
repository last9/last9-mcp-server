Claim a firing alert as token owner (ack) or release it (unack). Copy the exact triple from get_alerts, verified within one hour for ack. Does not resolve, change rules or mute. `mute_until` only records a previously applied deadline.

Requires write scope and editor/admin or enabled viewer acknowledgement. Existing self-claims are safe to retry. Only owner/admin may release or reassign. Returns claim or released and _meta.reference_url.
