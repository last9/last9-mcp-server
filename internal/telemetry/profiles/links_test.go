package profiles

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func profilesLinkServer(t *testing.T, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write(dataframeBody(map[string]any{
				"StackHash": "1",
				"Frames":    "leaf" + FrameDelimiter + "main",
				"samples":   float64(10),
			}))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func profilesReferenceQuery(t *testing.T, res *mcp.CallToolResult) url.Values {
	t.Helper()
	if res == nil || res.IsError {
		t.Fatalf("unexpected result: %+v", res)
	}
	raw, ok := res.Meta["reference_url"].(string)
	if !ok || raw == "" {
		t.Fatalf("missing reference_url in meta: %v", res.Meta)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse reference_url %q: %v", raw, err)
	}
	if u.Path != "/v2/organizations/acme/profiles" {
		t.Fatalf("path = %q", u.Path)
	}
	return u.Query()
}

func TestProfilesHandlers_ProfilesLink(t *testing.T) {
	start := time.Date(2026, time.February, 9, 10, 0, 0, 0, time.UTC)
	end := start.Add(30 * time.Minute)
	srv := profilesLinkServer(t, http.StatusOK)
	cfg := testCfg(srv.URL)
	cfg.OrgSlug = "acme"
	cfg.ClusterID = "last9-cluster-id"
	ctx := context.Background()
	req := &mcp.CallToolRequest{}
	startISO, endISO := start.Format(time.RFC3339), end.Format(time.RFC3339)

	cases := []struct {
		name string
		run  func() (*mcp.CallToolResult, any, error)
		want map[string]string
	}{
		{"flamegraph", func() (*mcp.CallToolResult, any, error) {
			return NewGetFlamegraphHandler(srv.Client(), cfg)(ctx, req, GetFlamegraphArgs{
				Service: "api", Env: "prod", Cluster: "k8s-east", Namespace: "payments", Runtime: "go",
				ProfileType: "alloc", StartTimeISO: startISO, EndTimeISO: endISO,
			})
		}, map[string]string{
			"from": "1770631200", "to": "1770633000", "service": "api", "env": "prod",
			"cluster": "k8s-east", "namespace": "payments", "runtime": "go",
			"profileType": "alloc", "profileTab": "flamegraph",
		}},
		{"top_functions", func() (*mcp.CallToolResult, any, error) {
			return NewGetTopFunctionsHandler(srv.Client(), cfg)(ctx, req, GetTopFunctionsArgs{
				Service: "api", StartTimeISO: startISO, EndTimeISO: endISO,
			})
		}, map[string]string{"from": "1770631200", "to": "1770633000", "service": "api", "profileTab": "top-functions"}},
		{"summary", func() (*mcp.CallToolResult, any, error) {
			return NewGetProfileSummaryHandler(srv.Client(), cfg)(ctx, req, GetProfileSummaryArgs{
				Service: "api", ProfileType: "wall", StartTimeISO: startISO, EndTimeISO: endISO,
			})
		}, map[string]string{"from": "1770631200", "to": "1770633000", "service": "api", "profileType": "wall"}},
		{"services", func() (*mcp.CallToolResult, any, error) {
			return NewGetProfileServicesHandler(srv.Client(), cfg)(ctx, req, GetProfileServicesArgs{
				Env: "prod", StartTimeISO: startISO, EndTimeISO: endISO,
			})
		}, map[string]string{"from": "1770631200", "to": "1770633000", "env": "prod"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, _, err := tc.run()
			if err != nil {
				t.Fatal(err)
			}
			q := profilesReferenceQuery(t, res)
			for k, v := range tc.want {
				if got := q.Get(k); got != v {
					t.Errorf("%s = %q, want %q", k, got, v)
				}
			}
			// Exact param set: no cluster ID leak, no defaulted profileType or tab.
			if len(q) != len(tc.want) {
				t.Errorf("params = %v, want exactly %v", q, tc.want)
			}
		})
	}
}

func TestProfilesHandlers_NoLinkOnError(t *testing.T) {
	srv := profilesLinkServer(t, http.StatusInternalServerError)
	cfg := testCfg(srv.URL)
	cfg.OrgSlug = "acme"

	res, _, err := NewGetFlamegraphHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, GetFlamegraphArgs{Service: "api"})
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || !res.IsError {
		t.Fatalf("expected tool error result, got %+v", res)
	}
	if _, ok := res.Meta["reference_url"]; ok {
		t.Fatalf("error result must not carry a link: %v", res.Meta)
	}
}

// decodeArgs decodes tool arguments the way the MCP server does, so an
// explicitly empty field stays distinct from an omitted one.
func decodeArgs[T any](t *testing.T, args map[string]any) T {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

type profileHandler func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, any, error)

