List Loops templates agents can create from (launch jobs and ops pack). Prefer a template over a blank graph.

Returns `{"templates": [{"slug", "name", "required_params", "connectors", "capability"}], "count"}`. Pass optional `capability` to narrow. Create from a template `slug` with its required params; never invent Slack channels or recipients.
