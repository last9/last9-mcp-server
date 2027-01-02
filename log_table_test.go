package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/models"
	"last9-mcp/internal/toolsets"
	"last9-mcp/internal/utils"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var logTableShapes = map[string]struct{ text, mode string }{
	"rows":      {`{"service":"api","count":1,"rows":[{"time_utc":"2026-01-01T00:00:00Z","severity":"ERROR","message":"boom"}]}`, "rows"},
	"summary":   {`{"service":"api","count":30,"summary":{"lines_summarized":30,"severity_counts":{"ERROR":30},"histogram":{"start":"t","bucket_seconds":60,"counts":[30]},"patterns":[{"template":"boom","count":30,"samples":[]}]}}`, "summary"},
	"dataframe": {`{"data":{"resultType":"dataframe","result":[{"metric":{"level":"error","count":30},"values":[]}]}}`, "aggregate"},
}

var appsCapabilities = &mcp.ClientCapabilities{Extensions: map[string]any{mcpAppsExtension: map[string]any{"mimeTypes": []any{mcpAppsMIMEType}}}}

// connectLogTableServer serves get_logs and get_service_logs, registered as in
// registerAllTools, with a handler that returns the shape named by args.shape.
func connectLogTableServer(t *testing.T, caps *mcp.ClientCapabilities) *mcp.ClientSession {
	t.Helper()
	server := newRegisterTestServer(t)
	gate := newToolGate(toolsets.Filter{})
	handler := withLogExplorer(func(_ context.Context, _ *mcp.CallToolRequest, args struct {
		Shape string `json:"shape"`
	}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{
			Meta:    mcp.Meta{"reference_url": "https://app.last9.io/logs"},
			Content: []mcp.Content{&mcp.TextContent{Text: logTableShapes[args.Shape].text}},
		}, nil, nil
	})
	for _, tool := range []*mcp.Tool{
		{Name: "get_logs", Meta: anthropicToolMeta(0, true, nil), Annotations: readOnlyTool("Get Logs")},
		{Name: "get_service_logs", Meta: anthropicToolMeta(32000, false, mcp.Meta{"last9/coverage": true}), Annotations: readOnlyTool("Get Service Logs")},
	} {
		if err := registerIfAllowed(server, gate, tool, handler); err != nil {
			t.Fatal(err)
		}
	}
	if err := gate.registerAdmitted(); err != nil {
		t.Fatal(err)
	}
	return connectAppsSession(t, server, caps)
}

// connectAppsSession serves server with its reference resources and every app to a client
// declaring caps, over in-memory transports.
func connectAppsSession(t *testing.T, server *last9mcp.Last9MCPServer, caps *mcp.ClientCapabilities) *mcp.ClientSession {
	t.Helper()
	registerReferenceResources(server)
	registerMCPApps(server, nil)
	return connectSession(t, server, caps)
}

// connectSession serves server as built to a client declaring caps, over
// in-memory transports.
func connectSession(t *testing.T, server *last9mcp.Last9MCPServer, caps *mcp.ClientCapabilities) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "apps-test", Version: Version}, &mcp.ClientOptions{Capabilities: caps})
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func TestLogTableAdvertisedOnlyToAppsClients(t *testing.T) {
	for _, tc := range []struct {
		name string
		caps *mcp.ClientCapabilities
		apps bool
	}{
		{name: "absent capability", caps: &mcp.ClientCapabilities{}},
		{name: "Apps MIME type", caps: appsCapabilities, apps: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			session := connectLogTableServer(t, tc.caps)

			var advertised bool
			for resource, err := range session.Resources(ctx, nil) {
				if err != nil {
					t.Fatal(err)
				}
				advertised = advertised || resource.URI == resourceURILogTable
			}
			if advertised != tc.apps {
				t.Errorf("log table advertised = %v, want %v", advertised, tc.apps)
			}
			read, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURILogTable})
			if !tc.apps {
				if err == nil {
					t.Error("ordinary client read the log table resource")
				}
			} else if err != nil || len(read.Contents) != 1 || read.Contents[0].MIMEType != mcpAppsMIMEType {
				t.Errorf("read log table = %+v, %v", read, err)
			}

			tools, err := session.ListTools(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, tool := range tools.Tools {
				ui, linked := tool.Meta["ui"].(map[string]any)
				if linked != tc.apps || (linked && ui["resourceUri"] != resourceURILogTable) {
					t.Errorf("%s ui meta = %v, want linked=%v to %s", tool.Name, tool.Meta["ui"], tc.apps, resourceURILogTable)
				}
				if tool.Name == "get_service_logs" && (tool.Meta["anthropic/maxResultSizeChars"] != float64(32000) || tool.Meta["last9/coverage"] != true) {
					t.Errorf("get_service_logs meta = %v, want existing keys kept", tool.Meta)
				}
				if tool.Name == "get_logs" && tool.Meta["anthropic/alwaysLoad"] != true {
					t.Errorf("get_logs meta = %v, want anthropic/alwaysLoad kept", tool.Meta)
				}
			}
		})
	}
}

