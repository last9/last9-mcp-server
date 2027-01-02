# Last9 plugin

Connect a coding agent to Last9 logs, metrics, traces, exceptions, alerts, and deployment events. Use production telemetry to investigate errors, slow requests, and changes around a deployment while working in your codebase.

This package declares the hosted MCP connection at **https://app.last9.io/api/mcp**. It requires a Last9 account with access to the relevant telemetry. The host manages browser-based OAuth; there are no embedded tokens, organization URL variables, local executables, install scripts, or lifecycle hooks.

## Package formats

- `plugin.json` and `mcp.json`: [Agent Plugins](https://agent-plugins.org) format, supported by Cursor, Codex, GitHub Copilot CLI, and Kiro powers.
- `.claude-plugin/plugin.json`: Claude compatibility manifest, with its native `http` transport spelling.
- `.cursor-plugin/plugin.json`: Cursor compatibility manifest for direct imports of this folder. Direct portable-package imports use the root manifest.

The repository's `.claude-plugin/marketplace.json` points to this folder; Copilot CLI also discovers it. The Cursor marketplace entry, `.cursor-plugin/marketplace.json`, points to the generated `plugins/cursor` bundle instead, so edit its generator (`internal/cmd/generate-plugins`) or assets (`internal/pluginbundle/cursor`) and run `make plugins` to change what Cursor Marketplace users install. A Last9-owned marketplace is an installation source, not acceptance into a vendor's curated catalog. Plugin versions are independent of the npm server version; update the three plugin manifests together when the package changes.

## Test a local installation

In a checkout containing this package, run:

```bash
claude plugin validate ./plugins/last9 --strict
claude --plugin-dir ./plugins/last9
```

Once the package is published on the repository's default branch, users can install it from Last9's own marketplace in Claude Code:

```text
/plugin install last9 --marketplace last9/last9-mcp-server
```

In Claude Code, open `/mcp`, select the Last9 plugin's server, and authenticate. For Kiro, use **Powers → Add Custom Power → Import power from a folder** and select `plugins/last9`. For other clients, use their documented local plugin import with this folder, not the server repository root.

If Last9 is already configured manually, disable that connection before testing the plugin so a successful query cannot accidentally use the old connection. Restore it if testing fails. Confirm the plugin's tools are discovered after sign-in, then try an investigation using a service and environment you can access:

- Why did this service's error rate rise during the last hour?
- Which operations explain this service's latency increase?
- What changed around this deployment, and does the telemetry support a regression?

The package adds no separate skills or slash commands. MCP prompts and resources remain server-owned; their availability in the UI depends on the client.

## Permissions and data handling

Tool calls go to Last9; their results enter the host agent's context and may be processed by its model provider. Use your organization's approved client and permissions. This package does **not** enforce read-only access: the server can expose write tools, including alert and dashboard changes. Review the client's tool permissions before use, require confirmation for writes, and use least-privilege Last9 access. A client prompt or a tool annotation is not a server-side access control.

Do not put credentials or production telemetry in plugin files, public submission tickets, or demo recordings. Use synthetic data and dedicated reviewer access for marketplace testing.

## Submit to a marketplace

Package validation does not establish working OAuth or a live listing. Before submitting, test a clean install, sign-in, a useful read, revoked access, and denied writes in each target host. Supply approved branding, support/privacy/terms links, and reviewer access through the vendor's designated private fields.

| Destination | Submission |
| --- | --- |
| Claude directory | Submit this folder as a Plugin bundle at [the developer portal](https://claude.ai/directory/manage); submit the hosted MCP connector separately. `claude-plugins-official` inclusion has a separate partner route. |
| Cursor Marketplace | Submit the public repository at [marketplace/publish](https://cursor.com/marketplace/publish), using the root marketplace entry for `plugins/cursor`. |
| OpenAI directory / Codex | ZIP the contents of this folder, including hidden compatibility directories, so `plugin.json` is at the archive root. Follow [With MCP submission](https://developers.openai.com/plugins/deploy/submission); complete listing, identity, authentication, and review requirements. |
| Kiro powers | Submit the public package-folder URL through [Submit a power](https://kiro.dev/powers/submit). Confirm the hosted service meets Kiro's non-preview requirement. |

Copilot CLI and VS Code users can add Last9's own marketplace once it is published. Inclusion in a built-in marketplace is separate from that custom installation and from GitHub's MCP Registry.

These are submission routes, not claims of approval or publication. Other harnesses may need different packaging even when they can connect to the same MCP endpoint.

Documentation: [Last9 MCP](https://last9.io/mcp/). Support: [Last9 MCP issues](https://github.com/last9/last9-mcp-server/issues). [Privacy](https://last9.io/privacy/) · [Terms](https://last9.io/terms/). License: Apache-2.0.