// scopedProfileHandlers runs each trace/span-scoped profile tool for service
// "api" with the given extra arguments.
func scopedProfileHandlers(t *testing.T, client *http.Client, cfg models.Config, extra map[string]any) map[string]profileHandler {
	t.Helper()
	args := map[string]any{"service": "api"}
	for k, v := range extra {
		args[k] = v
	}
	flamegraph := decodeArgs[GetFlamegraphArgs](t, args)
	topFunctions := decodeArgs[GetTopFunctionsArgs](t, args)
	summary := decodeArgs[GetProfileSummaryArgs](t, args)
	return map[string]profileHandler{
		"flamegraph": func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			return NewGetFlamegraphHandler(client, cfg)(ctx, req, flamegraph)
		},
		"top_functions": func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			return NewGetTopFunctionsHandler(client, cfg)(ctx, req, topFunctions)
		},
		"summary": func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, any, error) {
			return NewGetProfileSummaryHandler(client, cfg)(ctx, req, summary)
		},
	}
}

// The Profiles page cannot restore a trace or span scope, so a link from a
// trace- or span-filtered result would open service-wide samples instead.
func TestProfilesHandlers_NoLinkForTraceOrSpanScope(t *testing.T) {
	srv := profilesLinkServer(t, http.StatusOK)
	cfg := testCfg(srv.URL)
	cfg.OrgSlug = "acme"
	ctx := context.Background()
	req := &mcp.CallToolRequest{}
	const traceID, spanID = "00112233445566778899aabbccddeeff", "0123456789abcdef"

	scopes := []struct {
		name string
		args map[string]any
	}{
		{"trace_and_span", map[string]any{"trace_id": traceID, "span_id": spanID}},
		{"trace_only", map[string]any{"trace_id": traceID}},
		{"span_only", map[string]any{"span_id": spanID}},
	}
	for _, scope := range scopes {
		for name, run := range scopedProfileHandlers(t, srv.Client(), cfg, scope.args) {
			t.Run(scope.name+"/"+name, func(t *testing.T) {
				res, _, err := run(ctx, req)
				if err != nil {
					t.Fatal(err)
				}
				if res == nil || res.IsError {
					t.Fatalf("unexpected result: %+v", res)
				}
				if link, ok := res.Meta["reference_url"]; ok {
					t.Fatalf("trace/span-scoped result must not link to the service-wide page: %v", link)
				}
			})
		}
	}
}

// A blank, malformed or wrong-kind trace/span ID must fail before any query:
// trimming it to "" would silently widen the result to the whole service.
func TestProfilesHandlers_RejectInvalidTraceOrSpanID(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	cfg := testCfg(srv.URL)
	ctx := context.Background()
	req := &mcp.CallToolRequest{}
	const traceID, spanID = "00112233445566778899aabbccddeeff", "0123456789abcdef"

	cases := []struct {
		name    string
		args    map[string]any
		wantArg string
	}{
		{"empty_trace", map[string]any{"trace_id": ""}, "trace_id"},
		{"empty_span", map[string]any{"span_id": ""}, "span_id"},
		{"blank_trace", map[string]any{"trace_id": "   "}, "trace_id"},
		{"blank_span", map[string]any{"span_id": "\t"}, "span_id"},
		{"injection_trace", map[string]any{"trace_id": "' OR 1=1"}, "trace_id"},
		{"oversized_trace", map[string]any{"trace_id": strings.Repeat("a", 4096)}, "trace_id"},
		{"span_as_trace", map[string]any{"trace_id": spanID}, "trace_id"},
		{"zero_trace", map[string]any{"trace_id": strings.Repeat("0", 32)}, "trace_id"},
		{"trace_as_span", map[string]any{"trace_id": traceID, "span_id": traceID}, "span_id"},
		{"backslash_span", map[string]any{"span_id": `0123456789abcde\`}, "span_id"},
	}
	for _, tc := range cases {
		for name, run := range scopedProfileHandlers(t, srv.Client(), cfg, tc.args) {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				calls.Store(0)
				res, _, err := run(ctx, req)
				if err == nil {
					t.Fatalf("expected an error naming %s, got result %+v", tc.wantArg, res)
				}
				if !strings.Contains(err.Error(), tc.wantArg) {
					t.Fatalf("error %q does not name %s", err, tc.wantArg)
				}
				if n := calls.Load(); n != 0 {
					t.Fatalf("made %d upstream calls for an invalid ID, want 0", n)
				}
			})
		}
	}
}

// Stored IDs are lowercase hex; an uppercase ID copied from a trace view must still match.
func TestProfilesHandlers_NormalizeTraceAndSpanID(t *testing.T) {
	var body atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body.Store(string(raw))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(dataframeBody(map[string]any{"StackHash": "1", "Frames": "main", "samples": float64(1)}))
	}))
	t.Cleanup(srv.Close)

	args := decodeArgs[GetFlamegraphArgs](t, map[string]any{
		"service": "api", "trace_id": " 00112233445566778899AABBCCDDEEFF ", "span_id": "0123456789ABCDEF",
	})
	_, _, err := NewGetFlamegraphHandler(srv.Client(), testCfg(srv.URL))(context.Background(), &mcp.CallToolRequest{}, args)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := body.Load().(string)
	for _, want := range []string{`00112233445566778899aabbccddeeff`, `0123456789abcdef`} {
		if !strings.Contains(got, want) {
			t.Fatalf("request body %s missing normalized ID %s", got, want)
		}
	}
}
