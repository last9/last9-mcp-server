package logs

import (
	"context"
	"net/url"
	"slices"
	"testing"
)

func TestListPhysicalIndexesRequestAndResponse(t *testing.T) {
	var got url.URL
	c := testClient(t, `{"properties":[{"id":"idx-1","name":"payments"}]}`, &got)
	indexes, err := ListPhysicalIndexes(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if want := []PhysicalIndex{{ID: "idx-1", Name: "payments"}}; !slices.Equal(indexes, want) {
		t.Errorf("indexes = %+v, want %+v", indexes, want)
	}
	if got.Path != "/logs_settings/physical_indexes" || got.Query().Get("region") != "ap-south-1" {
		t.Errorf("request = %s", got.String())
	}
}
