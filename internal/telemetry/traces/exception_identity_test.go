package traces

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type exceptionIdentityVector struct {
	Description   string  `json:"description"`
	ExceptionType string  `json:"exception_type"`
	ServiceName   string  `json:"service_name"`
	SpanName      string  `json:"span_name"`
	Env           *string `json:"env"`
	Fingerprint   string  `json:"fingerprint"`
	ExceptionID   string  `json:"exception_id"`
}

// These vectors come verbatim from the Discover Exceptions dashboard at
// last9/last9@69566228710b2704a110d0e2801e2d0955bbe314.
// Null env means narrowed; any string, including empty, means All-envs mode.
func loadExceptionIdentityVectors(t *testing.T) []exceptionIdentityVector {
	t.Helper()
	raw, err := os.ReadFile("testdata/fingerprint.vectors.json")
	if err != nil {
		t.Fatalf("read vectors: %v", err)
	}
	var vectors []exceptionIdentityVector
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("decode vectors: %v", err)
	}
	if len(vectors) == 0 {
		t.Fatal("no vectors")
	}
	return vectors
}

func TestIdentifyException_MatchesDashboardVectors(t *testing.T) {
	fingerprintFormat := regexp.MustCompile(`^[0-9a-f]{8}$`)
	for _, v := range loadExceptionIdentityVectors(t) {
		t.Run(v.Description, func(t *testing.T) {
			row := exceptionAggregate{
				ExceptionType: v.ExceptionType,
				ServiceName:   v.ServiceName,
				SpanName:      v.SpanName,
			}
			if v.Env != nil {
				row.DeploymentEnvironment = *v.Env
			}

			got := identifyException(row, v.Env != nil)

			if got.Fingerprint != v.Fingerprint {
				t.Errorf("fingerprint = %q, want %q", got.Fingerprint, v.Fingerprint)
			}
			if !fingerprintFormat.MatchString(got.Fingerprint) {
				t.Errorf("fingerprint %q is not 8 lowercase hex chars", got.Fingerprint)
			}
			if got.ID != v.ExceptionID {
				t.Errorf("exception_id = %q, want %q", got.ID, v.ExceptionID)
			}
		})
	}
}

func TestExceptionFingerprint_PadsLeadingZeros(t *testing.T) {
	if got := exceptionFingerprint("OverflowError:svc:op124200警."); got != "00000001" {
		t.Errorf("fingerprint = %q, want %q", got, "00000001")
	}
}

func TestIdentifyException_EnvSuffixOnlyInAllEnvsMode(t *testing.T) {
	row := exceptionAggregate{
		ExceptionType:         "TypeError",
		ServiceName:           "web",
		SpanName:              "View",
		DeploymentEnvironment: "production",
	}

	if got := identifyException(row, false).ID; got != "1b589f62-web-View" {
		t.Errorf("narrowed id = %q, want no env suffix", got)
	}
	if got := identifyException(row, true).ID; got != "1b589f62-web-View-production" {
		t.Errorf("all-envs id = %q, want env suffix", got)
	}
}

type exceptionWindow struct{ start, end time.Time }

var exceptionTestWindow = exceptionWindow{
	start: time.Date(2026, 1, 20, 10, 0, 0, 0, time.UTC),
	end:   time.Date(2026, 1, 20, 11, 0, 0, 0, time.UTC),
}

func exceptionTestConfig(apiURL string) models.Config {
	return models.Config{
		APIBaseURL:         apiURL,
		PrometheusReadURL:  "https://prom.example.com",
		PrometheusUsername: "prom-user",
		PrometheusPassword: "prom-pass",
		OrgSlug:            "acme",
		ClusterID:          "cluster-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-access-token",
			ExpiresAt:   time.Now().Add(24 * time.Hour),
		},
	}
}

type getExceptionsTestRequest struct {
	Args           GetExceptionsArgs
	CallRequest    *mcp.CallToolRequest
	InstantBody    string
	InstantHandler http.HandlerFunc
	RangeHandler   http.HandlerFunc
	Window         exceptionWindow
}

type getExceptionsTestResponse struct {
	Exceptions []map[string]any `json:"exceptions"`
	StartTime  string           `json:"start_time"`
	EndTime    string           `json:"end_time"`
}

func fixtureHTTPError(t *testing.T, w http.ResponseWriter, format string, args ...any) {
	t.Helper()
	t.Errorf(format, args...)
	http.Error(w, fmt.Sprintf(format, args...), http.StatusInternalServerError)
}