func TestLogTableServedOnlyWithLogTools(t *testing.T) {
	for _, tc := range []struct {
		toolset string
		want    bool
	}{
		{toolset: "logs", want: true},
		{toolset: "alerts"},
	} {
		t.Run(tc.toolset, func(t *testing.T) {
			allowed, err := toolsets.Parse(tc.toolset)
			if err != nil {
				t.Fatal(err)
			}
			cfg := testToolRegistrationConfig()
			cfg.ToolFilter = toolsets.Filter{Tools: allowed}
			server, err := buildServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			session := connectSession(t, server, appsCapabilities)

			var listed bool
			for resource, err := range session.Resources(ctx, nil) {
				if err != nil {
					t.Fatal(err)
				}
				listed = listed || resource.URI == resourceURILogTable
			}
			_, readErr := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: resourceURILogTable})
			if listed != tc.want || (readErr == nil) != tc.want {
				t.Errorf("log table listed = %v, read error = %v; want served = %v", listed, readErr, tc.want)
			}
		})
	}
}

func TestLogTableStructuredContentOnlyForAppsClients(t *testing.T) {
	for _, apps := range []bool{false, true} {
		caps := &mcp.ClientCapabilities{}
		if apps {
			caps = appsCapabilities
		}
		session := connectLogTableServer(t, caps)
		for _, tool := range []string{"get_logs", "get_service_logs"} {
			for shape, want := range logTableShapes {
				result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{"shape": shape}})
				if err != nil {
					t.Fatal(err)
				}
				if text := result.Content[0].(*mcp.TextContent).Text; text != want.text {
					t.Errorf("apps=%v %s %s: text changed to %s", apps, tool, shape, text)
				}
				envelope, _ := result.StructuredContent.(map[string]any)
				if !apps {
					if result.StructuredContent != nil {
						t.Errorf("%s %s: ordinary client got structured content %v", tool, shape, result.StructuredContent)
					}
					continue
				}
				if envelope["mode"] != want.mode || envelope["reference_url"] != "https://app.last9.io/logs" {
					t.Errorf("%s %s: structured content = %v, want mode %s with reference_url", tool, shape, envelope, want.mode)
				}
			}
		}
	}
}

