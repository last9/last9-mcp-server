Resolve `range` before constructing absolute query bounds. Use the returned UTC RFC3339 iso values for `start_time_iso`/`end_time_iso`. Omit range for now.

Accepts last/past durations (s, m, h, d, w up to 366d), today since local midnight, all yesterday, since <point>, or <point> to <point>. Points accept RFC3339, a date, today, yesterday or the latest weekday including today, with optional clock time.

A final zone overrides timezone for both bounds, e.g. "since yesterday 9am IST". Use IANA names for ambiguous CST. IST = Asia/Kolkata. Set `timezone` for local dates. Omitting it uses `_meta.last9/client-timezone`; UTC is the fallback. Times include epoch_seconds and non-UTC local values.