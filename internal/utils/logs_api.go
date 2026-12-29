package utils

// LogsQueryAdvice is the upstream error advice every logjson query tool shares.
var LogsQueryAdvice = UpstreamAdvice{
	SchemaHint:    LogsPipelineSchemaHint,
	DiscoveryTool: "get_log_attributes_for_pipeline",
}

const LogsPipelineSchemaHint = `Pipeline stage schema: every stage needs "type" (filter | parse | aggregate | window_aggregate). filter: {"type":"filter","query":{"$and":[{"$eq":["ServiceName","svc"]},{"$containsWords":["Body","text"]}]}}. Field names are exact: ServiceName (not service_name), Body, SeverityText; attributes['name'] / resources['name'] for others. Body-derived JSON fields need a parse stage first. $regex and regexp parse patterns are RE2 (no lookaround or backreferences). To get exact field names + required parse stages for your scope, call get_log_attributes_for_pipeline with your filter stages.`