// The tests above register a stand-in handler; this one drives the production
// registrations so dropping withLogExplorer from either tool fails here.
func TestLogTableProductionToolsReturnStructuredContent(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"query_result":{"status":"success","data":{"resultType":"streams","result":[
			{"stream":{"severity":"ERROR","service_name":"api"},"values":[["1700000060000000000","boom"]]}]}}}`))
	}))
	defer upstream.Close()
	cfg := writeToolTestConfig(upstream.URL)
	cfg.UseLogSearchAPI = true
	cfg.MaxGetLogsEntries = models.DefaultMaxGetLogsEntries
	window := map[string]any{"start_time_iso": "2023-11-14T22:13:20Z", "end_time_iso": "2023-11-14T22:23:20Z"}
	calls := map[string]map[string]any{
		"get_logs":         {"logjson_query": []map[string]any{{"type": "filter", "query": map[string]any{"$eq": []any{"ServiceName", "api"}}}}},
		"get_service_logs": {"service_name": "api"},
	}
	for _, apps := range []bool{false, true} {
		caps := &mcp.ClientCapabilities{}
		if apps {
			caps = appsCapabilities
		}
		server := newRegisterTestServer(t)
		if _, err := registerTools(server, cfg, upstream.Client()); err != nil {
			t.Fatal(err)
		}
		session := connectAppsSession(t, server, caps)
		for tool, args := range calls {
			for key, value := range window {
				args[key] = value
			}
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
			if err != nil {
				t.Fatalf("apps=%v %s: %v", apps, tool, err)
			}
			if result.IsError {
				t.Fatalf("apps=%v %s: %s", apps, tool, toolResultText(result))
			}
			envelope, _ := result.StructuredContent.(map[string]any)
			if !apps {
				if result.StructuredContent != nil {
					t.Errorf("%s: ordinary client got structured content %v", tool, result.StructuredContent)
				}
				continue
			}
			if envelope["mode"] != "rows" || envelope["start_time"] != "2023-11-14T22:13:20Z" || envelope["end_time"] != "2023-11-14T22:23:20Z" {
				t.Errorf("%s: structured content = %v, want rows over the requested window", tool, envelope)
			}
		}
	}
}

func TestLogTableIsSmallAndOffline(t *testing.T) {
	body := strings.Replace(logTableHTML, "/*__MCP_APPS_BRIDGE__*/", mcpAppsBridge, 1)
	if len(body) > 32*1024 {
		t.Errorf("log table = %d bytes, want at most 32 KiB", len(body))
	}
	external := regexp.MustCompile(`(?i)(src|href|action)\s*=\s*["']?\s*(https?:)?//|url\(\s*["']?\s*(https?:)?//|@import|import\s*\(?\s*["'](https?:)?//`)
	if loc := external.FindString(body); loc != "" {
		t.Errorf("log table loads an external asset: %q", loc)
	}
	for _, want := range []string{"MCP Apps 2025-11-21 bridge", "prefers-color-scheme:dark", "ui/initialize", "openLink"} {
		if !strings.Contains(body, want) {
			t.Errorf("log table missing %q", want)
		}
	}
}

func logTableModule(t *testing.T) string {
	t.Helper()
	body := strings.Replace(logTableHTML, "/*__MCP_APPS_BRIDGE__*/", mcpAppsBridge, 1)
	start := strings.Index(body, `<script type="module">`)
	end := strings.Index(body, "</script>")
	if start < 0 || end <= start {
		t.Fatal("log table module not found")
	}
	return body[start+len(`<script type="module">`) : end]
}

