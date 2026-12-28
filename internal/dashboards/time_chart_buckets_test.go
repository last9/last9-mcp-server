package dashboards

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestBucketTotal(t *testing.T) {
	const filter = `{"query":{"$and":[{"$gt":["attributes['id']",9007199254740993]}]},"type":"filter"}`
	for name, tc := range map[string]struct{ expr, want string }{
		"grouped total keeps filter and exact numbers": {
			`[` + filter + `,{"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"n"}],"groupby":{"ServiceName":"service"}}]`,
			`[` + filter + `,{"as":"n","function":{"$count":[]},"groupby":{"ServiceName":"service"},"type":"window_aggregate","window":["5","minutes"]}]`},
		"already windowed":  {windowAggregate, ""},
		"two functions":     {twoTotals, ""},
		"no aggregate":      {filterOnlyStages, ""},
		"stage after total": {`[{"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"n"}]},` + filter + `]`, ""},
		"list groupby":      {`[{"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"n"}],"groupby":["ServiceName"]}]`, ""},
		"time in groupby":   {`[{"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"n"}],"groupby":{"__ts__":"ts"}}]`, ""},
		"unknown stage key": {`[{"type":"aggregate","aggregates":[{"function":{"$count":[]},"as":"n"}],"limit":5}]`, ""},
		"not JSON":          {`$query`, ""},
		"empty":             {`[]`, ""},
	} {
		got, ok := bucketTotal(tc.expr)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: got %q, %v; want %q", name, got, ok, tc.want)
		}
	}
}

func TestDashboardWritesBucketTimeChartTotals(t *testing.T) {
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			var body struct {
				Dashboard json.RawMessage `json:"dashboard"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode %s body: %v", r.Method, err)
			}
			sent = string(body.Dashboard)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"dashboard":{"id":"dash-1"}}`))
	}))
	t.Cleanup(srv.Close)
	cfg := testDashboardConfig(srv.URL)

	write := map[string]func(DashboardRequest) (*mcp.CallToolResult, any, error){
		"create": func(req DashboardRequest) (*mcp.CallToolResult, any, error) {
			return NewCreateDashboardHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, CreateDashboardArgs{DashboardRequest: req})
		},
		"update": func(req DashboardRequest) (*mcp.CallToolResult, any, error) {
			return NewUpdateDashboardHandler(srv.Client(), cfg)(context.Background(), &mcp.CallToolRequest{}, UpdateDashboardArgs{ID: "dash-1", DashboardRequest: req})
		},
	}
	for tool, call := range write {
		for expr, wantNote := range map[string]string{plainAggregate: `panels[1] "Errors"`, windowAggregate: ""} {
			dashboard, err := json.Marshal(map[string]any{"name": "Example", "panels": []any{
				rulePanel("Total", "table", "log_json", "logs", plainAggregate),
				rulePanel("Errors", "bar", "log_json", "logs", expr),
			}})
			if err != nil {
				t.Fatal(err)
			}
			result, _, err := call(DashboardRequest{Dashboard: dashboard})
			if err != nil {
				t.Fatalf("%s: %v", tool, err)
			}
			if strings.Count(sent, "window_aggregate") != 1 {
				t.Errorf("%s: want only the bar panel windowed, sent %s", tool, sent)
			}
			var reply struct {
				ChangeNote string `json:"change_note"`
			}
			if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &reply); err != nil {
				t.Fatalf("%s: reply is not JSON: %v", tool, err)
			}
			if (reply.ChangeNote == "") != (wantNote == "") || !strings.Contains(reply.ChangeNote, wantNote) {
				t.Errorf("%s: change_note = %q, want %q", tool, reply.ChangeNote, wantNote)
			}
		}
	}
}
