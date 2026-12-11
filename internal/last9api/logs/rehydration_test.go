package logs

import (
	"context"
	"net/url"
	"slices"
	"testing"
)

func TestListRehydrationIndexesRequestAndResponse(t *testing.T) {
	var got url.URL
	c := testClient(t, `{"properties":[{"id":"r-1","block_name":"archive_jan","status":"success"}]}`, &got)
	indexes, err := ListRehydrationIndexes(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if want := []RehydrationIndex{{ID: "r-1", BlockName: "archive_jan", Status: "success"}}; !slices.Equal(indexes, want) {
		t.Errorf("indexes = %+v, want %+v", indexes, want)
	}
	if got.Path != "/logs_settings/rehydration" || got.Query().Get("region") != "ap-south-1" {
		t.Errorf("request = %s", got.String())
	}
}