// logTableDOM is a minimal DOM for running the log table module under node.
// press() models a keyboard user: only a native button takes focus, and Enter
// or Space clicks it, bubbling to its ancestors' handlers.
const logTableDOM = `
let listener;
const messages=[];
const parent={postMessage(message){
  messages.push(message);
  if(message.method==='ui/initialize')queueMicrotask(()=>listener({source:parent,data:{jsonrpc:'2.0',id:message.id,result:{hostContext:{theme:'dark',styles:{variables:{'--color-background-primary':'#111'}}}}}}));
  if(message.method==='ui/open-link')queueMicrotask(()=>listener({source:parent,data:{jsonrpc:'2.0',id:message.id,result:{}}}));
}};
class Node{constructor(tag){this.tag=tag;this.children=[];this.attributes={};this.style={setProperty(name,value){properties[name]=value}};this.dataset={}}
  append(...children){for(const child of children){const node=typeof child==='string'?{text:child}:child;node.parent=this;this.children.push(node)}}
  replaceChildren(...children){if(this.contains(document.activeElement))document.activeElement=null;this.children=[];this.append(...children)}
  contains(node){for(let current=node;current;current=current.parent)if(current===this)return true;return false}
  focus(){document.activeElement=this}
  setAttribute(name,value){this.attributes[name]=value}
  getBoundingClientRect(){return {height:300}}}
const text=node=>node.text??((node.textContent??'')+(node.children||[]).map(text).join(''));
const find=(node,predicate,found=[])=>{if(predicate(node))found.push(node);for(const child of node.children||[])if(child.children)find(child,predicate,found);return found};
const press=(node,key)=>{if(node?.tag!=='button'||node.hidden||node.disabled)throw new Error('not keyboard-focusable: '+node?.tag);if(key!=='Enter'&&key!==' ')throw new Error('key does not activate a button: '+key);for(let target=node;target;target=target.parent)target.onclick?.({target:node})};
const properties={},elements={},root=new Node('html');
for(const id of ['title','window','badge','reference','pills','search','view'])elements['#'+id]=new Node(id);
globalThis.requestAnimationFrame=callback=>callback();
globalThis.ResizeObserver=class{observe(){}disconnect(){}};
globalThis.window={innerWidth:800,addEventListener(name,handler){if(name==='message')listener=handler},parent};
globalThis.document={activeElement:null,documentElement:root,body:new Node('body'),createElement:tag=>new Node(tag),createElementNS:(_,tag)=>new Node(tag),querySelector:selector=>elements[selector]};
`

func runLogTable(t *testing.T, assertion string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	cmd := exec.Command(node, "--input-type=module")
	// The assertion runs in its own block so its locals cannot redeclare the
	// module's top-level functions (e.g. pills) and fail with a SyntaxError.
	cmd.Stdin = strings.NewReader(logTableDOM + logTableModule(t) + "\nawait new Promise(resolve=>setTimeout(resolve,0));\n{\n" + assertion + "\n}\nprocess.exit(0);")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run log table: %v: %s", err, output)
	}
}

func TestLogTableRowsFilterAndExpand(t *testing.T) {
	runLogTable(t, `
const view=elements['#view'];
const send=structuredContent=>listener({source:parent,data:{jsonrpc:'2.0',method:'ui/notifications/tool-result',params:{structuredContent}}});
send({mode:'rows',service:'api',count:3,logs_truncated:true,reference_url:'https://app.last9.io/logs',rows:[
  {time:'10:00 IST',time_utc:'04:30Z',severity:'error',message:'<img src=x onerror=alert(1)>',attributes:{user:'u1'},matched_terms:['img']},
  {time_utc:'04:31Z',severity:'INFO',message:'started'},
  {time_utc:'04:32Z',severity:'WARN',message:'slow query',labels:{pod:'p1'}}]});
if(elements['#title'].textContent!=='api')throw new Error('title: '+elements['#title'].textContent);
if(!elements['#badge'].textContent.includes('truncated'))throw new Error('badge: '+elements['#badge'].textContent);
const rows=()=>find(view,node=>node.className==='item');
if(rows().length!==3)throw new Error('rows: '+rows().length);
if(!find(view,node=>node.className==='msg'&&node.textContent==='<img src=x onerror=alert(1)>').length)throw new Error('message not rendered as text');
const time=find(view,node=>node.className==='time')[0];
if(time.textContent!=='10:00 IST'||time.title!=='04:30Z')throw new Error('time: '+time.textContent+'/'+time.title);
const pills=elements['#pills'].children;
if(pills.map(pill=>pill.textContent).join(',')!=='ERROR,INFO,WARN')throw new Error('pills: '+pills.map(pill=>pill.textContent));
pills[0].onclick();
if(rows().length!==1||elements['#pills'].children[0].ariaPressed!=='true')throw new Error('severity filter');
elements['#pills'].children[0].onclick();
elements['#search'].oninput({target:{value:'SLOW'}});
if(rows().length!==1||!text(rows()[0]).includes('slow query'))throw new Error('text filter');
elements['#search'].oninput({target:{value:'u1'}});
rows()[0].onclick();
const detail=find(view,node=>node.tag==='pre')[0];
if(!detail||!detail.textContent.includes('"user": "u1"')||!detail.textContent.includes('matched_terms'))throw new Error('inspector: '+detail?.textContent);
elements['#reference'].onclick();
await new Promise(resolve=>setTimeout(resolve,0));
if(!messages.some(message=>message.method==='ui/open-link'&&message.params.url==='https://app.last9.io/logs'))throw new Error('open-link missing');
const openLinks=messages.filter(message=>message.method==='ui/open-link').length;
send({mode:'rows',service:'api',reference_url:'javascript:alert(1)',rows:[]});
if(!elements['#reference'].hidden)throw new Error('unsafe open link is visible');
elements['#reference'].onclick();
await new Promise(resolve=>setTimeout(resolve,0));
if(messages.filter(message=>message.method==='ui/open-link').length!==openLinks)throw new Error('unsafe open-link request sent');
`)
}

