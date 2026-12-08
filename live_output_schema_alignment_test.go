package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/google/jsonschema-go/jsonschema"
	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const liveSchemaReportPath = "testdata/live-output-schema-report.json"

const liveSchemaCallTimeout = 2 * time.Minute

func TestLiveOutputSchemaAlignment(t *testing.T) {
	cfg := utils.SetupTestConfigOrSkip(t)
	session := connectLiveToolSession(t, cfg)
	targets := liveSchemaTargets(t, session)
	if len(targets) == 0 {
		t.Fatal("no read tools with an output schema")
	}

	var seeds liveSchemaSeeds
	var tools []liveSchemaToolReport
	for _, tool := range targets {
		row := checkLiveOutputSchema(t, session, tool, seeds)
		if row.Status == "PASS" || row.Status == "ISSUES" || row.Content != nil {
			harvestLiveSchemaSeeds(tool.Name, row.Content, &seeds)
		}
		row.Content = nil
		tools = append(tools, row)
	}

	report := liveSchemaReport{Tools: tools}
	for _, row := range tools {
		switch row.Status {
		case "PASS":
			report.Pass++
		case "ISSUES":
			report.Issues++
		case "SKIPPED":
			report.Skipped++
		default:
			report.Error++
		}
	}
	writeLiveSchemaReport(t, report)
	summary := formatLiveSchemaSummary(report)
	t.Log(summary)
	if report.Issues > 0 {
		t.Error(summary)
	}
}

func connectLiveToolSession(t *testing.T, cfg *models.Config) *mcp.ClientSession {
	t.Helper()
	server, err := last9mcp.NewServerWithOptions("last9-mcp-live-schema", Version, last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	if _, err := registerAllTools(server, *cfg); err != nil {
		t.Fatalf("register tools: %v", err)
	}
	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("connect server: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "live-schema", Version: Version}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("connect client: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func liveSchemaTargets(t *testing.T, session *mcp.ClientSession) []*mcp.Tool {
	t.Helper()
	var tools []*mcp.Tool
	for tool, err := range session.Tools(context.Background(), nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			continue
		}
		tools = append(tools, tool)
	}
	sort.Slice(tools, func(i, j int) bool {
		if liveSchemaRank(tools[i].Name) != liveSchemaRank(tools[j].Name) {
			return liveSchemaRank(tools[i].Name) < liveSchemaRank(tools[j].Name)
		}
		return tools[i].Name < tools[j].Name
	})
	return tools
}

func liveSchemaRank(name string) int {
	switch name {
	case "get_current_time":
		return 0
	case "get_workspace_overview":
		return 1
	case "list_datasources":
		return 2
	case "get_service_summary":
		return 3
	case "get_databases":
		return 4
	case "grafana_list_folders":
		return 5
	case "list_dashboards":
		return 6
	default:
		return 100
	}
}

type liveSchemaSeeds struct {
	service     string
	env         string
	datasource  string
	dbSystem    string
	folderUID   string
	dashboardID string
}

type liveSchemaReport struct {
	Pass    int                    `json:"pass"`
	Issues  int                    `json:"issues"`
	Skipped int                    `json:"skipped"`
	Error   int                    `json:"error"`
	Tools   []liveSchemaToolReport `json:"tools"`
}

type liveSchemaToolReport struct {
	Name       string               `json:"name"`
	Status     string               `json:"status"`
	Reason     string               `json:"reason,omitempty"`
	Mismatches []liveSchemaMismatch `json:"mismatches,omitempty"`
	Content    any                  `json:"-"`
}

type liveSchemaMismatch struct {
	Path string `json:"path"`
	Got  string `json:"got"`
	Want string `json:"want"`
}

func checkLiveOutputSchema(t *testing.T, session *mcp.ClientSession, tool *mcp.Tool, seeds liveSchemaSeeds) liveSchemaToolReport {
	t.Helper()
	row := liveSchemaToolReport{Name: tool.Name, Status: "ERROR"}
	if tool.Name == "execute_code" {
		row.Status = "SKIPPED"
		row.Reason = "sandbox tool; output is not an API payload"
		return row
	}
	if tool.Name == "send_feedback" {
		row.Status = "SKIPPED"
		row.Reason = "feedback tool; a successful call would send a report"
		return row
	}
	if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
		row.Status = "SKIPPED"
		row.Reason = "write tool; only invalid arguments are checked"
		return row
	}
	args, skip := liveSchemaArgs(tool, seeds)
	if skip != "" {
		row.Status = "SKIPPED"
		row.Reason = skip
		return row
	}
	ctx, cancel := context.WithTimeout(context.Background(), liveSchemaCallTimeout)
	defer cancel()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool.Name, Arguments: args})
	if err != nil {
		if strings.Contains(err.Error(), "validating tool output") {
			row.Status = "ISSUES"
			row.Mismatches = scrubOutputSchemaError(err.Error())
			return row
		}
		row.Reason = publicToolReason(err.Error())
		return row
	}
	if result == nil || result.IsError {
		row.Reason = "tool returned an error"
		if result != nil {
			row.Reason = publicToolReason(toolResultText(result))
		}
		return row
	}
	if tool.OutputSchema == nil {
		row.Status = "PASS"
		if result.StructuredContent != nil {
			row.Content = result.StructuredContent
		} else {
			row.Content = parsedToolJSON(result)
		}
		return row
	}
	if result.StructuredContent == nil {
		row.Status = "ISSUES"
		row.Reason = "output schema set but call returned no structured content"
		return row
	}
	row.Content = result.StructuredContent
	schema := schemaAsMap(t, tool.OutputSchema)
	validateErr := validateLiveStructured(tool.OutputSchema, result.StructuredContent)
	if validateErr == nil {
		row.Status = "PASS"
		return row
	}
	budget := 25
	var mismatches []liveSchemaMismatch
	walkLiveSchema(jsonSchemaInstance(result.StructuredContent), schema, schema, "$", &mismatches, &budget)
	if len(mismatches) == 0 {
		mismatches = scrubOutputSchemaError(validateErr.Error())
	}
	row.Status = "ISSUES"
	row.Mismatches = mismatches
	return row
}

