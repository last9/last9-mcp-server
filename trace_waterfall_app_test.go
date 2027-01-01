package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/telemetry/traces"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const traceWaterfallFixturePath = "contracts/fixtures/evidence-trace-waterfall.json"

func traceWaterfallFixture(t *testing.T) []byte {
	t.Helper()
	body, err := os.ReadFile(traceWaterfallFixturePath)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func traceWaterfallFixtureWithSelectedSpan(t *testing.T) []byte {
	t.Helper()
	var evidence map[string]any
	if err := json.Unmarshal(traceWaterfallFixture(t), &evidence); err != nil {
		t.Fatal(err)
	}
	evidence["data"].(map[string]any)["selected_span"] = map[string]any{
		"span_id":             "root",
		"resource_attributes": map[string]any{"service.name": "checkout"},
		"span_attributes":     map[string]any{"http.route": "/checkout"},
		"events":              []any{map[string]any{"name": "exception"}},
		"links":               []any{},
	}
	body, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func connectWaterfallClient(t *testing.T, caps *mcp.ClientCapabilities, fixture []byte) *mcp.ClientSession {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(fixture)
	}))
	t.Cleanup(upstream.Close)

	server := newRegisterTestServer(t)
	registerReferenceResources(server)
	registerMCPApps(server, nil)
	gate := newToolGate(toolsets.Filter{})
	tool := &mcp.Tool{Name: "get_trace_waterfall", Annotations: readOnlyTool("Get Trace Waterfall"), InputSchema: traces.GetTraceWaterfallInputSchema()}
	if err := registerIfAllowed(server, gate, tool, withTraceWaterfallApp(traces.NewGetTraceWaterfallHandler(upstream.Client(), typedOutputConfig(upstream.URL)))); err != nil {
		t.Fatal(err)
	}
	if err := gate.registerAdmitted(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "apps-test", Version: Version}, &mcp.ClientOptions{Capabilities: caps})
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestTraceWaterfallStructuredContentMatchesClientCapability(t *testing.T) {
	for _, tc := range []struct {
		name string
		caps *mcp.ClientCapabilities
		apps bool
	}{
		{name: "absent capability", caps: &mcp.ClientCapabilities{}},
		{name: "Apps MIME type", caps: appsCapabilities, apps: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			session := connectWaterfallClient(t, tc.caps, traceWaterfallFixture(t))
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      "get_trace_waterfall",
				Arguments: map[string]any{"trace_id": "0af7651916cd43dd8448eb211c80319c"},
				Meta:      mcp.Meta{"last9/client-timezone": "Asia/Kolkata"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError || len(result.Content) != 1 {
				t.Fatalf("unexpected result: %+v", result)
			}
			if text := result.Content[0].(*mcp.TextContent).Text; text != string(traceWaterfallFixture(t)) {
				t.Fatalf("Content[0].Text differs from the evidence:\n%s", text)
			}
			if !tc.apps {
				if result.StructuredContent != nil {
					t.Fatalf("ordinary client got structured content %v", result.StructuredContent)
				}
				return
			}
			raw, err := json.Marshal(result.StructuredContent)
			if err != nil {
				t.Fatal(err)
			}
			var view struct {
				TraceID      string `json:"trace_id"`
				Timezone     string `json:"timezone"`
				ReferenceURL string `json:"reference_url"`
				Partial      *bool  `json:"partial"`
				Truncated    *bool  `json:"truncated"`
				Warnings     []any  `json:"warnings"`
				Summary      struct {
					DurationMS float64 `json:"duration_ms"`
					ErrorCount int     `json:"error_count"`
				} `json:"summary"`
				Spans                       []map[string]any `json:"spans"`
				SlowestSpans                []map[string]any `json:"slowest_spans"`
				LargestSelfTimeContributors []map[string]any `json:"largest_self_time_contributors"`
			}
			if err := json.Unmarshal(raw, &view); err != nil {
				t.Fatal(err)
			}
			if view.TraceID != "seed-trace-confirming-01" || view.Timezone != "Asia/Kolkata" || view.ReferenceURL == "" {
				t.Errorf("view header = %+v", view)
			}
			if view.Partial == nil || view.Truncated == nil || view.Warnings == nil {
				t.Errorf("view evidence flags missing: %s", raw)
			}
			if view.Summary.DurationMS != 1450 || view.Summary.ErrorCount != 1 {
				t.Errorf("view summary = %+v", view.Summary)
			}
			if len(view.Spans) != 3 || len(view.SlowestSpans) != 3 || len(view.LargestSelfTimeContributors) != 3 {
				t.Errorf("view spans = %d/%d/%d, want 3/3/3", len(view.Spans), len(view.SlowestSpans), len(view.LargestSelfTimeContributors))
			}
		})
	}
}