func TestLogTableValidatesHostActionInputs(t *testing.T) {
	runLogTable(t, `
const send=structuredContent=>listener({source:parent,data:{jsonrpc:'2.0',method:'ui/notifications/tool-result',params:{structuredContent}}});
send({mode:'rows',reference_url:'javascript:alert(1)',rows:[{severity:'ERROR injected',message:'boom'}]});
if(!elements['#reference'].hidden)throw new Error('unsafe reference URL is visible');
elements['#reference'].onclick();
await new Promise(resolve=>setTimeout(resolve,0));
if(messages.some(message=>message.method==='ui/open-link'))throw new Error('unsafe reference URL reached openLink');
const severityBadge=find(elements['#view'],node=>node.className?.startsWith('sev '))[0];
if(severityBadge.className!=='sev sev-ERROR_INJECTED')throw new Error('severity class: '+severityBadge.className);
if(severityBadge.textContent!=='ERROR INJECTED')throw new Error('severity text: '+severityBadge.textContent);
send({mode:'rows',reference_url:'https://app.last9.io/logs',rows:[]});
elements['#reference'].onclick();
await new Promise(resolve=>setTimeout(resolve,0));
if(!messages.some(message=>message.method==='ui/open-link'&&message.params.url==='https://app.last9.io/logs'))throw new Error('safe reference URL did not reach openLink');
`)
}

func TestLogTableSummaryView(t *testing.T) {
	runLogTable(t, `
const view=elements['#view'];
render({structuredContent:{mode:'summary',service:'api',summary:{lines_summarized:40,truncated:true,severity_counts:{ERROR:30,INFO:10},
  histogram:{start:'t',bucket_seconds:60,counts:[10,0,30]},
  patterns:[{template:'timeout after <*> ms',count:30,samples:[{time:'t1',text:'timeout after 5 ms'}]},{template:'started',count:10,samples:[]}]}}});
if(find(view,node=>node.tag==='rect').length!==3)throw new Error('histogram bars');
if(find(view,node=>node.className==='sevbar')[0].children.length!==2)throw new Error('severity bar');
if(!elements['#badge'].textContent.startsWith('40 lines')||!elements['#badge'].textContent.includes('truncated'))throw new Error('badge: '+elements['#badge'].textContent);
const patterns=()=>find(view,node=>node.className==='item');
if(patterns().length!==2)throw new Error('patterns');
elements['#search'].oninput({target:{value:'timeout'}});
if(patterns().length!==1)throw new Error('pattern filter');
patterns()[0].onclick();
if(!find(view,node=>node.tag==='pre'&&node.textContent.includes('timeout after 5 ms')).length)throw new Error('samples not expanded');
elements['#pills'].children[1].onclick();
if(find(view,node=>node.className==='sevbar')[0].children.length!==1)throw new Error('severity pill filter');
`)
}