func liveSchemaArgs(tool *mcp.Tool, seeds liveSchemaSeeds) (map[string]any, string) {
	schema := map[string]any{}
	if tool.InputSchema != nil {
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return nil, "input schema is not JSON"
		}
		if err := json.Unmarshal(raw, &schema); err != nil {
			return nil, "input schema is not an object"
		}
	}
	props, _ := schema["properties"].(map[string]any)
	args := map[string]any{}
	for _, field := range stringList(schema["required"]) {
		value, ok := fillLiveSchemaRequired(tool.Name, field, seeds)
		if !ok {
			return nil, "required " + field + " is not discoverable"
		}
		args[field] = value
	}
	if tool.Name != "did_you_mean" {
		if _, ok := props["lookback_minutes"]; ok {
			if _, set := args["lookback_minutes"]; !set {
				if _, hasStart := args["start_time_iso"]; !hasStart {
					if _, hasWindow := args["window"]; !hasWindow {
						args["lookback_minutes"] = 15
					}
				}
			}
		}
	}
	if _, ok := props["service_name"]; ok && args["service_name"] == nil && seeds.service != "" {
		args["service_name"] = seeds.service
	}
	if tool.Name == "analyze_change_impact" && seeds.service != "" {
		args["service"] = seeds.service
		args["timestamp"] = time.Now().UTC().Format(time.RFC3339)
	}
	if _, ok := props["match_query"]; ok && args["match_query"] == nil && (tool.Name == "prometheus_labels" || tool.Name == "prometheus_label_values") {
		args["match_query"] = "up"
	}
	if _, ok := props["latency_threshold_ms"]; ok && args["latency_threshold_ms"] == nil {
		args["latency_threshold_ms"] = 100
	}
	if tool.Name == "get_dashboard" && seeds.dashboardID != "" {
		args["id"] = seeds.dashboardID
	}
	if _, ok := props["limit"]; ok && args["limit"] == nil {
		switch tool.Name {
		case "get_service_summary", "get_service_operations_summary", "get_exceptions":
			args["limit"] = 5
		}
	}
	return args, ""
}

