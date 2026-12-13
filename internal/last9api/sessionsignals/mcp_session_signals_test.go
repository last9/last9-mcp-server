package sessionsignals

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
)

func TestSendPostsExactContract(t *testing.T) {
	var got Input
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v4/organizations/acme/mcp_session_signals" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request body: %v", err)
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"accepted":1}`))
	}))
	defer srv.Close()
	c := last9api.NewClient(srv.Client(), models.Config{APIBaseURL: srv.URL + "/v4/organizations/acme", OrgSlug: "acme", TokenManager: &auth.TokenManager{AccessToken: "token", ExpiresAt: time.Now().Add(time.Hour)}})
	in := Input{SchemaVersion: SchemaVersion, ClientName: "client", ClientVersion: "1", ServerVersion: "2", Signals: []Signal{{Signal: "deadline_exceeded", ToolName: "get_logs", Outcome: "deadline", ErrorClass: "deadline", Count: 1}}}
	out, err := Send(context.Background(), c, in)
	if err != nil {
		t.Fatal(err)
	}
	if out.Accepted != 1 || got.SchemaVersion != SchemaVersion || len(got.Signals) != 1 {
		t.Fatalf("response/body = %+v / %+v", out, got)
	}
}