// Summaries collapse labels beyond the busiest six into other_severities; the
// bar must keep those lines rather than rescale the named labels to 100%.
func TestLogTableSummaryKeepsOtherSeverities(t *testing.T) {
	runLogTable(t, `
const view=elements['#view'];
render({structuredContent:{mode:'summary',summary:{lines_summarized:100,severity_counts:{ERROR:40,INFO:20},other_severities:{labels:3,lines:40},histogram:{counts:[]},patterns:[]}}});
const segments=find(view,node=>node.className==='sevbar')[0].children;
if(segments.map(segment=>segment.style).join('|')!==['width:40%;background:#dc2626','width:20%;background:#2563eb','width:40%;background:#a1a1aa'].join('|'))throw new Error('segments: '+segments.map(segment=>segment.style).join('|'));
if(segments[2].title!=='Other (3 labels): 40')throw new Error('other title: '+segments[2].title);
if(!text(find(view,node=>node.className==='legend muted')[0]).includes('OTHER 40'))throw new Error('legend: '+text(find(view,node=>node.className==='legend muted')[0]));
`)
}

func TestLogTableAggregateView(t *testing.T) {
	runLogTable(t, `
const view=elements['#view'];
render({structuredContent:{mode:'aggregate',result_type:'dataframe',columns:['count','level'],rows:[{level:'info',count:2},{level:'error',count:10},{level:'warn',count:5}]}});
const column=index=>find(view,node=>node.tag==='tr'&&!find(node,child=>child.tag==='th').length).map(row=>row.children[index].textContent);
if(column(0).join()!=='2,10,5')throw new Error('rows: '+column(0));
const sorts=()=>find(view,node=>node.tag==='button'&&node.parent?.tag==='th');
sorts()[0].onclick();
if(column(0).join()!=='2,5,10')throw new Error('ascending: '+column(0));
sorts()[0].onclick();
if(column(0).join()!=='10,5,2')throw new Error('descending: '+column(0));
elements['#search'].oninput({target:{value:'warn'}});
if(column(1).join()!=='warn')throw new Error('filter: '+column(1));
elements['#search'].oninput({target:{value:''}});
for(const [content,want] of [[{mode:'aggregate',result_type:'matrix',columns:[],rows:[]},'matrix'],[{mode:'aggregate',result_type:'dataframe',columns:[],rows:[]},'no rows']]){
  render({structuredContent:content});
  if(!text(view).includes(want))throw new Error('fallback: '+text(view));
}
`)
}

// Expanding a row or pattern and sorting a column must work from the keyboard:
// every clickable element is a native button or contains exactly one, and that
// button reports its state through aria-expanded or the header's aria-sort.
func TestLogTableControlsWorkFromKeyboard(t *testing.T) {
	runLogTable(t, `
const view=elements['#view'];
const clickable=()=>find(view,node=>typeof node.onclick==='function');
const assertKeyboardReachable=()=>{for(const node of clickable())if(node.tag!=='button'&&find(node,child=>child.tag==='button').length!==1)throw new Error(node.tag+' is clickable without one button')};
const toggles=()=>find(view,node=>node.tag==='button'&&node.ariaExpanded!=null);
const details=()=>find(view,node=>node.tag==='pre');
for(const content of [
  {mode:'rows',rows:[{time_utc:'t1',severity:'ERROR',message:'boom',attributes:{user:'u1'}},{time_utc:'t2',severity:'INFO',message:'ok'}]},
  {mode:'summary',summary:{lines_summarized:2,severity_counts:{ERROR:2},histogram:{counts:[2]},patterns:[{template:'boom <*>',count:2,samples:[{time:'t1',text:'boom 1'}]},{template:'ok',count:1,samples:[]}]}}]){
  render({structuredContent:content});
  assertKeyboardReachable();
  if(toggles().length!==2||toggles().some(button=>button.ariaExpanded!=='false'))throw new Error(content.mode+' toggles: '+toggles().map(button=>button.ariaExpanded));
  press(toggles()[0],'Enter');
  if(details().length!==1||toggles()[0].ariaExpanded!=='true'||toggles()[1].ariaExpanded!=='false')throw new Error(content.mode+' Enter did not expand');
  press(toggles()[0],' ');
  if(details().length||toggles()[0].ariaExpanded!=='false')throw new Error(content.mode+' Space did not collapse');
}
render({structuredContent:{mode:'aggregate',result_type:'dataframe',columns:['count','level'],rows:[{level:'info',count:2},{level:'error',count:10}]}});
assertKeyboardReachable();
const heads=()=>find(view,node=>node.tag==='th');
const column=()=>find(view,node=>node.tag==='tr'&&!find(node,child=>child.tag==='th').length).map(row=>row.children[0].textContent).join();
if(heads().map(head=>head.ariaSort).join()!=='none,none')throw new Error('initial aria-sort: '+heads().map(head=>head.ariaSort));
press(find(heads()[0],node=>node.tag==='button')[0],'Enter');
if(heads().map(head=>head.ariaSort).join()!=='ascending,none'||column()!=='2,10')throw new Error('ascending: '+heads().map(head=>head.ariaSort)+' '+column());
press(find(heads()[0],node=>node.tag==='button')[0],' ');
if(heads()[0].ariaSort!=='descending'||column()!=='10,2')throw new Error('descending: '+heads()[0].ariaSort+' '+column());
`)
}