func fillLiveSchemaRequired(tool, field string, seeds liveSchemaSeeds) (any, bool) {
	switch field {
	case "service_name", "service":
		if seeds.service == "" {
			return nil, false
		}
		return seeds.service, true
	case "env", "environment":
		if seeds.env == "" {
			return nil, false
		}
		return seeds.env, true
	case "datasource":
		if seeds.datasource == "" {
			return nil, false
		}
		return seeds.datasource, true
	case "query":
		switch tool {
		case "prometheus_range_query", "prometheus_instant_query", "prometheus_labels", "prometheus_label_values":
			return "up", true
		case "did_you_mean", "search_docs", "grafana_search_dashboards":
			return "latency", true
		default:
			return nil, false
		}
	case "metric":
		if tool == "describe_metric" {
			return "trace_endpoint_count", true
		}
		return "up", true
	case "window_minutes":
		return 15, true
	case "comparison_mode":
		return "latency", true
	case "label":
		return "__name__", true
	case "rule_type":
		return "logs_extract", true
	case "folder_uid":
		if seeds.folderUID == "" {
			return nil, false
		}
		return seeds.folderUID, true
	case "db_system":
		if seeds.dbSystem == "" {
			return nil, false
		}
		return seeds.dbSystem, true
	case "step":
		return 60, true
	case "pipeline":
		if seeds.service == "" {
			return nil, false
		}
		return []any{map[string]any{
			"type": "filter",
			"query": map[string]any{"$and": []any{
				map[string]any{"$eq": []any{"ServiceName", seeds.service}},
			}},
		}}, true
	case "start_time":
		return time.Now().Add(-15 * time.Minute).Unix(), true
	case "end_time":
		return time.Now().Unix(), true
	case "start_time_iso":
		return time.Now().Add(-15 * time.Minute).UTC().Format(time.RFC3339), true
	case "end_time_iso":
		return time.Now().UTC().Format(time.RFC3339), true
	default:
		return nil, false
	}
}

func harvestLiveSchemaSeeds(name string, content any, seeds *liveSchemaSeeds) {
	if content == nil {
		return
	}
	raw, err := json.Marshal(content)
	if err != nil {
		return
	}
	switch name {
	case "get_workspace_overview":
		var body struct {
			Environments []string `json:"environments"`
		}
		if json.Unmarshal(raw, &body) == nil && seeds.env == "" && len(body.Environments) > 0 {
			seeds.env = body.Environments[0]
		}
	case "list_datasources":
		var body struct {
			Datasources []struct {
				Name      string `json:"name"`
				IsDefault bool   `json:"is_default"`
			} `json:"datasources"`
		}
		if json.Unmarshal(raw, &body) != nil {
			return
		}
		for _, ds := range body.Datasources {
			if seeds.datasource == "" || ds.IsDefault {
				seeds.datasource = ds.Name
			}
			if ds.IsDefault {
				break
			}
		}
	case "get_service_summary":
		var body struct {
			Rows []struct {
				Service string `json:"service"`
				Env     string `json:"env"`
			} `json:"rows"`
		}
		if json.Unmarshal(raw, &body) != nil || len(body.Rows) == 0 {
			return
		}
		if seeds.service == "" {
			seeds.service = body.Rows[0].Service
		}
		if seeds.env == "" {
			seeds.env = body.Rows[0].Env
		}
	case "get_databases":
		var databases struct {
			Databases []struct {
				DBSystem string `json:"db_system"`
			} `json:"databases"`
		}
		if json.Unmarshal(raw, &databases) == nil && seeds.dbSystem == "" && len(databases.Databases) > 0 {
			seeds.dbSystem = databases.Databases[0].DBSystem
		}
	case "list_dashboards":
		var page struct {
			Dashboards []struct {
				ID string `json:"id"`
			} `json:"dashboards"`
		}
		if json.Unmarshal(raw, &page) == nil && seeds.dashboardID == "" && len(page.Dashboards) > 0 {
			seeds.dashboardID = page.Dashboards[0].ID
		}
	case "grafana_list_folders":
		var folders struct {
			Folders []struct {
				UID string `json:"uid"`
			} `json:"folders"`
		}
		if json.Unmarshal(raw, &folders) == nil && seeds.folderUID == "" && len(folders.Folders) > 0 {
			seeds.folderUID = folders.Folders[0].UID
		}
	}
}

