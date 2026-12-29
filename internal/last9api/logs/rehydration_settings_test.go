package logs

import (
	"context"
	"net/url"
	"strings"
	"testing"
)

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
