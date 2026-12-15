package entities

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"last9-mcp/internal/utils"
)

func TestCreateEntity(t *testing.T) {
	tests := []struct {
		name, body string
		in         CreateEntityInput
	}{
		{"default data source", `{"name":"checkout alerts","entity_class":"alert-manager"}`,
			CreateEntityInput{Name: "checkout alerts", EntityClass: "alert-manager"}},
		{"explicit data source", `{"name":"checkout alerts","entity_class":"alert-manager","data_source_id":"ds-1"}`,
			CreateEntityInput{Name: "checkout alerts", EntityClass: "alert-manager", DataSourceID: "ds-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.EscapedPath() != "/entities" {
					t.Errorf("request = %s %s", r.Method, r.URL.EscapedPath())
				}
				if got, _ := io.ReadAll(r.Body); string(got) != tt.body {
					t.Errorf("body = %s", got)
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":"entity-9"}`))
			}))
			defer srv.Close()

			resp, err := CreateEntity(context.Background(), newTestClient(srv), tt.in)
			if err != nil {
				t.Fatal(err)
			}
			if resp.ID != "entity-9" {
				t.Fatalf("resp = %+v", resp)
			}
		})
	}
}

func TestCreateEntityError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"invalid name"}`, http.StatusBadRequest)
	}))
	defer srv.Close()

	_, err := CreateEntity(context.Background(), newTestClient(srv), CreateEntityInput{Name: "x", EntityClass: "alert-manager"})
	var apiErr *utils.UpstreamHTTPError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v, want UpstreamHTTPError 400", err)
	}
}