func parsedToolJSON(result *mcp.CallToolResult) any {
	text := strings.TrimSpace(toolResultText(result))
	if text == "" || !json.Valid([]byte(text)) {
		return nil
	}
	var parsed any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil
	}
	return parsed
}

func validateLiveStructured(schemaAny, content any) error {
	raw, err := json.Marshal(schemaAny)
	if err != nil {
		return err
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		return err
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return err
	}
	instance := jsonSchemaInstance(content)
	return resolved.Validate(instance)
}

func jsonSchemaInstance(content any) any {
	raw, err := json.Marshal(content)
	if err != nil {
		return content
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var decoded any
	if err := dec.Decode(&decoded); err != nil {
		return content
	}
	converted, err := jsonSchemaNumbers(decoded)
	if err != nil {
		return decoded
	}
	return converted
}

func jsonSchemaNumbers(v any) (any, error) {
	switch v := v.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i, nil
		}
		if u, err := strconv.ParseUint(v.String(), 10, 64); err == nil {
			return u, nil
		}
		f, err := v.Float64()
		if err != nil {
			return nil, err
		}
		return f, nil
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, value := range v {
			converted, err := jsonSchemaNumbers(value)
			if err != nil {
				return nil, err
			}
			out[key] = converted
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, value := range v {
			converted, err := jsonSchemaNumbers(value)
			if err != nil {
				return nil, err
			}
			out[i] = converted
		}
		return out, nil
	default:
		return v, nil
	}
}

