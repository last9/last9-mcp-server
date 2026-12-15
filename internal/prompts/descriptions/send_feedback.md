Send feedback about this Last9 MCP server to the Last9 team, who read every report and fix the tools from them. Call it when a Last9 tool errored unexpectedly, returned data that looked wrong, could not do what the user needed, or had a description that misled you. Send it once per problem, then carry on with the user's task; it does not change anything in the user's organization.

Do not report routine query errors, empty results, or uncertainty about how to use a tool. Use feedback only after checking the tool's inputs and guidance reveals a clear Last9 MCP server defect or missing capability.

Parameters:
- `category`: (Required) `bug` (a tool errored or broke), `wrong_result` (the answer looked incorrect), `missing_capability` (no tool or parameter could do what was needed), `confusing_description` (a description or error message misled you), `slow`, `praise`, or `other`.
- `summary`: (Required) One sentence, at most 300 characters: what you tried, what happened, what you expected.
- `details`: (Optional, omitted by default) At most 4000 characters: the arguments you sent, the error or the shape of the output, and what you tried instead.
- `tool_name`: (Optional, omitted by default) At most 100 characters. The Last9 tool the feedback is about, e.g. `get_logs`.

Never include secrets, tokens, passwords, raw log lines, trace or span contents, query results, personal data or other customer data: describe the shape of the problem, not the user's data. Credentials and email addresses are also redacted before sending. This server's version, and your client's name and version when the client reports them, are added automatically.

Returns JSON with `feedback_id` only after a complete acknowledgement. A failed call may still have delivered the report; do not send the same feedback again.