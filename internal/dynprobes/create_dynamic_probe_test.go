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
)

func TestCreateDynamicProbe(t *testing.T) {
	var authHeader string
	var createdBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		createdBody = string(raw)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"probe-1","active":true}`))
	}))
	defer srv.Close()

	res, _, err := NewCreateDynamicProbeHandler(srv.Client(), models.Config{
		DynamicProbesURL: srv.URL, DynamicProbesToken: "secret-tok",
	})(context.Background(), nil, CreateDynamicProbeArgs{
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
