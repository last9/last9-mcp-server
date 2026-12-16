package apm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestReplayEvidence(t *testing.T) {
	const id = "12345678-1234-1234-1234-123456789012"
	const payload = `{"streams":[{"stream_id":"12345678-1234-1234-1234-123456789011","first_timestamp_ms":100000,"last_timestamp_ms":100100,"event_count":2},{"stream_id":"` + id + `","first_timestamp_ms":101000,"last_timestamp_ms":110920,"event_count":17}],"events":[{"text":"PRIVATE"}],"incomplete_reason":null}`
	args := GetSessionReplayArgs{SessionID: "checkout", Application: "cart & pay", Environment: "test", From: 100, To: 111, StreamID: id, OffsetMS: 8920}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"second stream", 200, payload, "available"},
		{"no recording", 200, `{"streams":[],"incomplete_reason":null}`, "not_found"},
		{"missing metadata", 200, `{}`, "error"},
		{"incomplete", 200, strings.Replace(payload, "null", `"PRIVATE"`, 1), "partial"},
		{"denied", 403, `PRIVATE`, "error"},
		{"expired", 410, `PRIVATE`, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if json.NewDecoder(r.Body).Decode(&body) != nil || r.Method != "POST" || body["stream_id"] != nil || body["region"] == nil || body["from"] != float64(100) || body["to"] != float64(111) || body["dimensions"].(map[string]any)["application"] != args.Application {
					t.Error("expected scoped metadata only")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			result, _, err := NewGetSessionReplayHandler(srv.Client(), testDBConfig(srv.URL))(context.Background(), nil, args)
			if tc.want == "error" {
				if err == nil || strings.Contains(err.Error(), "PRIVATE") || result != nil {
					t.Fatal("expected safe failure")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if strings.Contains(text, "PRIVATE") || !strings.Contains(text, `"availability":"`+tc.want+`"`) {
				t.Fatal("unsafe or unexpected replay evidence")
			}
			if tc.want != "available" {
				if result.Meta != nil {
					t.Fatal("unverified link")
				}
				return
			}
			link, err := url.Parse(result.Meta["reference_url"].(string))
			if err != nil {
				t.Fatal(err)
			}
			q := link.Query()
			if link.Scheme != "https" || link.Host != "app.last9.io" || q.Get("cluster") != "test-cluster" {
				t.Fatalf("link %q is not an absolute Last9 UI URL", link)
			}
			if link.Path != "/v2/organizations/test-org/rum" || q.Get("rumTab") != "sessions" || q.Get("sessionId") != "checkout" || q.Get("replayOffset") != "8920" || q.Get("replayStream") != id || q.Get("application") != args.Application || q.Get("from") != "100" || q.Get("to") != "111" {
				t.Fatal("incorrect link scope")
			}
		})
	}
}