func TestLogTableKeepsFocusAcrossInteractionRedraws(t *testing.T) {
	runLogTable(t, `
const view=elements['#view'];
const toggles=()=>find(view,node=>node.tag==='button'&&node.ariaExpanded!=null);
for(const content of [
  {mode:'rows',rows:[{time_utc:'t1',severity:'ERROR',message:'boom',attributes:{user:'u1'}}]},
  {mode:'summary',summary:{lines_summarized:1,severity_counts:{ERROR:1},histogram:{counts:[1]},patterns:[{template:'boom <*>',count:1,samples:[{time:'t1',text:'boom 1'}]}]}}]){
  render({structuredContent:content});
  elements['#search'].focus();
  elements['#search'].value='boom';
  elements['#search'].oninput({target:elements['#search']});
  if(document.activeElement!==elements['#search'])throw new Error(content.mode+' search redraw discarded keyboard focus');
  elements['#search'].value='';
  elements['#search'].oninput({target:elements['#search']});
  const pill=elements['#pills'].children[0];
  pill.focus();
  pill.onclick();
  if(document.activeElement!==elements['#pills'].children[0])throw new Error(content.mode+' severity redraw discarded keyboard focus');
  elements['#pills'].children[0].onclick();
  toggles()[0].focus();
  press(toggles()[0],'Enter');
  if(document.activeElement!==toggles()[0]||toggles()[0].ariaExpanded!=='true')throw new Error(content.mode+' open discarded keyboard focus');
  press(toggles()[0],' ');
  if(document.activeElement!==toggles()[0]||toggles()[0].ariaExpanded!=='false')throw new Error(content.mode+' close discarded keyboard focus');
}
render({structuredContent:{mode:'aggregate',result_type:'dataframe',columns:['count','level'],rows:[{level:'info',count:2},{level:'error',count:10}]}});
const sorts=()=>find(view,node=>node.tag==='button'&&node.parent?.tag==='th');
sorts()[1].focus();
press(sorts()[1],'Enter');
if(document.activeElement!==sorts()[1]||sorts()[1].parent.ariaSort!=='ascending')throw new Error('ascending sort discarded keyboard focus');
press(sorts()[1],' ');
if(document.activeElement!==sorts()[1]||sorts()[1].parent.ariaSort!=='descending')throw new Error('descending sort discarded keyboard focus');
`)
}