func TestTraceWaterfallStructuredContentCarriesSelectedSpan(t *testing.T) {
	session := connectWaterfallClient(t, appsCapabilities, traceWaterfallFixtureWithSelectedSpan(t))
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "get_trace_waterfall",
		Arguments: map[string]any{"trace_id": "0af7651916cd43dd8448eb211c80319c", "selected_span_id": "00f067aa0ba902b7"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("unexpected error result: %+v", result.Content)
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var view struct {
		SelectedSpan map[string]any `json:"selected_span"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"span_id", "resource_attributes", "span_attributes", "events", "links"} {
		if _, ok := view.SelectedSpan[key]; !ok {
			t.Errorf("structured selected_span lacks %q", key)
		}
	}
}

func TestTraceWaterfallViewOmitsAbsentSelectedSpan(t *testing.T) {
	view, err := traces.NewTraceWaterfallView(traceWaterfallFixture(t), "", "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "selected_span") {
		t.Errorf("view without a selected span carries one: %s", raw)
	}
}

func TestTraceWaterfallAppAdvertisedOnlyToAppsClients(t *testing.T) {
	for _, tc := range []struct {
		name string
		caps *mcp.ClientCapabilities
		want bool
	}{
		{name: "absent capability", caps: &mcp.ClientCapabilities{}},
		{name: "Apps MIME type", caps: appsCapabilities, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			session := connectWaterfallClient(t, tc.caps, traceWaterfallFixture(t))

			var listed bool
			for resource, err := range session.Resources(ctx, nil) {
				if err != nil {
					t.Fatal(err)
				}
				listed = listed || resource.URI == resourceURITraceWaterfall
			}
			if listed != tc.want {
				t.Errorf("waterfall resource listed = %v, want %v", listed, tc.want)
			}

			read, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURITraceWaterfall})
			if !tc.want {
				if err == nil {
					t.Error("ordinary client read the waterfall resource")
				}
			} else if err != nil {
				t.Fatal(err)
			} else {
				if len(read.Contents) != 1 || read.Contents[0].MIMEType != mcpAppsMIMEType {
					t.Fatalf("unexpected waterfall resource: %+v", read.Contents)
				}
				body := read.Contents[0].Text
				if len(body) > 32*1024 {
					t.Errorf("waterfall resource body = %d bytes, want at most 32 KiB", len(body))
				}
				for _, want := range []string{"MCP Apps 2025-11-21 bridge", "structuredContent", "prefers-color-scheme:dark", "ui/initialize", "openLink"} {
					if !strings.Contains(body, want) {
						t.Errorf("waterfall resource missing %q", want)
					}
				}
				if strings.Contains(body, "src=\"http") || strings.Contains(body, "href=\"http") {
					t.Error("waterfall resource loads an external URL")
				}
			}

			tools, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(tools.Tools) != 1 {
				t.Fatalf("tools = %d, want get_trace_waterfall only", len(tools.Tools))
			}
			ui, linked := tools.Tools[0].Meta["ui"].(map[string]any)
			if linked != tc.want {
				t.Fatalf("tool UI metadata = %v, want %v", tools.Tools[0].Meta, tc.want)
			}
			if tc.want && ui["resourceUri"] != resourceURITraceWaterfall {
				t.Errorf("tool resourceUri = %v, want %s", ui["resourceUri"], resourceURITraceWaterfall)
			}
		})
	}
}

func TestTraceWaterfallAppLifecycle(t *testing.T) {
	view, err := traces.NewTraceWaterfallView(traceWaterfallFixtureWithSelectedSpan(t), "https://app.last9.io/traces", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	content, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	assertion := `
await new Promise(resolve=>setTimeout(resolve,0));
if(!messages.some(message=>message.method==='ui/initialize'))throw new Error('initialize request missing');
if(!messages.some(message=>message.method==='ui/notifications/size-changed'))throw new Error('size notification missing');
listener({source:parent,data:{jsonrpc:'2.0',method:'ui/notifications/tool-result',params:{structuredContent:` + string(content) + `}}});
const rows=()=>ids.rows.children.filter(row=>row.className.startsWith('row'));
if(rows().length!==3)throw new Error('want 3 span rows, got '+rows().length);
if(rows().filter(row=>row.className.includes('error')).length!==1)throw new Error('want one error row');
if(!ids.trace.textContent.includes('seed-trace-confirming-01'))throw new Error('trace id missing');
if(!ids.stats.textContent.includes('1450 ms')||!ids.stats.textContent.includes('1 errors'))throw new Error('summary missing: '+ids.stats.textContent);
ids.errors.checked=true;ids.errors.onchange();
if(rows().length!==1||!rows()[0].className.includes('error'))throw new Error('errors-only filter failed');
ids.errors.checked=false;ids.errors.onchange();
ids.search.value='price';ids.search.oninput();
if(rows().length!==1)throw new Error('search filter failed');
ids.search.value='';ids.search.oninput();
if(ids.drawer.hidden||!ids.drawer.text.includes('span_attributes')||!ids.drawer.text.includes('/checkout')||!ids.drawer.text.includes('exception'))throw new Error('selected span detail missing: '+ids.drawer.text);
rows()[1].onclick();
if(ids.drawer.hidden||ids.drawer.text.includes('span_attributes'))throw new Error('selected span attributes shown on another span');
rows()[0].onclick();
if(ids.drawer.hidden||!ids.drawer.text.includes('span_id')||!ids.drawer.text.includes('root')||!ids.drawer.text.includes('/checkout'))throw new Error('span detail missing');
listener({source:parent,data:{jsonrpc:'2.0',method:'ui/notifications/host-context-changed',params:{theme:'dark'}}});
if(root.dataset.theme!=='dark')throw new Error('host theme not applied');
if(ids.open.hidden)throw new Error('open link hidden');
await ids.open.onclick();
if(!messages.some(message=>message.method==='ui/open-link'&&message.params.url==='https://app.last9.io/traces'))throw new Error('open-link request missing');
const openLinks=messages.filter(message=>message.method==='ui/open-link').length;
listener({source:parent,data:{jsonrpc:'2.0',method:'ui/notifications/tool-result',params:{structuredContent:{...` + string(content) + `,reference_url:'javascript:alert(1)'}}}});
if(!ids.open.hidden||ids.open.onclick!==null)throw new Error('unsafe open link remains actionable');
if(messages.filter(message=>message.method==='ui/open-link').length!==openLinks)throw new Error('unsafe open-link request sent');
listener({source:parent,data:{jsonrpc:'2.0',id:99,method:'ui/resource-teardown',params:{}}});
await new Promise(resolve=>setTimeout(resolve,0));
const teardown=messages.find(message=>message.id===99&&Object.hasOwn(message,'result'));
if(!teardown)throw new Error('teardown response missing');
process.exit(0);
`
	runTraceWaterfallApp(t, assertion)
}

func TestTraceWaterfallAppSpanRowsWorkFromKeyboard(t *testing.T) {
	view, err := traces.NewTraceWaterfallView(traceWaterfallFixture(t), "", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	content, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	runTraceWaterfallApp(t, `
await new Promise(resolve=>setTimeout(resolve,0));
listener({source:parent,data:{jsonrpc:'2.0',method:'ui/notifications/tool-result',params:{structuredContent:`+string(content)+`}}});
const clickable=()=>find(ids.rows,node=>typeof node.onclick==='function');
for(const node of clickable())if(node.tagName!=='button'&&find(node,child=>child.tagName==='button').length!==1)throw new Error(node.className+' is clickable without one button');
const toggles=()=>find(ids.rows,node=>node.tagName==='button');
if(toggles().length!==3||toggles().some(button=>button['aria-expanded']!=='false'||button['aria-controls']!=='drawer'))throw new Error('span toggles: '+toggles().map(button=>button['aria-expanded']));
toggles()[1].focus();
press(toggles()[1],'Enter');
if(ids.drawer.hidden||toggles()[1]['aria-expanded']!=='true'||toggles()[0]['aria-expanded']!=='false')throw new Error('Enter did not open the span');
if(document.activeElement!==toggles()[1])throw new Error('span toggle discarded keyboard focus');
const close=find(ids.drawer,node=>node.tagName==='button')[0];
close.focus();
press(close,'Enter');
if(document.activeElement!==toggles()[1])throw new Error('drawer close discarded keyboard focus');
press(toggles()[1],'Enter');
press(toggles()[1],' ');
if(!ids.drawer.hidden||toggles()[1]['aria-expanded']!=='false')throw new Error('Space did not close the span');
if(document.activeElement!==toggles()[1])throw new Error('span toggle discarded keyboard focus when closing');
process.exit(0);
`)
}

func TestTraceWaterfallAppResultTransitions(t *testing.T) {
	first, err := traces.NewTraceWaterfallView(traceWaterfallFixtureWithSelectedSpan(t), "https://app.last9.io/traces", "UTC")
	if err != nil {
		t.Fatal(err)
	}
	firstContent, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	checkoutOnly, err := json.Marshal(map[string]any{
		"trace_id": "checkout-only-trace",
		"summary":  map[string]any{"duration_ms": 100, "span_count": 2, "service_count": 1, "error_count": 0},
		"spans": []any{
			map[string]any{"span_id": "a", "service": "checkout", "operation": "POST /checkout", "duration_ms": 100, "depth": 0},
			map[string]any{"span_id": "b", "parent_span_id": "a", "service": "checkout", "operation": "publish audit", "start_offset_ms": 10, "duration_ms": 20, "depth": 1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		params string
		check  string
	}{
		{
			name:   "success to success",
			params: `{structuredContent:` + string(checkoutOnly) + `}`,
			check: `
if(rows().length!==2)throw new Error('want 2 span rows for the new trace, got '+rows().length);
if(!ids.trace.textContent.includes('checkout-only-trace'))throw new Error('new trace id missing');
if(ids.service.children.some(option=>option.value==='pricing-service'))throw new Error('vanished service still offered');
if(ids.open.hidden===false)throw new Error('previous open link survived');
`,
		},
		{
			name:   "success to error",
			params: `{isError:true}`,
			check: `
if(!ids.main.hidden||ids.empty.textContent!=='The trace waterfall could not be loaded.')throw new Error('error state missing: '+ids.empty.textContent);
if(ids.trace.textContent||ids.stats.textContent||!ids.badge.hidden||ids.rows.children.length)throw new Error('previous trace survived the error');
if(!ids.open.hidden||ids.open.onclick)throw new Error('previous open link survived the error');
`,
		},
		{
			name:   "success to no content",
			params: `{}`,
			check: `
if(!ids.main.hidden||ids.empty.textContent!=='No trace waterfall data returned.')throw new Error('empty state missing: '+ids.empty.textContent);
if(ids.trace.textContent||ids.stats.textContent||!ids.badge.hidden||ids.rows.children.length)throw new Error('previous trace survived the empty result');
if(!ids.open.hidden||ids.open.onclick)throw new Error('previous open link survived the empty result');
`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runTraceWaterfallApp(t, `
await new Promise(resolve=>setTimeout(resolve,0));
const result=params=>listener({source:parent,data:{jsonrpc:'2.0',method:'ui/notifications/tool-result',params}});
const rows=()=>ids.rows.children.filter(row=>row.className.startsWith('row'));
result({structuredContent:`+string(firstContent)+`});
ids.service.value='pricing-service';ids.service.onchange();
ids.errors.checked=true;ids.errors.onchange();
ids.search.value='price';ids.search.oninput();
rows()[0].onclick();
if(rows().length!==1||ids.drawer.hidden)throw new Error('filtered selection setup failed');
result(`+tc.params+`);
if(ids.service.value!==''||ids.errors.checked||ids.search.value!=='')throw new Error('filter controls kept the previous trace: '+JSON.stringify([ids.service.value,ids.errors.checked,ids.search.value]));
if(!ids.drawer.hidden||ids.drawer.children.length)throw new Error('previous span detail survived');
`+tc.check+`
process.exit(0);
`)
		})
	}
}

func runTraceWaterfallApp(t *testing.T, script string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	prelude := `
let listener;
const messages=[];
const parent={postMessage(message){
  messages.push(message);
  if(message.method==='ui/initialize')queueMicrotask(()=>listener({source:parent,data:{jsonrpc:'2.0',id:message.id,result:{hostContext:{}}}}));
  if(message.method==='ui/open-link')queueMicrotask(()=>listener({source:parent,data:{jsonrpc:'2.0',id:message.id,result:{}}}));
}};
class Element{
  constructor(tag){this.tagName=tag;this.children=[];this.dataset={};this.hidden=false;this.textContent='';this.className='';this.value='';this.checked=false;this.style={setProperty(name,value){this[name]=value}}}
  append(...children){for(const child of children)if(child instanceof Element)child.parent=this;this.children.push(...children)}
  replaceChildren(...children){if(find(this,node=>node===document.activeElement).length)document.activeElement=null;this.children=[];this.append(...children)}
  setAttribute(name,value){this[name]=String(value)}
  focus(){document.activeElement=this}
  addEventListener(){}
  get text(){return this.textContent+this.children.map(child=>child.text).join(' ')}
}
const ids={},root=new Element('html');
root.getBoundingClientRect=()=>({height:300});
globalThis.requestAnimationFrame=callback=>callback();
globalThis.ResizeObserver=class {observe(){}disconnect(){}};
globalThis.window={innerWidth:800,addEventListener(name,handler){if(name==='message')listener=handler},parent};
globalThis.document={activeElement:null,documentElement:root,body:new Element('body'),getElementById(id){return ids[id]??=new Element('div')},createElement(tag){return new Element(tag)}};
`
	prelude += `
const find=(node,predicate)=>[...(predicate(node)?[node]:[]),...node.children.filter(child=>child instanceof Element).flatMap(child=>find(child,predicate))];
const press=(node,key)=>{if(node?.tagName!=='button'||node.hidden||node.disabled)throw new Error('not keyboard-focusable: '+node?.tagName);if(key!=='Enter'&&key!==' ')throw new Error('key does not activate a button: '+key);for(let target=node;target;target=target.parent)target.onclick?.({target:node})};
`
	cmd := exec.Command(node, "--input-type=module")
	cmd.Stdin = strings.NewReader(prelude + traceWaterfallModule(t) + script)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("drive trace waterfall app: %v: %s", err, output)
	}
}

func traceWaterfallModule(t *testing.T) string {
	t.Helper()
	body := strings.Replace(traceWaterfallHTML, "/*__MCP_APPS_BRIDGE__*/", mcpAppsBridge, 1)
	start := strings.Index(body, `<script type="module">`)
	end := strings.Index(body, "</script>")
	if start < 0 || end < 0 || end <= start {
		t.Fatal("trace waterfall module not found")
	}
	return body[start+len(`<script type="module">`) : end]
}

// Code Mode scripts read the full get_trace_waterfall evidence, so the Apps view
// must not replace it, even when stateless HTTP restores the Apps capability into
// the inner call's context.
func TestTraceWaterfallKeepsFullResultInsideExecuteCode(t *testing.T) {
	fixture := traceWaterfallFixture(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(fixture)
	}))
	defer upstream.Close()
	cfg := writeToolTestConfig(upstream.URL)
	cfg.CodeMode = true
	code := `return Object.keys(last9.get_trace_waterfall({trace_id: "0af7651916cd43dd8448eb211c80319c"})).sort().join(",");`
	outputs := map[bool]string{}
	for _, apps := range []bool{false, true} {
		server := newRegisterTestServer(t)
		server.Server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				id := utils.NewClientSessionID(mcp.Implementation{Name: "stateless-http", Version: "1"}, apps, "")
				return next(utils.WithClientSession(ctx, id), method, req)
			}
		})
		if _, err := registerTools(server, cfg, upstream.Client()); err != nil {
			t.Fatal(err)
		}
		session := connectAppsSession(t, server, &mcp.ClientCapabilities{})
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "execute_code", Arguments: map[string]any{"code": code}})
		if err != nil {
			t.Fatalf("apps=%v: %v", apps, err)
		}
		if result.IsError {
			t.Fatalf("apps=%v: %s", apps, toolResultText(result))
		}
		output, _ := result.StructuredContent.(map[string]any)["output"].(string)
		if strings.Contains(output, "slowest_spans") {
			t.Errorf("apps=%v: inner call returned the trace waterfall view: %s", apps, output)
		}
		outputs[apps] = output
	}
	if outputs[true] != outputs[false] {
		t.Errorf("Apps inner result keys = %s, want the non-Apps keys %s", outputs[true], outputs[false])
	}
}
