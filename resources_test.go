package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/apm"
	"last9-mcp/internal/apps"
	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/prompts"
	"last9-mcp/internal/toolsets"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestReferenceResourcesAvailableUnderMetricsToolset(t *testing.T) {
	allowed, err := toolsets.Parse("metrics")
	if err != nil {
		t.Fatal(err)
	}

	server, err := last9mcp.NewServerWithOptions("last9-mcp", Version, last9mcp.WithSkipProviderInit())
	if err != nil {
		t.Fatal(err)
	}
	registerReferenceResources(server)

	cfg := models.Config{TokenManager: &auth.TokenManager{}, ToolFilter: toolsets.Filter{Tools: allowed}}
	if _, err := registerAllTools(server, cfg); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "resources-test", Version: Version}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	found := map[string]bool{}
	for res, err := range session.Resources(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		found[res.URI] = true
	}
	for _, uri := range []string{resourceURILogjson, resourceURITracejson, resourceURIServiceLogs, resourceURIMetrics, resourceURIInvestigation, resourceURIAlerting} {
		if !found[uri] {
			t.Errorf("resource %q missing under metrics toolset", uri)
		}
	}

	read, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURILogjson})
	if err != nil {
		t.Fatalf("resources/read logjson: %v", err)
	}
	if len(read.Contents) == 0 || len(read.Contents[0].Text) < 1000 {
		t.Fatalf("logjson resource body too short: %#v", read.Contents)
	}

	metricsRead, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURIMetrics})
	if err != nil {
		t.Fatalf("resources/read metrics: %v", err)
	}
	if len(metricsRead.Contents) == 0 || len(metricsRead.Contents[0].Text) < 500 {
		t.Fatalf("metrics resource body too short: %#v", metricsRead.Contents)
	}

	traceRead, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURITracejson})
	if err != nil {
		t.Fatalf("resources/read tracejson: %v", err)
	}
	if len(traceRead.Contents) == 0 || len(traceRead.Contents[0].Text) < 1000 {
		t.Fatalf("tracejson resource body too short: %#v", traceRead.Contents)
	}

	serviceLogsRead, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURIServiceLogs})
	if err != nil {
		t.Fatalf("resources/read service_logs: %v", err)
	}
	if len(serviceLogsRead.Contents) == 0 || len(serviceLogsRead.Contents[0].Text) < 500 {
		t.Fatalf("service_logs resource body too short: %#v", serviceLogsRead.Contents)
	}

	investigationRead, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURIInvestigation})
	if err != nil {
		t.Fatalf("resources/read investigation: %v", err)
	}
	if len(investigationRead.Contents) == 0 || len(investigationRead.Contents[0].Text) < 500 {
		t.Fatalf("investigation resource body too short: %#v", investigationRead.Contents)
	}

	alertingRead, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURIAlerting})
	if err != nil {
		t.Fatalf("resources/read alerting: %v", err)
	}
	if len(alertingRead.Contents) == 0 || alertingRead.Contents[0].Text != prompts.AlertingReference {
		t.Fatalf("alerting resource body does not match the embedded manual: %#v", alertingRead.Contents)
	}

	_, err = session.ReadResource(ctx, &mcp.ReadResourceParams{URI: "last9://reference/nope"})
	if err == nil {
		t.Fatal("expected error for unknown resource URI")
	}
	var wireErr *jsonrpc.Error
	if !errors.As(err, &wireErr) || wireErr.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("unknown resource error = %v, want JSON-RPC %d", err, jsonrpc.CodeInvalidParams)
	}
}

