package utils

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
)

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
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tt.endpoint {
					t.Fatalf("unexpected path %s", r.URL.Path)
				}
				if got := r.URL.Query().Get("region"); got != "us-east-1" {
					t.Fatalf("unexpected region %q", got)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tt.response))
			}))
			defer server.Close()

			cfg := models.Config{
				APIBaseURL: server.URL,
				Region:     "us-east-1",
				TokenManager: &auth.TokenManager{
					AccessToken: "test-token",
					ExpiresAt:   time.Now().Add(24 * time.Hour),
				},
			}

			got, err := ResolveLogIndexDashboardParam(context.Background(), server.Client(), cfg, tt.index)
			if err != nil {
				t.Fatalf("ResolveLogIndexDashboardParam() error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("ResolveLogIndexDashboardParam() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNormalizeLogIndexRejectsUnsupportedValues(t *testing.T) {
	if _, err := NormalizeLogIndex("physical:idx-123"); err == nil {
		t.Fatal("NormalizeLogIndex() expected an error for unsupported index format")
	}
}

func TestResolveLogIndexQueryParam(t *testing.T) {
	const uuidBlockName = "97c6330e-d62b-49de-9170-bccf7574683a"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/logs_settings/rehydration" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"properties":[` +
			`{"id":"id-for-uuid-block","block_name":"` + uuidBlockName + `"},` +
			`{"id":"` + uuidBlockName + `","block_name":"different-block"}` +
			`]}`))
	}))
	t.Cleanup(server.Close)
	cfg := models.Config{
		APIBaseURL: server.URL,
		Region:     "us-east-1",
		TokenManager: &auth.TokenManager{
			AccessToken: "test-token",
			ExpiresAt:   time.Now().Add(24 * time.Hour),
		},
	}

	got, err := ResolveLogIndexQueryParam(context.Background(), server.Client(), cfg, "rehydration_index:"+uuidBlockName)
	if err != nil {
		t.Fatalf("ResolveLogIndexQueryParam() error = %v", err)
	}
	if want := "rehydration_index:" + uuidBlockName; got != want {
		t.Fatalf("ResolveLogIndexQueryParam() = %q, want block-name match %q", got, want)
	}

	if _, err := ResolveLogIndexQueryParam(context.Background(), server.Client(), cfg, "rehydration_index:unknown"); err == nil {
		t.Fatal("ResolveLogIndexQueryParam() expected an error for an unknown index")
	}
}

func TestResolveLogIndexQueryParamReportsUnavailableSettings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "settings unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	cfg := models.Config{APIBaseURL: server.URL, TokenManager: &auth.TokenManager{
		AccessToken: "test-token",
		ExpiresAt:   time.Now().Add(24 * time.Hour),
	}}

	_, err := ResolveLogIndexQueryParam(context.Background(), server.Client(), cfg, "rehydration_index:index-id")
	if err == nil || !strings.Contains(err.Error(), "cannot resolve rehydration index") {
		t.Fatalf("ResolveLogIndexQueryParam() error = %v, want actionable resolution error", err)
	}
}
