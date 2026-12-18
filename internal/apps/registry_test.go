package apps

import (
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

var externalOriginRef = regexp.MustCompile(`(?i)(?:src|href)\s*=\s*["']https?://`)

func TestRegistrySpecsAreSelfContainedAndWithinBudget(t *testing.T) {
	specs := All()
	if len(specs) != 14 {
		t.Fatalf("len(All()) = %d, want 14", len(specs))
	}
	seenURIs := map[string]bool{}
	seenTools := map[string]bool{}
	for _, spec := range specs {
		if !strings.HasPrefix(spec.URI, "ui://last9/") {
			t.Errorf("%s: URI %q must start with ui://last9/", spec.Slug, spec.URI)
		}
		if seenURIs[spec.URI] {
			t.Errorf("duplicate URI %q", spec.URI)
		}
		seenURIs[spec.URI] = true
		if len(spec.ToolNames) == 0 {
			t.Errorf("%s: empty ToolNames", spec.Slug)
		}
		for _, toolName := range spec.ToolNames {
			if seenTools[toolName] {
				t.Errorf("duplicate ToolName %q", toolName)
			}
			seenTools[toolName] = true
		}
		rendered := RenderHTML(spec)
		if rendered == "" {
			t.Errorf("%s: rendered HTML is empty", spec.Slug)
		}
		if len(rendered) > spec.MaxHTMLBytes {
			t.Errorf("%s: rendered HTML is %d bytes, max %d", spec.Slug, len(rendered), spec.MaxHTMLBytes)
		}
		if externalOriginRef.MatchString(rendered) {
			t.Errorf("%s: rendered HTML references an external origin", spec.Slug)
		}
		if strings.Contains(rendered, "/*__MCP_APPS_BRIDGE__*/") || strings.Contains(rendered, "/*__MCP_APPS_TOKENS__*/") {
			t.Errorf("%s: unreplaced template placeholder in rendered HTML", spec.Slug)
		}
	}
}

func TestBridgeAvoidsUntrustedMethodDispatch(t *testing.T) {
	if strings.Contains(BridgeJS(), "handlers.get(message.method)") {
		t.Fatal("bridge dispatches untrusted method name directly")
	}
}

func TestAppsModulesBootAndCompleteHandshakeInNode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	for _, spec := range All() {
		t.Run(spec.Slug, func(t *testing.T) {
			rendered := RenderHTML(spec)
			start := strings.Index(rendered, `<script type="module">`)
			end := strings.LastIndex(rendered, `</script>`)
			if start < 0 || end <= start {
				t.Fatalf("%s: script module missing", spec.Slug)
			}
			module := rendered[start+len(`<script type="module">`) : end]
			prelude := `
let listener;
const messages = [];
const parent = { postMessage(msg) {
  messages.push(msg);
  if (msg.method === 'ui/initialize') queueMicrotask(() => listener({ source: parent, data: { jsonrpc: '2.0', id: msg.id, result: { hostCapabilities: { serverTools: {}, openLinks: {}, updateModelContext: {}, message: {} }, hostContext: { theme: 'dark' } } } }));
}};
const makeEl = () => ({ dataset: {}, style: { setProperty(){} }, className: '', hidden: false, children: [], append(...c){ this.children.push(...c); }, replaceChildren(...c){ this.children = c; }, addEventListener(){}, querySelectorAll(){ return []; }, getBoundingClientRect(){ return { height: 260, left: 0 }; }, getContext(){ return { scale(){}, beginPath(){}, moveTo(){}, lineTo(){}, stroke(){}, fillText(){}, measureText(){ return { width: 10 }; }, save(){}, restore(){} }; } });
const root = makeEl();
globalThis.devicePixelRatio = 1;
globalThis.getComputedStyle = () => ({ getPropertyValue(){ return ''; }, color: '#fafafa' });
globalThis.requestAnimationFrame = (cb) => cb();
globalThis.ResizeObserver = class { observe(){} disconnect(){} };
globalThis.window = { innerWidth: 1000, addEventListener(name, fn) { if (name === 'message') listener = fn; }, parent };
globalThis.document = { documentElement: root, body: makeEl(), createElement: makeEl, querySelector: makeEl };
`
			assertion := `
await new Promise(r => setTimeout(r, 10));
if (!messages.some(m => m.method === 'ui/notifications/initialized')) throw new Error('initialized notification missing');
if (!messages.some(m => m.method === 'ui/notifications/size-changed')) throw new Error('size-changed notification missing');
listener({ source: parent, data: { jsonrpc: '2.0', id: 77, method: 'ui/resource-teardown', params: {} } });
await new Promise(r => setTimeout(r, 0));
if (!messages.some(m => m.id === 77 && Object.hasOwn(m, 'result'))) throw new Error('teardown reply missing');
process.exit(0);
`
			cmd := exec.Command(node, "--input-type=module")
			cmd.Stdin = strings.NewReader(prelude + module + assertion)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s handshake failed: %v\n%s", spec.Slug, err, out)
			}
		})
	}
}