func TestMetricChartAdvertisedOnlyToAppsClients(t *testing.T) {
	for _, tc := range []struct {
		name string
		caps *mcp.ClientCapabilities
		want bool
	}{
		{name: "absent capability", caps: &mcp.ClientCapabilities{}},
		{name: "Apps MIME type", caps: &mcp.ClientCapabilities{Extensions: map[string]any{mcpAppsExtension: map[string]any{"mimeTypes": []any{"text/html;profile=mcp-app"}}}}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newRegisterTestServer(t)
			registerReferenceResources(server)
			gate := newToolGate(toolsets.Filter{})
			if err := registerIfAllowed(server, gate, &mcp.Tool{Name: "prometheus_range_query", Annotations: readOnlyTool("Prometheus Range Query")}, noopHandler); err != nil {
				t.Fatal(err)
			}
			if err := gate.registerAdmitted(); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			clientTransport, serverTransport := mcp.NewInMemoryTransports()
			ss, err := server.Server.Connect(ctx, serverTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ss.Close()
			client := mcp.NewClient(&mcp.Implementation{Name: "apps-test", Version: Version}, &mcp.ClientOptions{Capabilities: tc.caps})
			session, err := client.Connect(ctx, clientTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()

			var chartResource bool
			for resource, err := range session.Resources(ctx, nil) {
				if err != nil {
					t.Fatal(err)
				}
				chartResource = chartResource || resource.URI == resourceURIMetricChart
			}
			if chartResource != tc.want {
				t.Errorf("chart resource advertised = %v, want %v", chartResource, tc.want)
			}
			if !tc.want {
				if _, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURIMetricChart}); err == nil {
					t.Fatal("ordinary client read chart resource")
				}
			}
			if tc.want {
				read, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURIMetricChart})
				if err != nil {
					t.Fatal(err)
				}
				if len(read.Contents) != 1 || read.Contents[0].MIMEType != "text/html;profile=mcp-app" {
					t.Fatalf("unexpected chart resource: %+v", read.Contents)
				}
				body := read.Contents[0].Text
				if len(body) > 32*1024 {
					t.Errorf("chart resource body = %d bytes, want at most 32 KiB", len(body))
				}
				for _, want := range []string{"MCP Apps 2025-11-21 bridge", "structuredContent", "prefers-color-scheme:dark", "ui/initialize"} {
					if !strings.Contains(body, want) {
						t.Errorf("chart resource missing %q", want)
					}
				}
				if strings.Contains(body, "src=\"http") || strings.Contains(body, "href=\"http") {
					t.Error("chart resource loads an external URL")
				}
			}
			tools, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range tools.Tools {
				if tool.Name != "prometheus_range_query" {
					continue
				}
				_, linked := tool.Meta["ui"]
				if linked != tc.want {
					t.Errorf("tool UI metadata = %v, want %v", linked, tc.want)
				}
				legacyURI, hasLegacyURI := tool.Meta["ui/resourceUri"].(string)
				if hasLegacyURI != tc.want || (tc.want && legacyURI != resourceURIMetricChart) {
					t.Errorf("tool compat ui/resourceUri = %q (%v), want %v", legacyURI, hasLegacyURI, tc.want)
				}
			}
		})
	}
}