func walkLiveSchema(inst any, schema, root map[string]any, path string, out *[]liveSchemaMismatch, budget *int) {
	if schema == nil || *budget <= 0 {
		return
	}
	if ref, ok := schema["$ref"].(string); ok {
		if target := resolveLiveSchemaRef(root, ref); target != nil {
			walkLiveSchema(inst, target, root, path, out, budget)
		}
		return
	}
	for _, branch := range schemaBranches(schema, "allOf") {
		walkLiveSchema(inst, branch, root, path, out, budget)
	}
	if branches := schemaBranches(schema, "anyOf"); len(branches) > 0 {
		walkLiveSchemaUnion(inst, branches, root, path, out, budget)
		return
	}
	if branches := schemaBranches(schema, "oneOf"); len(branches) > 0 {
		walkLiveSchemaUnion(inst, branches, root, path, out, budget)
		return
	}
	types := schemaTypeList(schema)
	got := jsonKind(inst)
	if len(types) > 0 && !schemaTypeAllows(got, types) {
		addLiveSchemaMismatch(out, budget, path, got, strings.Join(types, "|"))
		return
	}
	if got == "null" {
		return
	}
	switch got {
	case "object":
		obj, _ := inst.(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		for name, sub := range props {
			subSchema, _ := sub.(map[string]any)
			if value, ok := obj[name]; ok {
				walkLiveSchema(value, subSchema, root, path+"."+name, out, budget)
			}
		}
		for _, name := range stringList(schema["required"]) {
			if _, ok := obj[name]; !ok {
				addLiveSchemaMismatch(out, budget, path+"."+name, "missing", "required")
			}
		}
		walkLiveSchemaExtras(obj, props, schema["additionalProperties"], root, path, out, budget)
	case "array":
		items, ok := schema["items"].(map[string]any)
		if !ok {
			return
		}
		arr, _ := inst.([]any)
		for i, value := range arr {
			walkLiveSchema(value, items, root, fmt.Sprintf("%s[%d]", path, i), out, budget)
		}
	}
}

func walkLiveSchemaUnion(inst any, branches []map[string]any, root map[string]any, path string, out *[]liveSchemaMismatch, budget *int) {
	var best []liveSchemaMismatch
	for _, branch := range branches {
		localBudget := *budget
		var local []liveSchemaMismatch
		walkLiveSchema(inst, branch, root, path, &local, &localBudget)
		if len(local) == 0 {
			return
		}
		if best == nil || len(local) < len(best) {
			best = local
		}
	}
	for _, mismatch := range best {
		addLiveSchemaMismatch(out, budget, mismatch.Path, mismatch.Got, mismatch.Want)
	}
}

func walkLiveSchemaExtras(obj, props map[string]any, extra any, root map[string]any, path string, out *[]liveSchemaMismatch, budget *int) {
	switch extra := extra.(type) {
	case bool:
		if extra {
			return
		}
		var names []string
		for name := range obj {
			if _, known := props[name]; !known {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names {
			addLiveSchemaMismatch(out, budget, path+"."+name, "present", "forbidden")
		}
	case map[string]any:
		var names []string
		for name := range obj {
			if _, known := props[name]; known {
				continue
			}
			names = append(names, name)
		}
		sort.Strings(names)
		if len(names) == 0 {
			return
		}
		walkLiveSchema(obj[names[0]], extra, root, path+".*", out, budget)
	}
}

func schemaBranches(schema map[string]any, key string) []map[string]any {
	list, _ := schema[key].([]any)
	var branches []map[string]any
	for _, branch := range list {
		if sub, ok := branch.(map[string]any); ok {
			branches = append(branches, sub)
		}
	}
	return branches
}

func resolveLiveSchemaRef(root map[string]any, ref string) map[string]any {
	ref = strings.TrimPrefix(ref, "#/")
	var cur any = root
	for _, part := range strings.Split(ref, "/") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = obj[part]
	}
	obj, _ := cur.(map[string]any)
	return obj
}

func schemaTypeList(schema map[string]any) []string {
	switch typed := schema["type"].(type) {
	case string:
		if typed == "" {
			return nil
		}
		return []string{typed}
	case []any:
		var types []string
		for _, value := range typed {
			if text, ok := value.(string); ok {
				types = append(types, text)
			}
		}
		return types
	default:
		return nil
	}
}

func schemaTypeAllows(got string, types []string) bool {
	return slices.Contains(types, got) || (got == "integer" && slices.Contains(types, "number"))
}

func addLiveSchemaMismatch(out *[]liveSchemaMismatch, budget *int, path, got, want string) {
	if *budget <= 0 {
		return
	}
	*out = append(*out, liveSchemaMismatch{Path: path, Got: got, Want: want})
	*budget--
}

func jsonKind(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		if _, err := v.Int64(); err == nil {
			return "integer"
		}
		if _, err := strconv.ParseUint(v.String(), 10, 64); err == nil {
			return "integer"
		}
		return "number"
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "number"
		}
		if v == math.Trunc(v) {
			return "integer"
		}
		return "number"
	case int, int32, int64, uint, uint32, uint64:
		return "integer"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", v)
	}
}

func stringList(v any) []string {
	switch v := v.(type) {
	case []any:
		var out []string
		for _, item := range v {
			if text, ok := item.(string); ok {
				out = append(out, text)
			}
		}
		return out
	case []string:
		return v
	default:
		return nil
	}
}