// Hosts reuse one view across calls, so every result must replace the previous
// rows, header, filters and link: the same success-to-success, success-to-error
// and success-to-empty matrix as TestTraceWaterfallAppResultTransitions.
func TestLogTableResultTransitions(t *testing.T) {
	runLogTable(t, `
const view=elements['#view'];
const ok={structuredContent:{mode:'rows',service:'api',start_time:'t0',end_time:'t1',count:1,logs_truncated:true,reference_url:'https://app.last9.io/logs',rows:[{time_utc:'04:30Z',severity:'ERROR',message:'old boom'}]}};
const fresh={structuredContent:{mode:'rows',service:'web',count:1,rows:[{time_utc:'04:31Z',severity:'INFO',message:'fresh start'}]}};
for(const [next,want,title] of [
  [fresh,'fresh start','web'],
  [{isError:true,content:[{type:'text',text:'upstream returned 502'}]},'upstream returned 502','Logs'],
  [{content:[{type:'text',text:'no logs'}]},'No log data to show.','Logs']]){
  render(ok);
  elements['#pills'].children[0].onclick();
  elements['#search'].value='old';
  elements['#search'].oninput({target:{value:'old'}});
  find(view,node=>node.className==='item')[0].onclick();
  if(!text(view).includes('old boom')||!state.open.size)throw new Error('first result not rendered');
  render(next);
  if(text(view).includes('old boom')||!text(view).includes(want))throw new Error('view: '+text(view));
  if(elements['#title'].textContent!==title)throw new Error('title: '+elements['#title'].textContent);
  if(title==='Logs'&&(elements['#window'].textContent!==''||elements['#badge'].textContent!==''||!elements['#reference'].hidden||elements['#pills'].children.length))throw new Error('stale header: '+elements['#window'].textContent+'|'+elements['#badge'].textContent);
  if(next===fresh&&elements['#reference'].hidden===false)throw new Error('stale link still shown');
  if(elements['#search'].value!==''||state.severities.size||state.text||state.open.size||state.sort)throw new Error('stale filters');
}
`)
}

func TestLogTableThemeResizeAndTeardown(t *testing.T) {
	runLogTable(t, `
if(root.dataset.theme!=='dark'||root.style.colorScheme!=='dark'||properties['--color-background-primary']!=='#111')throw new Error('initial theme');
listener({source:parent,data:{jsonrpc:'2.0',method:'ui/notifications/host-context-changed',params:{theme:'light',styles:{variables:{'--color-background-primary':'#eee'}}}}});
if(root.dataset.theme!=='light'||properties['--color-background-primary']!=='#eee')throw new Error('changed theme');
const size=messages.find(message=>message.method==='ui/notifications/size-changed');
if(size?.params?.width!==800||size?.params?.height!==300)throw new Error('size notification missing');
listener({source:parent,data:{jsonrpc:'2.0',id:99,method:'ui/resource-teardown',params:{}}});
await new Promise(resolve=>setTimeout(resolve,0));
if(!messages.some(message=>message.id===99&&Object.hasOwn(message,'result')))throw new Error('teardown response missing');
`)
}

// Code Mode scripts read the full get_logs/get_service_logs result, so the
// partial Apps envelope must not replace it, even when stateless HTTP restores
// the Apps capability into the inner call's context.
func TestLogExplorerKeepsFullResultInsideExecuteCode(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"query_result":{"status":"success","data":{"resultType":"streams","result":[
			{"stream":{"severity":"ERROR","service_name":"api"},"values":[["1700000060000000000","boom"]]}]}}}`))
	}))
	defer upstream.Close()
	cfg := writeToolTestConfig(upstream.URL)
	cfg.UseLogSearchAPI = true
	cfg.MaxGetLogsEntries = models.DefaultMaxGetLogsEntries
	cfg.CodeMode = true
	window := `start_time_iso: "2023-11-14T22:13:20Z", end_time_iso: "2023-11-14T22:23:20Z"`
	code := `return [
		Object.keys(last9.get_logs({logjson_query: [{type: "filter", query: {$eq: ["ServiceName", "api"]}}], ` + window + `})).sort().join(","),
		Object.keys(last9.get_service_logs({service_name: "api", ` + window + `})).sort().join(","),
	];`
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
		if strings.Contains(output, "mode") {
			t.Errorf("apps=%v: inner calls returned the log explorer envelope: %s", apps, output)
		}
		outputs[apps] = output
	}
	if outputs[true] != outputs[false] {
		t.Errorf("Apps inner results = %s, want the non-Apps results %s", outputs[true], outputs[false])
	}
}
