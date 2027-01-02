Install instructions for the Last9 RUM SDK: an init snippet for one framework with the application name, environment and this workspace's collector URL filled in, plus the token, origin, version and verification steps.

Parameters:
- framework: (Required) `web` (plain HTML), `react`, `vue`, `angular`, `nextjs`, `react-native`, `flutter`, `ios`, or `android`. Detect it from the repository (package.json, pubspec.yaml, Podfile, build.gradle) before calling.
- app: (Optional) Name to report as `serviceName`; it becomes the app name in `list_rum_applications`. Default `my-app`.
- env: (Optional) Environment to report. Default `production`.

Output: `snippets[]` (`file`, `language`, `code`), `steps[]`, `verify[]`, `base_url`, `base_url_source`, `docs_url`, and `url` (the RUM applications page). Placeholders in angle brackets, such as `<client-web-browser-token>`, are values only the user has: never invent them.

Rules the snippets follow: load and initialize in `<head>` or the app entry, never on window `load`; set the app version from a build-time variable, never a constant; use a Client token scoped to the app's origin, never a server ingestion key. `base_url` is derived from the workspace region; `base_url_source` says when to confirm it in the Last9 UI.

After installing, confirm data arrives with `list_rum_applications`.
