package dashboards

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestUpdateDashboardHandler_RequiresID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("server should not be called")
	}))
	defer srv.Close()

	dash := json.RawMessage(`{"name":"x","panels":[]}`)
	handler := NewUpdateDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, UpdateDashboardArgs{
		DashboardRequest: DashboardRequest{Dashboard: dash},
	})
	if err == nil {
		t.Fatal("expected validation error for empty ID")
	}
}

func TestUpdateDashboardHandler_InvalidMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("server should not be called")
	}))
	defer srv.Close()

	dash := json.RawMessage(`{"name":"x","panels":[]}`)
	handler := NewUpdateDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, UpdateDashboardArgs{
		ID: "uuid-1",
		DashboardRequest: DashboardRequest{
			Dashboard: dash,
			Metadata:  json.RawMessage(`not-json`),
		},
	})
	if err == nil {
		t.Fatal("expected validation error for invalid metadata")
	}
}

func TestUpdateDashboardHandler_RejectsUnknownQueryType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("server should not be called")
	}))
	defer srv.Close()

	dash := json.RawMessage(`{"name":"x","panels":[{"name":"Errors","queries":[{"query_type":"logjson","telemetry":"logs","expr":"[]"}]}]}`)
	handler := NewUpdateDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	_, _, err := handler(context.Background(), &mcp.CallToolRequest{}, UpdateDashboardArgs{
		ID:               "uuid-1",
		DashboardRequest: DashboardRequest{Dashboard: dash},
	})
	want := "panels[0].queries[0]: query_type 'logjson' is not valid for telemetry logs; use log_json, log_ql or log_raw"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestUpdateDashboardHandler_PUTsToID(t *testing.T) {
	var capturedMethod, capturedPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			capturedMethod = r.Method
			capturedPath = r.URL.Path
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"dashboard":{"id":"uuid-1","name":"Updated"}}`))
	}))
	defer srv.Close()

	dash := json.RawMessage(`{"name":"Updated","panels":[]}`)
	meta := json.RawMessage(`{"_category":"custom","_type":"metrics"}`)
	handler := NewUpdateDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, UpdateDashboardArgs{
		ID: "uuid-1",
		DashboardRequest: DashboardRequest{
			Dashboard: dash,
			Metadata:  meta,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if capturedMethod != http.MethodPut {
		t.Fatalf("method %s", capturedMethod)
	}
	if capturedPath != "/dashboards/uuid-1" {
		t.Fatalf("path %s", capturedPath)
	}
	refURL, ok := result.Meta["reference_url"].(string)
	if !ok || refURL != "https://app.last9.io/v2/organizations/test-org/dashboards/uuid-1" {
		t.Fatalf("reference_url %q", refURL)
	}
}

func TestUpdateDashboardHandler_ReturnsStoredIdentityFields(t *testing.T) {
	const stored = `{"dashboard":{"id":"uuid-1","name":"Updated","created_by":"user-7","created_at":1735689600},"metadata":{"_category":"custom","_type":"metrics"}}`
	var gets int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodGet:
			gets++
			if gets == 1 {
				_, _ = w.Write([]byte(`{"dashboard":{"id":"uuid-1","readonly":false}}`))
				return
			}
			_, _ = w.Write([]byte(stored))
		case http.MethodPut:
			_, _ = w.Write([]byte(`{"dashboard":{"id":"uuid-1","name":"Updated","created_by":"","created_at":0},"metadata":null}`))
		default:
			t.Errorf("method = %s", r.Method)
		}
	}))
	defer srv.Close()

	handler := NewUpdateDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, UpdateDashboardArgs{
		ID: "uuid-1",
		DashboardRequest: DashboardRequest{
			Dashboard: json.RawMessage(`{"name":"Updated","panels":[]}`),
			Metadata:  json.RawMessage(`{"_category":"custom","_type":"metrics"}`),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	readResult, _, err := NewGetDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))(
		context.Background(), &mcp.CallToolRequest{}, GetDashboardArgs{ID: "uuid-1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if gets != 3 {
		t.Fatalf("GET requests = %d, want 3", gets)
	}
	var updateResponse, readResponse map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &updateResponse); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(readResult.Content[0].(*mcp.TextContent).Text), &readResponse); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(updateResponse, readResponse) {
		t.Fatalf("update response = %#v, get response = %#v", updateResponse, readResponse)
	}
}

func TestUpdateDashboardHandler_RejectsMissingDashboardOnReadback(t *testing.T) {
	for _, readback := range []string{`{}`, `{"dashboard":null}`} {
		t.Run(readback, func(t *testing.T) {
			var gets int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method {
				case http.MethodGet:
					gets++
					if gets == 1 {
						_, _ = w.Write([]byte(`{"dashboard":{"id":"uuid-1","readonly":false}}`))
						return
					}
					_, _ = w.Write([]byte(readback))
				case http.MethodPut:
					_, _ = w.Write([]byte(`{"dashboard":{"id":"uuid-1","name":"Updated"}}`))
				default:
					t.Errorf("method = %s", r.Method)
				}
			}))
			defer srv.Close()

			handler := NewUpdateDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
			result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, UpdateDashboardArgs{
				ID: "uuid-1",
				DashboardRequest: DashboardRequest{
					Dashboard: json.RawMessage(`{"name":"Updated","panels":[]}`),
				},
			})
			if result != nil {
				t.Fatalf("result = %#v, want nil", result)
			}
			var unknown *utils.WriteOutcomeUnknownError
			if !errors.As(err, &unknown) {
				t.Fatalf("error = %v, want WriteOutcomeUnknownError", err)
			}
		})
	}
}

func TestUpdateDashboardHandler_PreservesLiteralHTMLCharacters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"dashboard":{"id":"uuid-1","name":"a\u003cb\u003e\u0026c"}}`))
	}))
	defer srv.Close()

	handler := NewUpdateDashboardHandler(srv.Client(), testDashboardConfig(srv.URL))
	result, _, err := handler(context.Background(), &mcp.CallToolRequest{}, UpdateDashboardArgs{
		ID: "uuid-1",
		DashboardRequest: DashboardRequest{
			Dashboard: json.RawMessage(`{"name":"a<b>&c","panels":[]}`),
			Metadata:  json.RawMessage(`{"_category":"custom","_type":"metrics"}`),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if text := result.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, `"name":"a<b>&c"`) {
		t.Fatalf("HTML characters were not preserved literally: %s", text)
	}
}