func TestHasAppsCapability(t *testing.T) {
	for _, tc := range []struct {
		name string
		caps *mcp.ClientCapabilities
		want bool
	}{
		{name: "absent capability", caps: &mcp.ClientCapabilities{}},
		{name: "malformed capability", caps: &mcp.ClientCapabilities{Extensions: map[string]any{mcpAppsExtension: "yes"}}},
		{name: "empty capability", caps: &mcp.ClientCapabilities{Extensions: map[string]any{mcpAppsExtension: map[string]any{}}}},
		{name: "unsupported MIME type", caps: &mcp.ClientCapabilities{Extensions: map[string]any{mcpAppsExtension: map[string]any{"mimeTypes": []any{"text/plain"}}}}},
		{name: "Apps MIME type", caps: &mcp.ClientCapabilities{Extensions: map[string]any{mcpAppsExtension: map[string]any{"mimeTypes": []any{mcpAppsMIMEType}}}}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasAppsCapability(tc.caps); got != tc.want {
				t.Errorf("hasAppsCapability = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMetricChartStructuredContentMatchesClientCapability(t *testing.T) {
	upstream := typedPromServer(t, true)
	defer upstream.Close()
	cfg := typedOutputConfig(upstream.URL)
	for _, tc := range []struct {
		name string
		caps *mcp.ClientCapabilities
		apps bool
	}{
		{name: "absent capability", caps: &mcp.ClientCapabilities{}},
		{name: "Apps MIME type", caps: &mcp.ClientCapabilities{Extensions: map[string]any{mcpAppsExtension: map[string]any{"mimeTypes": []any{"text/html;profile=mcp-app"}}}}, apps: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newRegisterTestServer(t)
			gate := newToolGate(toolsets.Filter{})
			outputSchema, err := structuredRangeOutputSchema()
			if err != nil {
				t.Fatal(err)
			}
			if err := registerIfAllowed(server, gate, &mcp.Tool{Name: "prometheus_range_query", InputSchema: apm.PromqlRangeQueryInputSchema(), OutputSchema: outputSchema}, withStructuredRangeSeries(apm.NewPromqlRangeQueryHandler(upstream.Client(), cfg))); err != nil {
				t.Fatal(err)
			}
			if err := gate.registerAdmitted(); err != nil {
				t.Fatal(err)
			}
			server.Server.AddReceivingMiddleware(mcpAppsMiddleware)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			clientTransport, serverTransport := mcp.NewInMemoryTransports()
			serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer serverSession.Close()
			client := mcp.NewClient(&mcp.Implementation{Name: "apps-test", Version: Version}, &mcp.ClientOptions{Capabilities: tc.caps})
			session, err := client.Connect(ctx, clientTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()

			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "prometheus_range_query", Arguments: map[string]any{"query": "up", "lookback_minutes": 5}})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			if tc.apps {
				if !bytes.Contains(raw, []byte(`"query":"up"`)) || !bytes.Contains(raw, []byte(`"timestamp":1700000000`)) {
					t.Fatalf("Apps structured content = %s, want chart payload", raw)
				}
			} else if bytes.Contains(raw, []byte(`"query"`)) || !bytes.Contains(raw, []byte(`[1700000000,"4"]`)) {
				t.Fatalf("ordinary structured content = %s, want raw typed series", raw)
			}
		})
	}
}

func TestMetricChartModuleBindsApp(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	prelude := `globalThis.window={addEventListener(){},parent:{postMessage(){}}};globalThis.document={querySelector(){return {}}};`
	cmd := exec.Command(node, "--input-type=module")
	cmd.Stdin = strings.NewReader(prelude + metricChartModule(t) + ";process.exit(0)")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("execute assembled metric chart module: %v: %s", err, output)
	}
}

func TestMetricChartBridgeDoesNotDispatchUntrustedMethodNames(t *testing.T) {
	if strings.Contains(apps.BridgeJS(), "handlers.get(message.method)") {
		t.Fatal("bridge dispatches a host-controlled method name")
	}
}

func TestMetricChartBridgeCompletesHandshake(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	prelude := `
let listener,initialized=false;
const parent={postMessage(message){
  if(message.method==='ui/initialize')queueMicrotask(()=>listener({source:parent,data:{jsonrpc:'2.0',id:message.id,result:{hostContext:{theme:'dark'}}}}));
  if(message.method==='ui/notifications/initialized')initialized=true;
}};
globalThis.window={addEventListener(name,handler){if(name==='message')listener=handler},parent};
globalThis.document={documentElement:{dataset:{},style:{setProperty(){}}},querySelector(){return {}}};
`
	assertion := `
await new Promise(resolve=>setTimeout(resolve,0));
if(!initialized)throw new Error('initialized notification missing');
if(app.getHostContext().theme!=='dark')throw new Error('host context missing');
process.exit(0);
`
	cmd := exec.Command(node, "--input-type=module")
	cmd.Stdin = strings.NewReader(prelude + metricChartModule(t) + assertion)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("complete metric chart bridge handshake: %v: %s", err, output)
	}
}

func TestMetricChartReportsSizeAndAnswersTeardown(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	prelude := `
let listener,resizeObserver;
const messages=[];
const parent={postMessage(message){
  messages.push(message);
  if(message.method==='ui/initialize')queueMicrotask(()=>listener({source:parent,data:{jsonrpc:'2.0',id:message.id,result:{hostContext:{}}}}));
  if(message.method==='ui/open-link')queueMicrotask(()=>listener({source:parent,data:{jsonrpc:'2.0',id:message.id,result:{}}}));
}};
const root={dataset:{},style:{setProperty(){}},getBoundingClientRect(){return {height:292}}};
globalThis.requestAnimationFrame=callback=>callback();
globalThis.ResizeObserver=class {constructor(callback){resizeObserver=callback}observe(){}disconnect(){}};
globalThis.window={innerWidth:800,addEventListener(name,handler){if(name==='message')listener=handler},parent};
globalThis.document={documentElement:root,body:{},querySelector(){return {}}};
`
	assertion := `
await new Promise(resolve=>setTimeout(resolve,0));
const size=messages.find(message=>message.method==='ui/notifications/size-changed');
if(size?.params?.width!==800||size?.params?.height!==292)throw new Error('size notification missing');
let toolResult,hostContext;
app.ontoolresult=result=>toolResult=result;
app.onhostcontextchanged=context=>hostContext=context;
listener({source:parent,data:{jsonrpc:'2.0',method:'ui/notifications/tool-result',params:{structuredContent:{query:'up'}}}});
listener({source:parent,data:{jsonrpc:'2.0',method:'ui/notifications/host-context-changed',params:{theme:'dark'}}});
if(toolResult?.structuredContent?.query!=='up')throw new Error('tool result missing');
if(hostContext?.theme!=='dark'||app.getHostContext().theme!=='dark')throw new Error('host context update missing');
await app.openLink({url:'https://example.com'});
if(!messages.some(message=>message.method==='ui/open-link'&&message.params.url==='https://example.com'))throw new Error('open-link request missing');
listener({source:parent,data:{jsonrpc:'2.0',id:99,method:'ui/resource-teardown',params:{}}});
await new Promise(resolve=>setTimeout(resolve,0));
const teardown=messages.find(message=>message.id===99&&Object.hasOwn(message,'result'));
if(!teardown||Object.keys(teardown.result).length)throw new Error('teardown response missing');
resizeObserver();
process.exit(0);
`
	cmd := exec.Command(node, "--input-type=module")
	cmd.Stdin = strings.NewReader(prelude + metricChartModule(t) + assertion)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("complete metric chart lifecycle: %v: %s", err, output)
	}
}

