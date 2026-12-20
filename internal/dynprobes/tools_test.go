package dynprobes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDynamicProbeTools_RoundTrip(t *testing.T) {
	var authHeader string
	var createdBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/debug/probes":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			raw, _ := json.Marshal(body)
			createdBody = string(raw)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"probe-1","active":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/debug/probes":
			_, _ = w.Write([]byte(`{"probes":[{"id":"probe-1"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/debug/probes/probe-1":
			_, _ = w.Write([]byte(`{"id":"probe-1","captures":[]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/debug/probes/probe-1":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cfg := models.Config{DynamicProbesURL: srv.URL, DynamicProbesToken: "secret-tok"}
	ctx := context.Background()

	res, _, err := NewCreateDynamicProbeHandler(srv.Client(), cfg)(ctx, nil, CreateDynamicProbeArgs{
		ServiceName: "checkout", PathPrefix: "/pay", MinStatus: 500, MaxCaptures: 10, TTLSeconds: 60,
	})
	if err != nil || res.IsError {
		t.Fatalf("create failed: err=%v res=%+v", err, res)
	}
	if authHeader != "Bearer secret-tok" {
		t.Fatalf("expected bearer auth, got %q", authHeader)
	}
	if !strings.Contains(createdBody, `"ttl_seconds":60`) {
		t.Fatalf("unexpected create body: %s", createdBody)
	}

	listRes, _, _ := NewListDynamicProbesHandler(srv.Client(), cfg)(ctx, nil, ListDynamicProbesArgs{})
	if listRes.IsError || !strings.Contains(listRes.Content[0].(*mcp.TextContent).Text, "probe-1") {
		t.Fatalf("list failed: %+v", listRes)
	}

	getRes, _, _ := NewGetDynamicProbeHandler(srv.Client(), cfg)(ctx, nil, ProbeIDArgs{ProbeID: "probe-1"})
	if getRes.IsError || !strings.Contains(getRes.Content[0].(*mcp.TextContent).Text, "captures") {
		t.Fatalf("get failed: %+v", getRes)
	}

	delRes, _, _ := NewDeleteDynamicProbeHandler(srv.Client(), cfg)(ctx, nil, ProbeIDArgs{ProbeID: "probe-1"})
	if delRes.IsError || !strings.Contains(delRes.Content[0].(*mcp.TextContent).Text, `"deleted":true`) {
		t.Fatalf("delete failed: %+v", delRes)
	}
}

func TestCreateDynamicProbeRequiresReturnedID(t *testing.T) {
	tests := []struct {
		name     string
		response string
		wantErr  bool
	}{
		{name: "valid ID", response: `{"id":"probe-1","active":true}`},
		{name: "missing ID", response: `{}`, wantErr: true},
		{name: "blank ID", response: `{"id":" "}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(tt.response))
			}))
			defer srv.Close()

			res, _, err := NewCreateDynamicProbeHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})(
				context.Background(), nil, CreateDynamicProbeArgs{},
			)
			var unknown *utils.WriteOutcomeUnknownError
			if errors.As(err, &unknown) != tt.wantErr {
				t.Fatalf("unknown write outcome = %v, want %v; err=%v res=%+v", errors.As(err, &unknown), tt.wantErr, err, res)
			}
			if !tt.wantErr && (res == nil || res.IsError) {
				t.Fatalf("valid response failed: err=%v res=%+v", err, res)
			}
		})
	}
}

func TestDynamicProbeTools_Errors(t *testing.T) {
	ctx := context.Background()
	res, _, err := NewListDynamicProbesHandler(nil, models.Config{})(ctx, nil, ListDynamicProbesArgs{})
	if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "LAST9_DYNAMIC_PROBES_URL") {
		t.Fatalf("expected unset URL error, got err=%v res=%+v", err, res)
	}

	getRes, _, _ := NewGetDynamicProbeHandler(nil, models.Config{DynamicProbesURL: "http://127.0.0.1:1"})(ctx, nil, ProbeIDArgs{})
	if !getRes.IsError || !strings.Contains(getRes.Content[0].(*mcp.TextContent).Text, "probe_id") {
		t.Fatalf("expected missing probe_id error, got %+v", getRes)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()
	httpRes, _, _ := NewListDynamicProbesHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})(ctx, nil, ListDynamicProbesArgs{})
	if !httpRes.IsError || !strings.Contains(httpRes.Content[0].(*mcp.TextContent).Text, "HTTP 401") {
		t.Fatalf("expected HTTP 401 error, got %+v", httpRes)
	}
}

func TestDynamicProbeToolsRedactUpstreamErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `rejected token=secret-value customer@example.com`, http.StatusBadRequest)
	}))
	defer srv.Close()

	res, _, err := NewListDynamicProbesHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})(context.Background(), nil, ListDynamicProbesArgs{})
	if err != nil {
		t.Fatalf("list returned handler error: %v", err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	for _, secret := range []string{"secret-value"} {
		if strings.Contains(text, secret) {
			t.Fatalf("upstream error leaked %q: %s", secret, text)
		}
	}
}

func TestDynamicProbeToolsRejectOversizedResponse(t *testing.T) {
	tests := []struct {
		name      string
		response  string
		wantError bool
	}{
		{name: "small", response: `{"probes":[]}`},
		{name: "over limit", response: `{"probes":"` + strings.Repeat("x", maxRespBytes) + `"}`, wantError: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tt.response))
			}))
			defer srv.Close()

			res, _, err := NewListDynamicProbesHandler(srv.Client(), models.Config{DynamicProbesURL: srv.URL})(context.Background(), nil, ListDynamicProbesArgs{})
			if err != nil {
				t.Fatalf("list returned handler error: %v", err)
			}
			if res.IsError != tt.wantError {
				t.Fatalf("IsError = %v, want %v", res.IsError, tt.wantError)
			}
		})
	}
}
