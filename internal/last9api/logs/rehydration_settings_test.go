package logs

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func TestListRehydrationIndexesRequestAndResponse(t *testing.T) {
	var got url.URL
	c := testClient(t, `{"properties":[{"id":"rehyd-1","block_name":"archive-prod"}]}`, &got)
	indexes, err := ListRehydrationIndexes(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	want := []RehydrationIndex{{ID: "rehyd-1", BlockName: "archive-prod"}}
	if !slices.Equal(indexes, want) {
		t.Errorf("indexes = %#v, want %#v", indexes, want)
	}
	if got.Path != "/logs_settings/rehydration" || got.Query().Get("region") != "ap-south-1" {
		t.Errorf("request = %s", got.String())
	}
}

func TestListIndexSettingsRequireResponseBody(t *testing.T) {
	tests := []struct {
		name string
		list func(context.Context) error
	}{
		{
			name: "rehydration",
			list: func(ctx context.Context) error {
				var got url.URL
				_, err := ListRehydrationIndexes(ctx, testClient(t, "", &got))
				return err
			},
		},
		{
			name: "physical",
			list: func(ctx context.Context) error {
				var got url.URL
				_, err := ListPhysicalIndexes(ctx, testClient(t, "", &got))
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.list(context.Background())
			if err == nil || !strings.Contains(err.Error(), "empty response body") {
				t.Fatalf("error = %v, want empty response body", err)
			}
		})
	}
}