func TestMetricChartRendersManySeries(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	prelude := `
const labels=[];
const context={scale(){},beginPath(){},moveTo(){},lineTo(){},stroke(){},fillText(text){labels.push(text)},measureText(){return {width:10}}};
const canvas={clientWidth:800,clientHeight:260,getContext(){return context}};
globalThis.devicePixelRatio=1;
globalThis.getComputedStyle=()=>({getPropertyValue(){return ''},color:'#202124'});
globalThis.window={addEventListener(){},parent:{postMessage(){}}};
globalThis.document={documentElement:{},querySelector(selector){return selector==='#chart'?canvas:{}}};
`
	assertion := `
const values=Array.from({length:11000},(_,i)=>[i,String(i)]);
if(!chart.draw(Array.from({length:20},()=>({values})),'ms'))throw new Error('chart did not render');
if(new Set(Array.from({length:10},(_,i)=>chart.colors[i%chart.colors.length])).size!==10)throw new Error('colors repeat within ten series');
process.exit(0);
`
	cmd := exec.Command(node, "--input-type=module")
	cmd.Stdin = strings.NewReader(prelude + metricChartModule(t) + assertion)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("render high-cardinality metric chart: %v: %s", err, output)
	}
}

func TestMetricChartLegendShowsUnitsWithoutSharedUnit(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	prelude := `
const context={scale(){},beginPath(){},moveTo(){},lineTo(){},stroke(){},fillText(){},measureText(){return {width:10}}};
const canvas={clientWidth:800,clientHeight:260,getContext(){return context}};
const legend={replaceChildren(...items){this.items=items}};
const element=()=>({style:{},children:[],append(...children){this.children.push(...children)}});
globalThis.devicePixelRatio=1;
globalThis.getComputedStyle=()=>({getPropertyValue(){return ''},color:'#202124'});
globalThis.window={addEventListener(){},parent:{postMessage(){}}};
globalThis.document={documentElement:{dataset:{},style:{setProperty(){}}},createElement:element,querySelector(selector){return selector==='#chart'?canvas:selector==='#legend'?legend:{}}};
`
	assertion := `
const labels=()=>legend.items.map(item=>item.children[1]);
const values=[[1,'1'],[2,'2']];
render({structuredContent:{series:[{metric:{job:'a',unit:'seconds'},values},{metric:{job:'b',unit:'bytes'},values}]}});
if(labels().join('|')!=='job=a, unit=seconds|job=b, unit=bytes')throw new Error('mixed units hidden: '+labels().join('|'));
render({structuredContent:{unit:'seconds',series:[{metric:{job:'a',unit:'seconds'},values}]}});
if(labels().join('|')!=='job=a')throw new Error('shared unit repeated: '+labels().join('|'));
process.exit(0);
`
	cmd := exec.Command(node, "--input-type=module")
	cmd.Stdin = strings.NewReader(prelude + metricChartModule(t) + assertion)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("render metric chart legend: %v: %s", err, output)
	}
}

