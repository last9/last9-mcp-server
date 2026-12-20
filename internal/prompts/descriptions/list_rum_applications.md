List the Real User Monitoring (RUM) applications that sent data: each frontend app, its environment and platform (web, android, ios, flutter, react-native), SDK and app versions, views, sessions, users, error views, last span seen, and setup state.

A RUM application is the `serviceName` set in the browser or mobile SDK. Its data is trace spans, not APM services, so APM tools such as `get_service_environments` do not list it. Call this first, then pass `app` and `env` exactly as returned to the other RUM tools.

Parameters:
- env: (Optional) Exact environment to keep. Default all.
- lookback_minutes: (Optional) Default 1440 (24 hours), maximum 10080 (7 days). Prefer it to ISO bounds for relative windows.
- start_time_iso / end_time_iso: (Optional) RFC3339 bounds; override lookback_minutes.

Output: `applications[]` with `name`, `env`, `platform`, `sdk_versions`, `app_versions` (most frequent first), `views`, `sessions`, `users`, `error_views`, `last_seen`, `setup_state`, and `url` (the app's RUM page). `setup_state` is `active` (a span in the last 15 minutes of the window), `idle`, or `no_spans`. A field that could not be read stays zero and is named in `_warnings`.

A single `app_versions` value such as `1.0.0` across releases means the app reports a constant version; release comparisons then show nothing. No apps at all: install the SDK with `get_rum_setup`.
