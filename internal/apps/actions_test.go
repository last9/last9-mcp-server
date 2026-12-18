package apps

import (
	"os/exec"
	"strings"
	"testing"
)

type appActionTest struct {
	slug      string
	setup     string
	assertion string
}

func runAppActionTest(t *testing.T, tc appActionTest) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is unavailable")
	}
	var spec AppSpec
	for _, candidate := range All() {
		if candidate.Slug == tc.slug {
			spec = candidate
			break
		}
	}
	rendered := RenderHTML(spec)
	start := strings.Index(rendered, `<script type="module">`)
	end := strings.LastIndex(rendered, `</script>`)
	if start < 0 || end <= start {
		t.Fatalf("%s: script module missing", tc.slug)
	}
	module := rendered[start+len(`<script type="module">`) : end]
	prelude := `
let listener;
const calls = [];
const elements = new Map();
const makeEl = (tag = '') => ({ tag, dataset: {}, style: { setProperty(){} }, className: '', hidden: false, disabled: false, value: '', textContent: '', children: [], append(...c){ this.children.push(...c); }, replaceChildren(...c){ this.children = c; }, addEventListener(){}, setAttribute(){}, querySelectorAll(){ return []; }, getBoundingClientRect(){ return { height: 260, left: 0 }; } });
const getEl = (selector) => { if (!elements.has(selector)) elements.set(selector, makeEl()); return elements.get(selector); };
const parent = { postMessage(msg) {
  if (msg.method === 'ui/initialize') queueMicrotask(() => listener({ source: parent, data: { jsonrpc: '2.0', id: msg.id, result: { hostCapabilities: { serverTools: {}, openLinks: {}, updateModelContext: {} }, hostContext: {} } } }));
  if (msg.method === 'tools/call') { calls.push(msg.params); queueMicrotask(() => listener({ source: parent, data: { jsonrpc: '2.0', id: msg.id, result: toolResult(msg.params) } })); }
}};
globalThis.window = { addEventListener(name, fn) { if (name === 'message') listener = fn; }, parent };
globalThis.document = { documentElement: makeEl(), body: makeEl(), createElement: makeEl, querySelector: getEl };
globalThis.ResizeObserver = class { observe(){} disconnect(){} };
globalThis.requestAnimationFrame = (cb) => cb();
globalThis.getComputedStyle = () => ({ getPropertyValue(){ return ''; } });
`
	cmd := exec.Command(node, "--input-type=module")
	cmd.Stdin = strings.NewReader(prelude + tc.setup + module + tc.assertion)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s interaction failed: %v\n%s", tc.slug, err, out)
	}
}

func TestAlertBuilderStaticCreateIncludesRequiredFields(t *testing.T) {
	setup := `
function toolResult(call) {
  if (call.name === 'get_alert_groups') return { content: [{ type: 'text', text: '{"groups":[{"id":"group-1","name":"Checkout"}]}' }] };
  if (call.name === 'get_entity_kpis') return { content: [{ type: 'text', text: '{"kpis":[{"id":"kpi-1","name":"latency"}]}' }] };
  if (call.name === 'validate_alert_expression') return { content: [{ type: 'text', text: '{"valid":true}' }] };
  return { content: [{ type: 'text', text: 'ok' }] };
}
`
	assertion := `
await new Promise(r => setTimeout(r, 0));
listener({ source: parent, data: { jsonrpc: '2.0', method: 'ui/notifications/tool-result', params: { structuredContent: { signal: 'latency', expression: 'latency', severity: 'breach' } } } });
getEl('#f-group').value = 'group-1';
await getEl('#load-bindings-btn').onclick();
getEl('#f-name').value = 'Latency';
getEl('#f-expr').value = 'latency';
getEl('#f-condition').value = 'expr > 500';
getEl('#f-alert-condition').value = 'count_true(result) >= 3';
getEl('#f-eval-window').value = '5';
await getEl('#validate-btn').onclick();
await getEl('#create-btn').onclick();
const validate = calls.find(c => c.name === 'validate_alert_expression');
if (JSON.stringify(validate?.arguments) !== JSON.stringify({ entity_id: 'group-1', expression: 'latency', indicators_used: { latency: 'kpi-1' } })) throw new Error('invalid validate payload: ' + JSON.stringify(validate));
const create = calls.find(c => c.name === 'create_alert');
if (create?.arguments?.entity_id !== 'group-1') throw new Error('create entity_id missing');
const rule = create?.arguments?.alert_rule;
if (rule?.primary_indicator !== 'latency' || rule?.expression_args?.latency?.id !== 'kpi-1' || rule?.expression !== 'latency') throw new Error('invalid alert_rule: ' + JSON.stringify(rule));
if (rule?.condition !== 'expr > 500' || rule?.alert_condition !== 'count_true(result) >= 3' || rule?.eval_window !== 5) throw new Error('static fields missing: ' + JSON.stringify(rule));
`
	runAppActionTest(t, appActionTest{slug: "alert-builder", setup: setup, assertion: assertion})
}

