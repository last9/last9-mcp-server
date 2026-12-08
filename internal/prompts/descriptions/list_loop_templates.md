List Loops templates agents can create from (launch jobs and ops pack). Prefer a template over a blank graph.

Returns `{"templates": [{"slug", "name", "required_params", "connectors", "capability"}], "count"}`. Pass optional `capability` to narrow. Use a template `slug` and its `required_params` as create `params` keys; never invent Slack channels or recipients.