func TestMetricChartAppliesHostTheme(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	module := strings.Replace(metricChartModule(t), "const App=qB;", `
class App {
  constructor() { globalThis.testApp=this }
  connect() { return Promise.resolve() }
  getHostContext() { return {theme:'dark',styles:{variables:{'--color-background-primary':'#111'}}} }
}
`, 1)
	prelude := `
const properties={};
const root={dataset:{},style:{setProperty(name,value){properties[name]=value}}};
globalThis.window={addEventListener(){},parent:{postMessage(){}}};
globalThis.document={documentElement:root,querySelector(){return {}}};
`
	assertion := `
await Promise.resolve();
if(root.style.colorScheme!=='dark'||root.dataset.theme!=='dark'||properties['--color-background-primary']!=='#111')throw new Error('initial host context not applied');
testApp.onhostcontextchanged({theme:'light',styles:{variables:{'--color-background-primary':'#eee'}}});
if(root.style.colorScheme!=='light'||root.dataset.theme!=='light'||properties['--color-background-primary']!=='#eee')throw new Error('changed host context not applied');
process.exit(0);
`
	cmd := exec.Command(node, "--input-type=module")
	cmd.Stdin = strings.NewReader(prelude + module + assertion)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("apply metric chart host theme: %v: %s", err, output)
	}
}

func TestMetricChartRendersWithValidAndInvalidTimezones(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	module := strings.Replace(metricChartModule(t), "const App=qB;", `
class App {
  connect() { return Promise.resolve() }
  getHostContext() { return {} }
}
`, 1)
	prelude := `
const labels=[];
const context={scale(){},beginPath(){},moveTo(){},lineTo(){},stroke(){},fillText(text){labels.push(text)},measureText(){return {width:10}}};
const elements={
  '#chart':{clientWidth:800,clientHeight:260,getContext(){return context}},
  '#query':{},'#range':{},'#reference':{},'#empty':{},
  '#legend':{replaceChildren(){}}
};
const root={dataset:{},style:{setProperty(){}}};
globalThis.devicePixelRatio=1;
globalThis.getComputedStyle=()=>({getPropertyValue(){return ''},color:'#202124'});
globalThis.window={addEventListener(){},parent:{postMessage(){}}};
globalThis.document={documentElement:root,createElement(){return {style:{},append(){}}},querySelector(selector){return elements[selector]}};
`
	assertion := `
const content={start_time:0,end_time:60,series:[{values:[[0,'1'],[30,'NaN'],[60,'2']]}]};
for(const timezone of ['Asia/Kolkata','not/a-zone']){
  labels.length=0;
  elements['#range'].textContent='';
  elements['#chart'].hidden=true;
  render({structuredContent:{...content,timezone}});
  if(!elements['#range'].textContent)throw new Error('range missing for '+timezone);
  if(elements['#chart'].hidden)throw new Error('chart hidden for '+timezone);
  const axisLabels=labels.slice(-2);
  const expected=[0,60000].map(timestamp=>{try{return new Date(timestamp).toLocaleTimeString(undefined,{timeZone:timezone})}catch(error){if(!(error instanceof RangeError))throw error;return new Date(timestamp).toLocaleTimeString()}});
  if(axisLabels.join('|')!==expected.join('|'))throw new Error('axis timezone mismatch for '+timezone+': '+axisLabels.join('|'));
}
process.exit(0);
`
	cmd := exec.Command(node, "--input-type=module")
	cmd.Stdin = strings.NewReader(prelude + module + assertion)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("render metric chart timezones: %v: %s", err, output)
	}
}

func metricChartModule(t *testing.T) string {
	t.Helper()
	spec, ok := apps.ByURI(resourceURIMetricChart)
	if !ok {
		t.Fatal("metric-chart app spec missing")
	}
	body := apps.RenderHTML(spec)
	start := strings.Index(body, `<script type="module">`)
	end := strings.Index(body, "</script>")
	if start < 0 || end < 0 || end <= start {
		t.Fatal("metric chart module not found")
	}
	return body[start+len(`<script type="module">`) : end]
}