func TestAlertBuilderRejectsModeExpressionMismatch(t *testing.T) {
	setup := `
function toolResult(call) {
  if (call.name === 'get_alert_groups') return { content: [{ type: 'text', text: '{"groups":[{"id":"group-1","name":"Checkout"}]}' }] };
  if (call.name === 'get_entity_kpis') return { content: [{ type: 'text', text: '{"kpis":[{"id":"kpi-1","name":"latency"}]}' }] };
  if (call.name === 'validate_alert_expression') return { content: [{ type: 'text', text: '{"valid":true}' }] };
  return { content: [{ type: 'text', text: 'ok' }] };
}
`
	assertion := `
await new Promise(r => setTimeout(r, 0));
listener({ source: parent, data: { jsonrpc: '2.0', method: 'ui/notifications/tool-result', params: { structuredContent: { signal: 'latency', expression: 'latency', severity: 'breach' } } } });
getEl('#f-group').value = 'group-1';
await getEl('#load-bindings-btn').onclick();
getEl('#f-name').value = 'Latency';
getEl('#f-condition').value = 'expr > 500';
getEl('#f-alert-condition').value = 'count_true(result) >= 3';
getEl('#f-eval-window').value = '5';

getEl('#f-rtype').value = 'anomaly';
getEl('#f-expr').value = 'latency';
await getEl('#validate-btn').onclick();
await getEl('#create-btn').onclick();
if (calls.some(c => c.name === 'validate_alert_expression')) throw new Error('anomaly mode validated a static expression');
if (calls.some(c => c.name === 'create_alert')) throw new Error('anomaly mode accepted a static expression');

getEl('#f-rtype').value = 'static';
getEl('#f-expr').value = 'adaptive_std_cmp(latency, 3, 2h)';
await getEl('#validate-btn').onclick();
await getEl('#create-btn').onclick();
if (calls.some(c => c.name === 'validate_alert_expression')) throw new Error('static mode validated an adaptive expression');
if (calls.some(c => c.name === 'create_alert')) throw new Error('static mode accepted an adaptive expression');
`
	runAppActionTest(t, appActionTest{slug: "alert-builder", setup: setup, assertion: assertion})
}

func TestAlertBuilderAnomalyValidatesInnerExpressionAndCreatesWrapper(t *testing.T) {
	setup := `
function toolResult(call) {
  if (call.name === 'get_alert_groups') return { content: [{ type: 'text', text: '{"groups":[{"id":"group-1","name":"Checkout"}]}' }] };
  if (call.name === 'get_entity_kpis') return { content: [{ type: 'text', text: '{"kpis":[{"id":"kpi-1","name":"latency"}]}' }] };
  if (call.name === 'validate_alert_expression') return { content: [{ type: 'text', text: '{"valid":true}' }] };
  return { content: [{ type: 'text', text: 'ok' }] };
}
`
	assertion := `
await new Promise(r => setTimeout(r, 0));
listener({ source: parent, data: { jsonrpc: '2.0', method: 'ui/notifications/tool-result', params: { structuredContent: { signal: 'latency', expression: 'adaptive_std_cmp(latency, 3, 2h)', rule_type: 'anomaly', severity: 'breach' } } } });
getEl('#f-group').value = 'group-1';
await getEl('#load-bindings-btn').onclick();
getEl('#f-name').value = 'Latency anomaly';
await getEl('#validate-btn').onclick();
await getEl('#create-btn').onclick();
const validate = calls.find(c => c.name === 'validate_alert_expression');
if (JSON.stringify(validate?.arguments) !== JSON.stringify({ entity_id: 'group-1', expression: 'latency', indicators_used: { latency: 'kpi-1' } })) throw new Error('invalid validate payload: ' + JSON.stringify(validate));
const create = calls.find(c => c.name === 'create_alert');
const rule = create?.arguments?.alert_rule;
if (rule?.expression !== 'adaptive_std_cmp(latency, 3, 2h)') throw new Error('adaptive expression missing: ' + JSON.stringify(rule));
if ('condition' in rule || 'alert_condition' in rule || 'eval_window' in rule) throw new Error('adaptive rule included static fields: ' + JSON.stringify(rule));
`
	runAppActionTest(t, appActionTest{slug: "alert-builder", setup: setup, assertion: assertion})
}

