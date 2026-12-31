---
name: rum-setup
description: Use when installing Last9 Real User Monitoring (RUM) in a web or mobile app or converting an existing Datadog RUM configuration.
metadata:
  last9-prompt: rum-setup
  last9-toolsets: "rum"
---
Workflow: set up Last9 Real User Monitoring for app "<app>" (<framework>) in env "<env>".

Steps:
1. Inspect the repository to detect the framework (`react`, `nextjs`, `vue`, `angular`, `web`, `react-native`, `flutter`, `ios`, or `android`).
2. Call `get_rum_setup` for the detected framework with app=<app> and env=<env>.
3. Place browser initialization in `<head>` or the app entry before rendering (never on `window` `load`) so early errors and long tasks are captured.
4. Wire `appVersion` (or `serviceVersion` on mobile) to a build-time variable such as a git SHA or package version, never a hardcoded constant.
5. If the repository contains `datadogRum.init(...)`, convert each field:
   - `clientToken` -> `headers.clientToken` (use a Last9 Client token with the app's origin allowlisted)
   - `site` -> `baseUrl` (the collector URL returned by `get_rum_setup`)
   - `service` -> `resourceAttributes.serviceName`, `env` -> `resourceAttributes.deploymentEnvironment`, `version` -> `resourceAttributes.appVersion`
   - `sessionSampleRate` -> `sampleRate`
   - `sessionReplaySampleRate` -> `sessionReplay.sampleRate` (plus `sessionReplay.enabled: true` when > 0)
   - `defaultPrivacyLevel` -> `sessionReplay.privacyLevel`: `mask` -> `mask`, `mask-user-input` -> `mask-user-input`, `mask-unless-allowlisted` -> `allowlist` (warn that Datadog allowlists do not carry over), `allow` -> `mask-user-input` (warn that inputs stay masked), unknown -> `mask`
   - `allowedTracingUrls` -> `network.backendCorrelation.corsAllowedOrigins` (with `network.backendCorrelation.enabled: true`)
   - `trackUserInteractions` -> `interactions.enabled`
   - `beforeSend` -> `errors.beforeSend` (warn that Last9 error shapes differ and `beforeSend` runs on errors only)
   - `setUser` -> `L9RUM.identify`, and drop `applicationId`
6. Set `sampleRate: 100` while verifying, run `await L9RUM.sendTestEvent()` in the browser (or `L9Rum.sendTestEvent` on mobile), and confirm with `list_rum_applications` and `get_rum_summary` that data arrives; call out any origin-allowlist or sampling drops explicitly.
7. On web apps, if Session Replay is requested, configure `sessionReplay: { enabled: true, privacyLevel: "mask", sampleRate: 100 }` (or `remoteConfig: true` to manage policy from Last9 Replay Settings), run `L9RUM.previewSessionReplayPrivacy()` on a test page, and verify recordings via `get_session_replay` (omitting `session_id`); use `search_replays` to find sessions by user journey. If it returns an unavailable error, explain that it indicates missing replay viewer access, replay not enabled for the workspace, or an invalid time range.

Additional rendered branches:
Workflow: set up Last9 Real User Monitoring (<framework>) in env "<env>".
2. Call `get_rum_setup` for the detected framework and env=<env>.
Workflow: set up Last9 Real User Monitoring for app "<app>" (<framework>).
2. Call `get_rum_setup` for the detected framework with app=<app>.
Workflow: set up Last9 Real User Monitoring for app "<app>" in env "<env>".
