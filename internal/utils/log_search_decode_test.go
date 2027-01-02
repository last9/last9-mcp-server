package utils

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// These tests reach decoder internals, so they live in package utils rather
// than in log_search_api_test.go (package utils_test).

func TestLogBucketCountUnmarshalRejectsMalformed(t *testing.T) {
	for _, raw := range []string{
		`[]`,
		`[100]`,
		`[100,"5",1]`,
		`["100","5"]`,
		`[01,"5"]`,
		`[100,05]`,
		`[100,1.]`,
		`[100,"NaN"]`,
		`[100,"Inf"]`,
		`[100,"-Inf"]`,
		`[100,"not-a-num"]`,
		`[100,true]`,
		`[100,"5"] trailing`,
	} {
		var b logBucketCount
		if err := json.Unmarshal([]byte(raw), &b); err == nil {
			t.Errorf("Unmarshal(%s) succeeded as %+v, want error", raw, b)
		}
	}
}

func TestDecodeLogSearchResponse_RejectsOversizedBody(t *testing.T) {
	old := maxLogSearchResponseBytes
	maxLogSearchResponseBytes = 128
	t.Cleanup(func() { maxLogSearchResponseBytes = old })

	body := `{"query_result":{"data":{"resultType":"streams","result":[]}},"padding":"` + strings.Repeat("a", 200) + `"}`
	_, err := DecodeLogSearchResponse(&http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(body)),
	})
	if err == nil || !strings.Contains(err.Error(), "exceeds 128 bytes") {
		t.Fatalf("err = %v, want exceeds 128 bytes error", err)
	}
}
