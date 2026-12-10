package utils

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
)

func testLogIndexConfig(baseURL string) models.Config {
	return models.Config{
		APIBaseURL: baseURL,
		Region:     "us-east-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(24 * time.Hour),
		},
	}
}

func TestResolveLogIndexDashboardParam(t *testing.T) {
	tests := []struct {
		name     string
		index    string
		endpoint string
		response string
		want     string
	}{
		{
			name:     "physical index resolves by name",
			index:    "physical_index:payments",
			endpoint: "/logs_settings/physical_indexes",
			response: `{"properties":[{"id":"idx-123","name":"payments"}]}`,
			want:     "physical:idx-123",
		},
		{
			name:     "rehydration index resolves by block name",
			index:    "rehydration_index:block-a",
			endpoint: "/logs_settings/rehydration",
			response: `{"properties":[{"id":"rehyd-456","block_name":"block-a"}]}`,
			want:     "rehydration:rehyd-456",
		},
		{
			name:     "rehydration index prefers active block when names repeat",
			index:    "rehydration_index:block-a",
			endpoint: "/logs_settings/rehydration",
			response: `{"properties":[{"id":"rehyd-old","block_name":"block-a","status":"expired"},{"id":"rehyd-live","block_name":"block-a","status":"success"}]}`,
			want:     "rehydration:rehyd-live",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tt.endpoint {
					t.Errorf("unexpected path %s", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusNotFound)
					return
				}
				if got := r.URL.Query().Get("region"); got != "us-east-1" {
					t.Errorf("unexpected region %q", got)
					http.Error(w, "unexpected region", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tt.response))
			}))
			defer server.Close()

			got, err := ResolveLogIndexDashboardParam(context.Background(), server.Client(), testLogIndexConfig(server.URL), tt.index)
			if err != nil {
				t.Fatalf("ResolveLogIndexDashboardParam() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("ResolveLogIndexDashboardParam() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveLogIndex(t *testing.T) {
	const (
		rehydUUID = "11111111-2222-3333-4444-555555555555"
		physUUID  = "22222222-3333-4444-5555-666666666666"
	)

	tests := []struct {
		name           string
		index          string
		endpoint       string
		statusCode     int
		response       string
		want           ResolvedLogIndex
		wantCalls      int32
		wantErrContain string
		wantSystemErr  bool
	}{
		{
			name:      "empty index makes no requests",
			index:     "   ",
			want:      ResolvedLogIndex{},
			wantCalls: 0,
		},
		{
			name:      "named physical index passes through without lookup",
			index:     "physical_index:payments",
			want:      ResolvedLogIndex{QueryParam: "physical_index:payments"},
			wantCalls: 0,
		},
		{
			name:      "named rehydration index passes through without lookup",
			index:     "rehydration_index:oct_rehyd",
			want:      ResolvedLogIndex{QueryParam: "rehydration_index:oct_rehyd"},
			wantCalls: 0,
		},
		{
			name:       "rehydration_index UUID resolves to block name",
			index:      "rehydration_index:" + rehydUUID,
			endpoint:   "/logs_settings/rehydration",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"success"}]}`,
			want:       ResolvedLogIndex{QueryParam: "rehydration_index:oct_rehyd", DashboardParam: "rehydration:" + rehydUUID},
			wantCalls:  1,
		},
		{
			name:       "rehydration_index uppercase UUID resolves case-insensitively",
			index:      "rehydration_index:" + strings.ToUpper(rehydUUID),
			endpoint:   "/logs_settings/rehydration",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"success"}]}`,
			want:       ResolvedLogIndex{QueryParam: "rehydration_index:oct_rehyd", DashboardParam: "rehydration:" + rehydUUID},
			wantCalls:  1,
		},
		{
			name:       "rehydration UI prefix with UUID resolves to block name",
			index:      "rehydration:" + rehydUUID,
			endpoint:   "/logs_settings/rehydration",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"success"}]}`,
			want:       ResolvedLogIndex{QueryParam: "rehydration_index:oct_rehyd", DashboardParam: "rehydration:" + rehydUUID},
			wantCalls:  1,
		},
		{
			name:       "rehydration UI prefix with block name resolves ID and block",
			index:      "rehydration:oct_rehyd",
			endpoint:   "/logs_settings/rehydration",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"expired"},{"id":"rehyd-active","block_name":"oct_rehyd","status":"success"}]}`,
			want:       ResolvedLogIndex{QueryParam: "rehydration_index:oct_rehyd", DashboardParam: "rehydration:rehyd-active"},
			wantCalls:  1,
		},
		{
			name:       "physical_index UUID resolves to physical name",
			index:      "physical_index:" + physUUID,
			endpoint:   "/logs_settings/physical_indexes",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"` + physUUID + `","name":"payments"}]}`,
			want:       ResolvedLogIndex{QueryParam: "physical_index:payments", DashboardParam: "physical:" + physUUID},
			wantCalls:  1,
		},
		{
			name:       "physical UI prefix resolves by id",
			index:      "physical:idx-123",
			endpoint:   "/logs_settings/physical_indexes",
			statusCode: http.StatusOK,
			response:   `{"properties":[{"id":"idx-123","name":"payments"}]}`,
			want:       ResolvedLogIndex{QueryParam: "physical_index:payments", DashboardParam: "physical:idx-123"},
			wantCalls:  1,
		},
		{
			name:           "expired rehydration block is rejected",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"expired"}]}`,
			wantCalls:      1,
			wantErrContain: "status: expired",
		},
		{
			name:           "pending rehydration block is rejected",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"pending"}]}`,
			wantCalls:      1,
			wantErrContain: "status: pending",
		},
		{
			name:           "in-progress rehydration block is rejected",
			index:          "rehydration:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"in-progress"}]}`,
			wantCalls:      1,
			wantErrContain: "status: in-progress",
		},
		{
			name:           "error rehydration block is rejected",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"error"}]}`,
			wantCalls:      1,
			wantErrContain: "status: error",
		},
		{
			name:           "deleted rehydration block is rejected",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[{"id":"` + rehydUUID + `","block_name":"oct_rehyd","status":"deleted"}]}`,
			wantCalls:      1,
			wantErrContain: "status: deleted",
		},
		{
			name:           "unknown UUID returns not found in region",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusOK,
			response:       `{"properties":[]}`,
			wantCalls:      1,
			wantErrContain: `not found in region "us-east-1"`,
		},
		{
			name:           "404 from logs settings maps to not found in region",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusNotFound,
			response:       `{"error":"rehydration logs settings not found"}`,
			wantCalls:      1,
			wantErrContain: `not found in region "us-east-1"`,
		},
		{
			name:           "500 from logs settings returns sanitized system error",
			index:          "rehydration_index:" + rehydUUID,
			endpoint:       "/logs_settings/rehydration",
			statusCode:     http.StatusInternalServerError,
			response:       `{"secret":"raw-upstream-token"}`,
			wantCalls:      1,
			wantErrContain: "logs settings failed with HTTP 500",
			wantSystemErr:  true,
		},
		{
			name:           "malformed bare value rejected before requests",
			index:          "nope",
			wantCalls:      0,
			wantErrContain: "index must use",
		},
		{
			name:           "empty rehydration_index suffix rejected before requests",
			index:          "rehydration_index: ",
			wantCalls:      0,
			wantErrContain: "rehydration block name",
		},
		{
			name:           "empty rehydration suffix rejected before requests",
			index:          "rehydration:",
			wantCalls:      0,
			wantErrContain: "rehydration index id",
		},
		{
			name:           "empty physical suffix rejected before requests",
			index:          "physical:",
			wantCalls:      0,
			wantErrContain: "physical index id",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tt.endpoint != "" && r.URL.Path != tt.endpoint {
					t.Errorf("unexpected path %s", r.URL.Path)
					http.Error(w, "unexpected path", http.StatusNotFound)
					return
				}
				if got := r.URL.Query().Get("region"); got != "us-east-1" {
					t.Errorf("unexpected region %q", got)
					http.Error(w, "unexpected region", http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.response))
			}))
			defer server.Close()

			got, err := ResolveLogIndex(context.Background(), server.Client(), testLogIndexConfig(server.URL), tt.index)
			if calls.Load() != tt.wantCalls {
				t.Fatalf("HTTP calls = %d, want %d", calls.Load(), tt.wantCalls)
			}
			if tt.wantErrContain != "" {
				if err == nil {
					t.Fatalf("ResolveLogIndex() expected error containing %q, got nil", tt.wantErrContain)
				}
				if !strings.Contains(err.Error(), tt.wantErrContain) {
					t.Fatalf("ResolveLogIndex() error = %q, want substring %q", err.Error(), tt.wantErrContain)
				}
				if tt.wantSystemErr && !IsSystemError(err) {
					t.Fatalf("ResolveLogIndex() expected SystemError, got %T", err)
				}
				if strings.Contains(err.Error(), "raw-upstream-token") {
					t.Fatalf("ResolveLogIndex() leaked upstream body: %q", err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveLogIndex() unexpected error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("ResolveLogIndex() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestNormalizeLogIndexRejectsUnsupportedValues(t *testing.T) {
	if _, err := NormalizeLogIndex("physical:idx-123"); err == nil {
		t.Fatal("NormalizeLogIndex() expected an error for unsupported index format")
	}
}
