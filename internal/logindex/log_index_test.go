package logindex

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

func TestResolveDashboardParam(t *testing.T) {
	tests := []struct {
		name, index, endpoint, response, want string
	}{
		{"physical index resolves by name", "physical_index:payments", "/logs_settings/physical_indexes", `{"properties":[{"id":"idx-123","name":"payments"}]}`, "physical:idx-123"},
		{"rehydration index resolves by block name", "rehydration_index:block-a", "/logs_settings/rehydration", `{"properties":[{"id":"rehyd-456","block_name":"block-a"}]}`, "rehydration:rehyd-456"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tt.endpoint || r.URL.Query().Get("region") != "us-east-1" {
					t.Errorf("request = %s", r.URL.String())
				}
				_, _ = w.Write([]byte(tt.response))
			}))
			t.Cleanup(server.Close)
			got, err := ResolveDashboardParam(context.Background(), server.Client(), testConfig(server.URL), tt.index)
			if err != nil || got != tt.want {
				t.Fatalf("ResolveDashboardParam() = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestResolveQueryParam(t *testing.T) {
	const uuidBlockName = "97c6330e-d62b-49de-9170-bccf7574683a"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"properties":[{"id":"id-for-uuid-block","block_name":"` + uuidBlockName + `"},{"id":"` + uuidBlockName + `","block_name":"different-block"}]}`))
	}))
	t.Cleanup(server.Close)
	got, err := ResolveQueryParam(context.Background(), server.Client(), testConfig(server.URL), "rehydration_index:"+uuidBlockName)
	if err != nil || got != "rehydration_index:"+uuidBlockName {
		t.Fatalf("ResolveQueryParam() = %q, %v", got, err)
	}
	if _, err := ResolveQueryParam(context.Background(), server.Client(), testConfig(server.URL), "rehydration_index:unknown"); err == nil {
		t.Fatal("ResolveQueryParam() expected an error")
	}
}

func TestResolveQueryParamReportsUnavailableSettings(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "settings unavailable", http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	_, err := ResolveQueryParam(context.Background(), server.Client(), testConfig(server.URL), "rehydration_index:index-id")
	if err == nil || !strings.Contains(err.Error(), "cannot resolve rehydration index") {
		t.Fatalf("ResolveQueryParam() error = %v", err)
	}
}

func testConfig(baseURL string) models.Config {
	return models.Config{APIBaseURL: baseURL, Region: "us-east-1", TokenManager: &auth.TokenManager{
		AccessToken: "test-token", ExpiresAt: time.Now().Add(time.Hour),
	}}
}