func TestAlertBuilderMultiKPIExpressionBindsEveryIndicator(t *testing.T) {
	setup := `
function toolResult(call) {
  if (call.name === 'get_alert_groups') return { content: [{ type: 'text', text: '{"groups":[{"id":"group-1","name":"Checkout"}]}' }] };
  if (call.name === 'get_entity_kpis') return { content: [{ type: 'text', text: '{"kpis":[{"id":"kpi-errors","name":"error_rate"},{"id":"kpi-latency","name":"latency"}]}' }] };
  if (call.name === 'validate_alert_expression') return { content: [{ type: 'text', text: '{"valid":true}' }] };
  return { content: [{ type: 'text', text: 'ok' }] };
}
`
	assertion := `
await new Promise(r => setTimeout(r, 0));
listener({ source: parent, data: { jsonrpc: '2.0', method: 'ui/notifications/tool-result', params: { structuredContent: { signal: 'latency', expression: 'latency + error_rate', severity: 'breach' } } } });
getEl('#f-group').value = 'group-1';
await getEl('#load-bindings-btn').onclick();
getEl('#f-name').value = 'Checkout health';
getEl('#f-expr').value = 'latency + error_rate';
getEl('#f-condition').value = 'expr > 500';
getEl('#f-alert-condition').value = 'count_true(result) >= 3';
getEl('#f-eval-window').value = '5';
await getEl('#validate-btn').onclick();
await getEl('#create-btn').onclick();
const validate = calls.find(c => c.name === 'validate_alert_expression');
const expectedIndicators = { error_rate: 'kpi-errors', latency: 'kpi-latency' };
if (JSON.stringify(validate?.arguments?.indicators_used) !== JSON.stringify(expectedIndicators)) throw new Error('incomplete validation bindings: ' + JSON.stringify(validate));
const rule = calls.find(c => c.name === 'create_alert')?.arguments?.alert_rule;
if (JSON.stringify(rule?.expression_args) !== JSON.stringify({ error_rate: { id: 'kpi-errors' }, latency: { id: 'kpi-latency' } })) throw new Error('incomplete create bindings: ' + JSON.stringify(rule));

calls.length = 0;
getEl('#f-rtype').value = 'anomaly';
getEl('#f-expr').value = 'adaptive_std_cmp(latency + error_rate, 3, 2h)';
await getEl('#validate-btn').onclick();
await getEl('#create-btn').onclick();
const anomalyValidate = calls.find(c => c.name === 'validate_alert_expression');
if (anomalyValidate?.arguments?.expression !== 'latency + error_rate' || JSON.stringify(anomalyValidate.arguments.indicators_used) !== JSON.stringify(expectedIndicators)) throw new Error('incomplete anomaly validation: ' + JSON.stringify(anomalyValidate));
const anomalyRule = calls.find(c => c.name === 'create_alert')?.arguments?.alert_rule;
if (JSON.stringify(anomalyRule?.expression_args) !== JSON.stringify({ error_rate: { id: 'kpi-errors' }, latency: { id: 'kpi-latency' } })) throw new Error('incomplete anomaly create bindings: ' + JSON.stringify(anomalyRule));
`
	runAppActionTest(t, appActionTest{slug: "alert-builder", setup: setup, assertion: assertion})
}