func runGetExceptionsResponse(t *testing.T, request getExceptionsTestRequest) getExceptionsTestResponse {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case constants.EndpointPromQueryInstant:
			if request.InstantHandler != nil {
				request.InstantHandler(w, r)
				return
			}
			io.WriteString(w, request.InstantBody)
		case constants.EndpointPromQuery:
			if request.RangeHandler == nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			request.RangeHandler(w, r)
		default:
			fixtureHTTPError(t, w, "unexpected path: %s", r.URL.Path)
		}
	}))
	defer server.Close()

	window := request.Window
	if window.start.IsZero() {
		window = exceptionTestWindow
	}
	request.Args.StartTimeISO = new(window.start.Format(time.RFC3339Nano))
	request.Args.EndTimeISO = window.end.Format(time.RFC3339Nano)
	callRequest := request.CallRequest
	if callRequest == nil {
		callRequest = &mcp.CallToolRequest{}
	}
	result, _, err := NewGetExceptionsHandler(server.Client(), exceptionTestConfig(server.URL))(context.Background(), callRequest, request.Args)
	if err != nil {
		t.Fatalf("handler returned error: %v", err)
	}
	if result.IsError {
		t.Fatalf("tool error: %s", utils.GetTextContent(t, result))
	}

	var payload getExceptionsTestResponse
	if err := json.Unmarshal([]byte(utils.GetTextContent(t, result)), &payload); err != nil {
		t.Fatalf("decode tool response: %v", err)
	}
	return payload
}

// runGetExceptions serves the configured instant and range responses and returns exception rows.
func runGetExceptions(t *testing.T, request getExceptionsTestRequest) []map[string]any {
	t.Helper()
	return runGetExceptionsResponse(t, request).Exceptions
}

func exceptionLinkParams(t *testing.T, row map[string]any) url.Values {
	t.Helper()
	link, ok := row["url"].(string)
	if !ok {
		t.Fatalf("row has no url: %#v", row)
	}
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse url %q: %v", link, err)
	}
	if parsed.Path != "/v2/organizations/acme/exceptions" {
		t.Fatalf("url path = %q", parsed.Path)
	}
	return parsed.Query()
}

func TestGetExceptionsHandler_IdentifiesRowsInAllEnvsMode(t *testing.T) {
	rows := runGetExceptions(t, getExceptionsTestRequest{InstantBody: `[
		{"metric":{"exception_type":"TypeError","service_name":"web","span_name":"View","span_kind":"SPAN_KIND_SERVER","env":"production"},"value":[1768906800,"7"]},
		{"metric":{"exception_type":"TypeError","service_name":"web","span_name":"View","span_kind":"SPAN_KIND_SERVER"},"value":[1768906800,"2"]}
	]`})
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}

	withEnv, withoutEnv := rows[0], rows[1]
	if withEnv["fingerprint"] != "1b589f62" || withoutEnv["fingerprint"] != "1b589f62" {
		t.Fatalf("fingerprints = %v, %v; want 1b589f62 (dashboard vector)", withEnv["fingerprint"], withoutEnv["fingerprint"])
	}
	if withEnv["exception_id"] != "1b589f62-web-View-production" {
		t.Errorf("exception_id = %v, want env suffix in All-envs mode", withEnv["exception_id"])
	}
	if withoutEnv["exception_id"] != "1b589f62-web-View-" {
		t.Errorf("exception_id = %v, want the dashboard's empty env suffix", withoutEnv["exception_id"])
	}

	params := exceptionLinkParams(t, withEnv)
	if params.Get("exception_id") != "1b589f62-web-View" {
		t.Errorf("link exception_id = %q, want the id the env-narrowed page gives the row", params.Get("exception_id"))
	}
	if params.Get("filter") != `["deployment_environment=\"production\""]` {
		t.Errorf("link filter = %q, want the row's env", params.Get("filter"))
	}
	if params.Get("from") != "1768903200" || params.Get("to") != "1768906800" || params.Get("cluster") != "cluster-1" {
		t.Errorf("link window/cluster = %v", params)
	}

	// Without a URL env filter the page applies the env the reader last picked in Discover,
	// which would hide this row, so the link selects Not Set explicitly.
	params = exceptionLinkParams(t, withoutEnv)
	if params.Get("exception_id") != "1b589f62-web-View" {
		t.Errorf("link exception_id = %q, want the id the Not Set page gives the row", params.Get("exception_id"))
	}
	if params.Get("filter") != `["deployment_environment=\"\""]` {
		t.Errorf("link filter = %q, want the dashboard's Not Set selection", params.Get("filter"))
	}
}

func TestGetExceptionsHandler_IdentifiesRowsWithEnvArg(t *testing.T) {
	rows := runGetExceptions(t, getExceptionsTestRequest{Args: GetExceptionsArgs{Env: "prod"}, InstantBody: `[
		{"metric":{"exception_type":"","service_name":"","span_name":"","env":"prod"},"value":[1768906800,"3"]}
	]`})
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}

	row := rows[0]
	if row["exception_type"] != "Unknown" || row["service_name"] != "Unknown" || row["span_name"] != "Unknown" {
		t.Fatalf("missing labels must default to the dashboard's Unknown label: %#v", row)
	}
	if row["fingerprint"] != "7b5bae37" {
		t.Errorf("fingerprint = %v, want 7b5bae37 (dashboard vector for Unknown defaults)", row["fingerprint"])
	}
	if row["exception_id"] != "7b5bae37-Unknown-Unknown" {
		t.Errorf("exception_id = %v, want no env suffix when env is given", row["exception_id"])
	}

	params := exceptionLinkParams(t, row)
	if params.Get("exception_id") != "7b5bae37-Unknown-Unknown" {
		t.Errorf("link exception_id = %q", params.Get("exception_id"))
	}
	if params.Get("filter") != `["deployment_environment=\"prod\""]` {
		t.Errorf("link filter = %q, want the env arg", params.Get("filter"))
	}
}