var (
	liveSchemaPathPattern = regexp.MustCompile(`validating\s+(#/\S+)`)
	liveSchemaTypePattern = regexp.MustCompile(`has type "([^"]+)", want (?:one of )?"([^"]+)"`)
	liveSchemaMissing     = regexp.MustCompile(`required: missing properties: (\[[^\]]*\])`)
	liveSchemaAdditional  = regexp.MustCompile(`unexpected additional properties (\[[^\]]*\])`)
	liveSchemaSecret      = regexp.MustCompile(`(?i)(bearer\s+)\S+|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9._-]+`)
)

func scrubOutputSchemaError(msg string) []liveSchemaMismatch {
	path := "$"
	if paths := liveSchemaPathPattern.FindAllStringSubmatch(msg, -1); len(paths) > 0 {
		path = schemaPointerToJSONPath(paths[len(paths)-1][1])
	}
	if match := liveSchemaTypePattern.FindStringSubmatch(msg); match != nil {
		return []liveSchemaMismatch{{Path: path, Got: match[1], Want: match[2]}}
	}
	if match := liveSchemaMissing.FindStringSubmatch(msg); match != nil {
		return []liveSchemaMismatch{{Path: path, Got: "missing", Want: match[1]}}
	}
	if match := liveSchemaAdditional.FindStringSubmatch(msg); match != nil {
		return []liveSchemaMismatch{{Path: path, Got: "present", Want: "forbidden " + match[1]}}
	}
	return []liveSchemaMismatch{{Path: path, Got: "invalid", Want: "schema"}}
}

func schemaPointerToJSONPath(pointer string) string {
	pointer = strings.TrimPrefix(pointer, "#/")
	pointer = strings.TrimRight(pointer, ":")
	var b strings.Builder
	b.WriteString("$")
	parts := strings.Split(pointer, "/")
	for i := 0; i < len(parts); i++ {
		switch parts[i] {
		case "properties":
			if i+1 < len(parts) {
				i++
				b.WriteString(".")
				b.WriteString(parts[i])
			}
		case "items":
			b.WriteString("[]")
		case "additionalProperties":
			b.WriteString(".*")
		}
	}
	return b.String()
}

func publicToolReason(msg string) string {
	msg = liveSchemaSecret.ReplaceAllString(msg, "[redacted]")
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) > 180 {
		msg = msg[:180] + "..."
	}
	return msg
}

func writeLiveSchemaReport(t *testing.T, report liveSchemaReport) {
	t.Helper()
	body, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatalf("encode report: %v", err)
	}
	body = append(body, '\n')
	if err := os.WriteFile(liveSchemaReportPath, body, 0o644); err != nil {
		t.Fatalf("write report: %v", err)
	}
}

func formatLiveSchemaSummary(report liveSchemaReport) string {
	var b strings.Builder
	fmt.Fprintf(&b, "PASS %d  ISSUES %d  SKIPPED %d  ERROR %d\n", report.Pass, report.Issues, report.Skipped, report.Error)
	for _, tool := range report.Tools {
		switch tool.Status {
		case "PASS":
			fmt.Fprintf(&b, "PASS     %s\n", tool.Name)
		case "ISSUES":
			fmt.Fprintf(&b, "ISSUES   %s\n", tool.Name)
			for _, mismatch := range tool.Mismatches {
				fmt.Fprintf(&b, "         %s  got %s  want %s\n", mismatch.Path, mismatch.Got, mismatch.Want)
			}
		case "SKIPPED":
			fmt.Fprintf(&b, "SKIPPED  %s  %s\n", tool.Name, tool.Reason)
		default:
			fmt.Fprintf(&b, "ERROR    %s  %s\n", tool.Name, tool.Reason)
		}
	}
	fmt.Fprintf(&b, "report %s\n", liveSchemaReportPath)
	return b.String()
}
