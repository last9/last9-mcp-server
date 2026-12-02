Run a sandboxed JavaScript snippet that calls Last9 read-only tools, filters/joins/aggregates their responses in an isolated worker, and returns only the distilled result.

## Available API
- `last9.<tool_name>(args)` — call any admitted read-only tool (discover names and arguments with `search_tools`). Returns parsed JSON (or string) and throws on tool error so you can `try/catch`.
- `last9.call(name, args)` — call a read-only tool by dynamic name.
- `last9.parallel(specs)` — run multiple read-only calls concurrently; pass an array or object of `{ tool, args }` entries and receive results in the same shape.
- `last9.tools()` — list all callable read-only tool names.
- `console.log(...)` / `text(...)` or `return value` — emit the final result.

## Rules
- Only read-only tools are available inside `execute_code`. Call write/mutation tools directly as normal MCP tools so approval prompts apply.
- No filesystem, network, or environment access exists in the sandbox.
- Tool return shapes vary (some return JSON arrays/objects, others return formatted text/Markdown strings). Check `typeof res` or `Array.isArray(res)` before calling `.filter()`/`.map()`, and inspect or return text snippets when a tool returns a string.
- Limits: max 20 tool calls per run, 5 concurrent calls, 10 MiB cumulative raw tool output, 45s timeout, 64 MiB worker allocation headroom, 32 KiB output cap. Filter and aggregate inside the script before returning.