func TestAlertBuilderRequiresCurrentSuccessfulValidation(t *testing.T) {
	setup := `
let validationValid = false;
function toolResult(call) {
  if (call.name === 'get_alert_groups') return { content: [{ type: 'text', text: '{"groups":[{"id":"group-1","name":"Checkout"}]}' }] };
  if (call.name === 'get_entity_kpis') return { content: [{ type: 'text', text: '{"kpis":[{"id":"kpi-latency","name":"latency"}]}' }] };
  if (call.name === 'validate_alert_expression') return { content: [{ type: 'text', text: JSON.stringify({ valid: validationValid, reason: 'not valid' }) }] };
  return { content: [{ type: 'text', text: 'ok' }] };
}
`
	assertion := `
await new Promise(r => setTimeout(r, 0));
listener({ source: parent, data: { jsonrpc: '2.0', method: 'ui/notifications/tool-result', params: { structuredContent: { signal: 'latency', expression: 'latency', severity: 'breach' } } } });
getEl('#f-group').value = 'group-1';
await getEl('#load-bindings-btn').onclick();
getEl('#f-name').value = 'Latency';
getEl('#f-condition').value = 'expr > 500';
getEl('#f-alert-condition').value = 'count_true(result) >= 3';
getEl('#f-eval-window').value = '5';

getEl('#f-expr').value = 'unknown_kpi';
await getEl('#validate-btn').onclick();
if (calls.some(c => c.name === 'validate_alert_expression')) throw new Error('validated an expression with a missing binding');

getEl('#f-expr').value = 'latency';
await getEl('#validate-btn').onclick();
await getEl('#create-btn').onclick();
if (calls.some(c => c.name === 'create_alert')) throw new Error('created after valid:false');

validationValid = true;
await getEl('#validate-btn').onclick();
getEl('#f-expr').value = 'latency + 1';
await getEl('#create-btn').onclick();
if (calls.some(c => c.name === 'create_alert')) throw new Error('created after the validated expression changed');

await getEl('#validate-btn').onclick();
await getEl('#create-btn').onclick();
if (!calls.some(c => c.name === 'create_alert')) throw new Error('current valid draft was not created');
`
	runAppActionTest(t, appActionTest{slug: "alert-builder", setup: setup, assertion: assertion})
}

func TestDropRuleBuilderDoesNotExposeUnscopedCreate(t *testing.T) {
	setup := `function toolResult() { return { content: [] }; }`
	assertion := `
await new Promise(r => setTimeout(r, 0));
listener({ source: parent, data: { jsonrpc: '2.0', method: 'ui/notifications/tool-result', params: { structuredContent: { service: 'checkout', patterns: [{ template: 'failed *', count: 3 }] } } } });
const descendants = (node) => [node, ...(Array.isArray(node?.children) ? node.children.flatMap(descendants) : [])];
const labels = [...elements.values()].flatMap(descendants).map(e => e.textContent);
if (labels.includes('Create drop rule')) throw new Error('unsafe create action is still exposed');
if (calls.some(c => c.name === 'add_drop_rule')) throw new Error('add_drop_rule was called');
`
	runAppActionTest(t, appActionTest{slug: "drop-rule-builder", setup: setup, assertion: assertion})
}

func TestTraceWaterfallRelatedLogsUseTraceWindow(t *testing.T) {
	setup := `function toolResult() { return { content: [{ type: 'text', text: 'logs' }] }; }`
	assertion := `
await new Promise(r => setTimeout(r, 0));
listener({ source: parent, data: { jsonrpc: '2.0', method: 'ui/notifications/tool-result', params: { structuredContent: {
  request: { scope: { environment: 'prod' }, effective_window: { start: '2026-12-15T08:00:00Z', end: '2026-12-15T08:05:00Z' } },
  data: { summary: { start: '2026-12-15T08:01:00Z', end: '2026-12-15T08:02:00Z' }, spans: [{ span_id: 'span-1', service: 'checkout', operation: 'GET', duration_ms: 10, self_time_ms: 5 }] }, evidence: { warnings: [] }
} } } });
const row = getEl('#timeline').children.find(e => e.className === 'wf-row');
if (!row) throw new Error('span row missing');
row.children[0].onclick();
const descendants = (node) => [node, ...(Array.isArray(node?.children) ? node.children.flatMap(descendants) : [])];
const pull = descendants(getEl('#timeline')).find(e => e.textContent === 'Pull related logs');
if (!pull) throw new Error('related logs action missing');
await pull.onclick();
const call = calls.find(c => c.name === 'get_service_logs');
if (call?.arguments?.start_time_iso !== '2026-12-15T08:00:00Z' || call?.arguments?.end_time_iso !== '2026-12-15T08:05:00Z') throw new Error('trace window missing: ' + JSON.stringify(call));
if ('lookback_minutes' in call.arguments) throw new Error('lookback must not accompany absolute bounds');
`
	runAppActionTest(t, appActionTest{slug: "trace-waterfall", setup: setup, assertion: assertion})
}
