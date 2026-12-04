package main

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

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
		{name: "standard client", caps: &mcp.ClientCapabilities{}},
		{name: "apps client", caps: &mcp.ClientCapabilities{Extensions: map[string]any{mcpAppsExtension: map[string]any{}}}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, err := last9mcp.NewServerWithOptions("last9-mcp", Version, last9mcp.WithSkipProviderInit())
			if err != nil {
				t.Fatal(err)
			}
			registerReferenceResources(server)
			if _, err := registerAllTools(server, models.Config{}); err != nil {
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
			if tc.want {
				read, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURIMetricChart})
				if err != nil {
					t.Fatal(err)
				}
				if len(read.Contents) != 1 || read.Contents[0].MIMEType != "text/html;profile=mcp-app" {
					t.Fatalf("unexpected chart resource: %+v", read.Contents)
				}
				body := read.Contents[0].Text
				for _, want := range []string{"@modelcontextprotocol/ext-apps 2.0.4", "structuredContent", "prefers-color-scheme:dark", "ui/initialize"} {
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
			}
		})
	}
}

func TestMetricChartStructuredContentOnlyForAppsClients(t *testing.T) {
	for _, tc := range []struct {
		name string
		caps *mcp.ClientCapabilities
		want bool
	}{
		{name: "standard client", caps: &mcp.ClientCapabilities{}},
		{name: "apps client", caps: &mcp.ClientCapabilities{Extensions: map[string]any{mcpAppsExtension: map[string]any{}}}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newRegisterTestServer(t)
			server.Server.AddTool(&mcp.Tool{Name: "prometheus_range_query", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{StructuredContent: map[string]any{"series": []any{}}}, nil
			})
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

			result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "prometheus_range_query", Arguments: map[string]any{}})
			if err != nil {
				t.Fatal(err)
			}
			if got := result.StructuredContent != nil; got != tc.want {
				t.Errorf("structured content present = %v, want %v", got, tc.want)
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
const values=Array.from({length:11000},(_,i)=>({timestamp:i,value:i}));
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
const values=[{timestamp:1,value:1},{timestamp:2,value:2}];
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
const content={start_time:0,end_time:60,series:[{values:[{timestamp:0,value:1},{timestamp:60,value:2}]}]};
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
	body := strings.Replace(metricChartHTML, "/*__EXT_APPS_SDK__*/", extAppsSDK, 1)
	start := strings.Index(body, `<script type="module">`)
	end := strings.Index(body, "</script>")
	if start < 0 || end < 0 || end <= start {
		t.Fatal("metric chart module not found")
	}
	return body[start+len(`<script type="module">`) : end]
}