func TestAll14AppsAdvertisedAndPreserveToolMeta(t *testing.T) {
	wantApps := map[string]string{
		"prometheus_range_query":         apps.URIMetricChart,
		"get_alerts":                     apps.URIAlertsPanel,
		"get_exceptions":                 apps.URIExceptionsBoard,
		"get_service_summary":            apps.URIFleetOverview,
		"get_trace_waterfall":            apps.URITraceWaterfall,
		"get_service_logs":               apps.URILogExplorer,
		"get_logs":                       apps.URILogExplorer,
		"get_service_traces":             apps.URITraceList,
		"get_traces":                     apps.URITraceList,
		"get_service_operations_summary": apps.URIOperationsTable,
		"get_workspace_overview":         apps.URIWorkspaceOverview,
		"get_flamegraph":                 apps.URIFlamegraph,
		"get_service_dependency_graph":   apps.URIDependencyMap,
		"recommend_alert_config":         apps.URIAlertBuilder,
		"preview_dashboard":              apps.URIDashboardPreview,
		"get_log_patterns":               apps.URIDropRuleBuilder,
	}
	actionTools := []string{
		"get_change_events", "acknowledge_alert", "mute_alert_group", "reassign_alert",
		"get_service_performance_details", "get_service_traces", "get_service_logs",
		"get_top_functions", "validate_alert_expression", "create_alert",
		"validate_dashboard", "create_dashboard", "patch_dashboard", "add_drop_rule",
	}
	for _, appsEnabled := range []bool{false, true} {
		name := "plain"
		caps := &mcp.ClientCapabilities{}
		if appsEnabled {
			name = "apps"
			caps = &mcp.ClientCapabilities{Extensions: map[string]any{
				mcpAppsExtension: map[string]any{"mimeTypes": []any{mcpAppsMIMEType}},
			}}
		}
		t.Run(name, func(t *testing.T) {
			server := newRegisterTestServer(t)
			registerReferenceResources(server)
			if _, err := registerAllTools(server, testToolRegistrationConfig()); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			ct, st := mcp.NewInMemoryTransports()
			ss, err := server.Server.Connect(ctx, st, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ss.Close()
			session, err := mcp.NewClient(&mcp.Implementation{Name: "multi-app-test", Version: Version}, &mcp.ClientOptions{Capabilities: caps}).Connect(ctx, ct, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()

			resMap := map[string]bool{}
			for r, err := range session.Resources(ctx, nil) {
				if err != nil {
					t.Fatal(err)
				}
				resMap[r.URI] = true
			}
			for _, spec := range apps.All() {
				if resMap[spec.URI] != appsEnabled {
					t.Errorf("resource %s listed = %v, want %v", spec.URI, resMap[spec.URI], appsEnabled)
				}
				_, readErr := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: spec.URI})
				if appsEnabled && readErr != nil {
					t.Errorf("ReadResource(%s) failed: %v", spec.URI, readErr)
				}
				if !appsEnabled && readErr == nil {
					t.Errorf("ReadResource(%s) succeeded for plain client", spec.URI)
				}
			}

			listed, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			byName := map[string]*mcp.Tool{}
			for _, tool := range listed.Tools {
				byName[tool.Name] = tool
			}
			for toolName, wantURI := range wantApps {
				tool := byName[toolName]
				if tool == nil {
					t.Fatalf("missing tool %s", toolName)
				}
				ui, hasUI := tool.Meta["ui"].(map[string]any)
				if hasUI != appsEnabled {
					t.Errorf("%s _meta.ui present = %v, want %v", toolName, hasUI, appsEnabled)
				}
				if appsEnabled && ui["resourceUri"] != wantURI {
					t.Errorf("%s resourceUri = %v, want %s", toolName, ui["resourceUri"], wantURI)
				}
				legacyURI, hasLegacy := tool.Meta["ui/resourceUri"].(string)
				if hasLegacy != appsEnabled || (appsEnabled && legacyURI != wantURI) {
					t.Errorf("%s ui/resourceUri = %q (%v), want %v (%s)", toolName, legacyURI, hasLegacy, appsEnabled, wantURI)
				}
			}
			for _, preserved := range []string{"get_alerts", "get_service_summary"} {
				if got, _ := byName[preserved].Meta["anthropic/alwaysLoad"].(bool); !got {
					t.Errorf("%s lost anthropic/alwaysLoad when appsEnabled=%v", preserved, appsEnabled)
				}
			}
			for _, actionName := range actionTools {
				tool := byName[actionName]
				if tool == nil {
					t.Fatalf("missing action tool %s", actionName)
				}
				_, hasUI := tool.Meta["ui"]
				if hasUI != appsEnabled {
					t.Errorf("action tool %s _meta.ui present = %v, want %v", actionName, hasUI, appsEnabled)
				}
			}
		})
	}
}
