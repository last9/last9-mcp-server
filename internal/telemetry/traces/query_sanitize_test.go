package traces

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestTraceGroupbyRequiresAggregate(t *testing.T) {
	query := []map[string]interface{}{{
		"type": "filter", "query": map[string]interface{}{"$and": []interface{}{}},
		"groupby": map[string]interface{}{"ServiceName": "service"},
	}}
	err := SanitizeTraceJSONQuery(query)
	want := `retry with tracejson_query: [{"query":{"$and":[]},"type":"filter"},{"aggregates":[{"as":"count","function":{"$count":[]}}],"groupby":{"ServiceName":"service"},"type":"aggregate"}]`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("expected exact aggregate retry %q, got %v", want, err)
	}
	var retry []map[string]interface{}
	retryJSON := strings.SplitN(err.Error(), "retry with tracejson_query: ", 2)[1]
	retryJSON = strings.SplitN(retryJSON, " (category=", 2)[0]
	retryJSON = strings.TrimSuffix(retryJSON, ")")
	if err := json.Unmarshal([]byte(retryJSON), &retry); err != nil {
		t.Fatalf("decode suggested retry: %v", err)
	}
	if err := SanitizeTraceJSONQuery(retry); err != nil {
		t.Fatalf("suggested retry must be valid: %v", err)
	}
}

func TestTraceGroupbyRetryPreservesPipeline(t *testing.T) {
	filter := func(field, value string) map[string]interface{} {
		return map[string]interface{}{"type": "filter", "query": map[string]interface{}{
			"$and": []interface{}{map[string]interface{}{"$eq": []interface{}{field, value}}},
		}}
	}
	withGroupby := func(stage map[string]interface{}) map[string]interface{} {
		stage["groupby"] = map[string]interface{}{"ServiceName": "service"}
		return stage
	}
	tests := []struct {
		name  string
		query []map[string]interface{}
		want  string
	}{
		{
			name: "first",
			query: []map[string]interface{}{
				withGroupby(filter("ServiceName", "checkout")),
				{"type": "select", "limit": float64(10)},
			},
			want: `[{"query":{"$and":[{"$eq":["ServiceName","checkout"]}]},"type":"filter"},{"aggregates":[{"as":"count","function":{"$count":[]}}],"groupby":{"ServiceName":"service"},"type":"aggregate"},{"limit":10,"type":"select"}]`,
		},
		{
			name: "middle",
			query: []map[string]interface{}{
				filter("ServiceName", "checkout"),
				withGroupby(filter("StatusCode", "STATUS_CODE_ERROR")),
				{"type": "select", "limit": float64(10)},
			},
			want: `[{"query":{"$and":[{"$eq":["ServiceName","checkout"]}]},"type":"filter"},{"query":{"$and":[{"$eq":["StatusCode","STATUS_CODE_ERROR"]}]},"type":"filter"},{"aggregates":[{"as":"count","function":{"$count":[]}}],"groupby":{"ServiceName":"service"},"type":"aggregate"},{"limit":10,"type":"select"}]`,
		},
		{
			name: "last",
			query: []map[string]interface{}{
				filter("ServiceName", "checkout"),
				filter("SpanKind", "SPAN_KIND_SERVER"),
				withGroupby(filter("StatusCode", "STATUS_CODE_ERROR")),
			},
			want: `[{"query":{"$and":[{"$eq":["ServiceName","checkout"]}]},"type":"filter"},{"query":{"$and":[{"$eq":["SpanKind","SPAN_KIND_SERVER"]}]},"type":"filter"},{"query":{"$and":[{"$eq":["StatusCode","STATUS_CODE_ERROR"]}]},"type":"filter"},{"aggregates":[{"as":"count","function":{"$count":[]}}],"groupby":{"ServiceName":"service"},"type":"aggregate"}]`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := SanitizeTraceJSONQuery(tt.query)
			if err == nil || !strings.Contains(err.Error(), "retry with tracejson_query: "+tt.want) {
				t.Fatalf("expected full-pipeline retry %s, got %v", tt.want, err)
			}
			var retry []map[string]interface{}
			if err := json.Unmarshal([]byte(tt.want), &retry); err != nil {
				t.Fatalf("decode suggested retry: %v", err)
			}
			if err := SanitizeTraceJSONQuery(retry); err != nil {
				t.Fatalf("suggested retry must be valid: %v", err)
			}
		})
	}
}

func TestSanitizeTraceJSONQuery_ValidPipelines(t *testing.T) {
	tests := []struct {
		name   string
		stages []map[string]interface{}
	}{
		{
			name: "simple filter",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{
					"$eq": []interface{}{"ServiceName", "api"},
				}},
			},
		},
		{
			name: "filter with $and",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{
					"$and": []interface{}{
						map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}},
						map[string]interface{}{"$eq": []interface{}{"StatusCode", "STATUS_CODE_ERROR"}},
					},
				}},
			},
		},
		{
			name: "filter then aggregate with count",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"StatusCode", "STATUS_CODE_ERROR"}}},
				{
					"type": "aggregate",
					"aggregates": []interface{}{
						map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "count"},
					},
					"groupby": map[string]interface{}{"ServiceName": "service"},
				},
			},
		},
		{
			name: "aggregate with multiple functions",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$neq": []interface{}{"Duration", ""}}},
				{
					"type": "aggregate",
					"aggregates": []interface{}{
						map[string]interface{}{"function": map[string]interface{}{"$avg": []interface{}{"Duration"}}, "as": "avg_duration"},
						map[string]interface{}{"function": map[string]interface{}{"$max": []interface{}{"Duration"}}, "as": "max_duration"},
						map[string]interface{}{"function": map[string]interface{}{"$quantile": []interface{}{0.95, "Duration"}}, "as": "p95"},
					},
					"groupby": map[string]interface{}{"ServiceName": "service"},
				},
			},
		},
		{
			name: "aggregate without groupby",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"StatusCode", "STATUS_CODE_ERROR"}}},
				{
					"type": "aggregate",
					"aggregates": []interface{}{
						map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "total"},
					},
				},
			},
		},
		{
			name: "window_aggregate",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$neq": []interface{}{"TraceId", ""}}},
				{
					"type":     "window_aggregate",
					"function": map[string]interface{}{"$count": []interface{}{}},
					"as":       "requests_per_min",
					"window":   []interface{}{"5", "minutes"},
				},
			},
		},
		{
			name: "window_aggregate with groupby",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$neq": []interface{}{"TraceId", ""}}},
				{
					"type":     "window_aggregate",
					"function": map[string]interface{}{"$count": []interface{}{}},
					"as":       "requests_per_min",
					"window":   []interface{}{"5", "minutes"},
					"groupby":  map[string]interface{}{"ServiceName": "service"},
				},
			},
		},
		{
			name: "filter after aggregate (HAVING-style)",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"StatusCode", "STATUS_CODE_ERROR"}}},
				{
					"type": "aggregate",
					"aggregates": []interface{}{
						map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "error_count"},
					},
					"groupby": map[string]interface{}{"ServiceName": "service"},
				},
				{"type": "filter", "query": map[string]interface{}{"$gt": []interface{}{"error_count", "10"}}},
			},
		},
		{
			name: "parse stage",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$neq": []interface{}{"TraceId", ""}}},
				{"type": "parse", "parser": "json", "labels": map[string]interface{}{"user_id": "uid"}},
			},
		},
		{
			name: "transform stage",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$neq": []interface{}{"TraceId", ""}}},
				{
					"type": "transform",
					"transforms": []interface{}{
						map[string]interface{}{
							"function": map[string]interface{}{"$split": []interface{}{"SpanName", "/", 1}},
							"as":       "endpoint",
						},
					},
				},
			},
		},
		{
			name: "where alias for filter",
			stages: []map[string]interface{}{
				{"type": "where", "query": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}},
			},
		},
		{
			name: "select stage",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$neq": []interface{}{"TraceId", ""}}},
				{"type": "select", "labels": map[string]interface{}{"ServiceName": "service", "Duration": "duration"}},
			},
		},
		{
			name: "all statistical aggregate functions",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$neq": []interface{}{"Duration", ""}}},
				{
					"type": "aggregate",
					"aggregates": []interface{}{
						map[string]interface{}{"function": map[string]interface{}{"$median": []interface{}{"Duration"}}, "as": "median"},
						map[string]interface{}{"function": map[string]interface{}{"$stddev": []interface{}{"Duration"}}, "as": "stddev"},
						map[string]interface{}{"function": map[string]interface{}{"$variance": []interface{}{"Duration"}}, "as": "variance"},
						map[string]interface{}{"function": map[string]interface{}{"$quantile_exact": []interface{}{0.99, "Duration"}}, "as": "p99_exact"},
						map[string]interface{}{"function": map[string]interface{}{"$apdex_score": []interface{}{0.5, "Duration"}}, "as": "apdex"},
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := SanitizeTraceJSONQuery(tt.stages); err != nil {
				t.Errorf("expected no error, got: %v", err)
			}
		})
	}
}

func TestSanitizeTraceJSONQuery_UnknownStageType(t *testing.T) {
	err := SanitizeTraceJSONQuery([]map[string]interface{}{
		{"type": "trace_filter"},
	})
	if err == nil {
		t.Fatal("expected unknown stage type to fail closed")
	}
	var pipeErr *tracePipelineError
	if !errors.As(err, &pipeErr) {
		t.Fatalf("want tracePipelineError, got %T %v", err, err)
	}
	if pipeErr.Category() != traceCategoryUnknownStageType {
		t.Fatalf("category=%s want %s err=%v", pipeErr.Category(), traceCategoryUnknownStageType, err)
	}
	if pipeErr.Path() != "tracejson_query[0]" {
		t.Fatalf("path=%q want tracejson_query[0]", pipeErr.Path())
	}
}

func TestSanitizeTraceJSONQuery_WindowAggregateWrongKeys(t *testing.T) {
	tests := []struct {
		name     string
		stage    map[string]interface{}
		category string
	}{
		{
			name: "aggregates+window_minutes",
			stage: map[string]interface{}{
				"type":           "window_aggregate",
				"aggregates":     []interface{}{map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "_count"}},
				"window_minutes": 5,
			},
			category: traceCategoryWindowAggregateShape,
		},
		{
			name: "unknown extra key",
			stage: map[string]interface{}{
				"type":     "window_aggregate",
				"function": map[string]interface{}{"$count": []interface{}{}},
				"as":       "rate",
				"window":   []interface{}{"5", "minutes"},
				"bogus":    true,
			},
			category: traceCategoryUnknownStageKey,
		},
		{
			name: "missing function as window",
			stage: map[string]interface{}{
				"type": "window_aggregate",
			},
			category: traceCategoryWindowAggregateShape,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := SanitizeTraceJSONQuery([]map[string]interface{}{tt.stage})
			if err == nil {
				t.Fatal("expected window_aggregate shape to fail closed")
			}
			var pipeErr *tracePipelineError
			if !errors.As(err, &pipeErr) {
				t.Fatalf("want tracePipelineError, got %T %v", err, err)
			}
			if pipeErr.Category() != tt.category {
				t.Fatalf("category=%s want %s err=%v", pipeErr.Category(), tt.category, err)
			}
			if pipeErr.Path() == "" {
				t.Fatal("expected JSON path on validation error")
			}
		})
	}
}

func TestSanitizeTraceJSONQuery_ValidatesQuantileArguments(t *testing.T) {
	aggregate := func(args []interface{}) []map[string]interface{} {
		return []map[string]interface{}{{
			"type": "aggregate",
			"aggregates": []interface{}{map[string]interface{}{
				"function": map[string]interface{}{"$quantile": args}, "as": "percentile",
			}},
		}}
	}
	windowAggregate := func(args []interface{}) []map[string]interface{} {
		return []map[string]interface{}{{
			"type": "window_aggregate", "function": map[string]interface{}{"$quantile": args},
			"as": "percentile", "window": []interface{}{"5", "minutes"},
		}}
	}

	for _, tc := range []struct {
		name     string
		pipeline []map[string]interface{}
		wantPath string
	}{
		{"aggregate valid", aggregate([]interface{}{0.95, "Duration"}), ""},
		{"aggregate swapped", aggregate([]interface{}{"Duration", 0.95}), "tracejson_query[0].aggregates[0].function.$quantile[0]"},
		{"aggregate out of range", aggregate([]interface{}{1.01, "Duration"}), "tracejson_query[0].aggregates[0].function.$quantile[0]"},
		{"aggregate wrong arity", aggregate([]interface{}{0.95}), "tracejson_query[0].aggregates[0].function.$quantile"},
		{"window valid", windowAggregate([]interface{}{0.95, "Duration"}), ""},
		{"window swapped", windowAggregate([]interface{}{"Duration", 0.95}), "tracejson_query[0].function.$quantile[0]"},
		{"window out of range", windowAggregate([]interface{}{-0.01, "Duration"}), "tracejson_query[0].function.$quantile[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := SanitizeTraceJSONQuery(tc.pipeline)
			if tc.wantPath == "" {
				if err != nil {
					t.Fatalf("valid quantile rejected: %v", err)
				}
				return
			}
			var pipelineErr *tracePipelineError
			if err == nil || !errors.As(err, &pipelineErr) || pipelineErr.Category() != traceCategoryInvalidField || pipelineErr.Path() != tc.wantPath || !strings.Contains(err.Error(), "must be exactly [level, field]") {
				t.Fatalf("expected actionable quantile error at %s, got: %v", tc.wantPath, err)
			}
		})
	}
}

func TestSanitizeTraceJSONQuery_WrongAggregateKeys(t *testing.T) {
	tests := []struct {
		name        string
		stages      []map[string]interface{}
		errContains string
	}{
		{
			name: "aggregations instead of aggregates",
			stages: []map[string]interface{}{
				{
					"type": "aggregate",
					"aggregations": []interface{}{
						map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "count"},
					},
				},
			},
			errContains: `"aggregations"`,
		},
		{
			name: "group_by instead of groupby",
			stages: []map[string]interface{}{
				{
					"type": "aggregate",
					"aggregates": []interface{}{
						map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "count"},
					},
					"group_by": []interface{}{"ServiceName"},
				},
			},
			errContains: `"group_by"`,
		},
		{
			name: "alias instead of as in aggregate entry",
			stages: []map[string]interface{}{
				{
					"type": "aggregate",
					"aggregates": []interface{}{
						map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "alias": "count"},
					},
				},
			},
			errContains: `"alias"`,
		},
		{
			name: "function as string instead of object",
			stages: []map[string]interface{}{
				{
					"type": "aggregate",
					"aggregates": []interface{}{
						map[string]interface{}{"function": "count", "as": "count"},
					},
				},
			},
			errContains: `"function" must be an object`,
		},
		{
			name: "all three wrong keys together",
			stages: []map[string]interface{}{
				{
					"type":         "aggregate",
					"aggregations": []interface{}{},
					"group_by":     []interface{}{"ServiceName"},
				},
			},
			errContains: `"aggregations"`,
		},
		{
			name: "wrong key in second stage",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{"$eq": []interface{}{"StatusCode", "STATUS_CODE_ERROR"}}},
				{
					"type": "aggregate",
					"aggregates": []interface{}{
						map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "alias": "n"},
					},
				},
			},
			errContains: `"alias"`,
		},
		{
			name: "aggregations at filter stage (wrong position)",
			stages: []map[string]interface{}{
				{"type": "filter", "aggregations": []interface{}{}, "query": map[string]interface{}{}},
			},
			errContains: `"aggregations"`,
		},
		{
			name: "group_by at filter stage",
			stages: []map[string]interface{}{
				{"type": "filter", "group_by": []interface{}{"ServiceName"}, "query": map[string]interface{}{}},
			},
			errContains: `"group_by"`,
		},
		{
			name: "string function in second aggregate entry",
			stages: []map[string]interface{}{
				{
					"type": "aggregate",
					"aggregates": []interface{}{
						map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "count"},
						map[string]interface{}{"function": "avg", "as": "avg_dur"},
					},
				},
			},
			errContains: `"function" must be an object`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := SanitizeTraceJSONQuery(tt.stages)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.errContains)
			}
			if !strings.Contains(err.Error(), tt.errContains) {
				t.Errorf("expected error to contain %q, got: %v", tt.errContains, err)
			}
		})
	}
}

func TestSanitizeTraceJSONQuery_ErrorMessages(t *testing.T) {
	t.Run("aggregations error includes correct key name and example", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "aggregate", "aggregations": []interface{}{}},
		}
		err := SanitizeTraceJSONQuery(stages)
		if err == nil {
			t.Fatal("expected error")
		}
		msg := err.Error()
		if !strings.Contains(msg, "aggregates") {
			t.Errorf("error should mention correct key 'aggregates', got: %v", msg)
		}
		if !strings.Contains(msg, "tracejson_query[0]") {
			t.Errorf("error should include stage index, got: %v", msg)
		}
	})

	t.Run("group_by error includes correct key name and example", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "aggregate", "group_by": []interface{}{}, "aggregates": []interface{}{}},
		}
		err := SanitizeTraceJSONQuery(stages)
		if err == nil {
			t.Fatal("expected error")
		}
		msg := err.Error()
		if !strings.Contains(msg, "groupby") {
			t.Errorf("error should mention correct key 'groupby', got: %v", msg)
		}
	})

	t.Run("string function error includes object example", func(t *testing.T) {
		stages := []map[string]interface{}{
			{
				"type": "aggregate",
				"aggregates": []interface{}{
					map[string]interface{}{"function": "count", "as": "n"},
				},
			},
		}
		err := SanitizeTraceJSONQuery(stages)
		if err == nil {
			t.Fatal("expected error")
		}
		msg := err.Error()
		if !strings.Contains(msg, "$count") {
			t.Errorf("error should show $count example, got: %v", msg)
		}
		if !strings.Contains(msg, "tracejson_query[0].aggregates[0]") {
			t.Errorf("error should include path to offending entry, got: %v", msg)
		}
	})

	t.Run("alias error includes correct key name", func(t *testing.T) {
		stages := []map[string]interface{}{
			{
				"type": "aggregate",
				"aggregates": []interface{}{
					map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "alias": "n"},
				},
			},
		}
		err := SanitizeTraceJSONQuery(stages)
		if err == nil {
			t.Fatal("expected error")
		}
		msg := err.Error()
		if !strings.Contains(msg, "as") {
			t.Errorf("error should mention correct key 'as', got: %v", msg)
		}
	})
}

func TestSanitizeTraceJSONQuery_InvalidFilterConditionKeys(t *testing.T) {
	tests := []struct {
		name        string
		stages      []map[string]interface{}
		errContains string
	}{
		{
			name: "bare service key in filter query",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{
					"service": "gateway-k8s-hydra",
				}},
			},
			errContains: `"service"`,
		},
		{
			name: "bare key mixed with $and",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{
					"$and": []interface{}{
						map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}},
					},
					"service": "gateway-k8s-hydra",
				}},
			},
			errContains: `"service"`,
		},
		{
			name: "bare key nested inside $and",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{
					"$and": []interface{}{
						map[string]interface{}{"service": "gateway-k8s-hydra"},
					},
				}},
			},
			errContains: `"service"`,
		},
		{
			name: "bare ServiceName key at top level",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{
					"ServiceName": "checkout",
				}},
			},
			errContains: `"ServiceName"`,
		},
		{
			name: "where alias also validates filter conditions",
			stages: []map[string]interface{}{
				{"type": "where", "query": map[string]interface{}{
					"service": "api",
				}},
			},
			errContains: `"service"`,
		},
		{
			name: "bare key nested inside $or",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{
					"$or": []interface{}{
						map[string]interface{}{"status": "error"},
					},
				}},
			},
			errContains: `"status"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := SanitizeTraceJSONQuery(tt.stages)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.errContains)
			}
			if !strings.Contains(err.Error(), tt.errContains) {
				t.Errorf("expected error to contain %q, got: %v", tt.errContains, err)
			}
		})
	}
}

func TestSanitizeTraceJSONQuery_ValidFilterOperators(t *testing.T) {
	tests := []struct {
		name   string
		stages []map[string]interface{}
	}{
		{
			name: "all comparison operators",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{
					"$and": []interface{}{
						map[string]interface{}{"$gt": []interface{}{"Duration", "1000"}},
						map[string]interface{}{"$lt": []interface{}{"Duration", "5000"}},
						map[string]interface{}{"$gte": []interface{}{"Duration", "500"}},
						map[string]interface{}{"$lte": []interface{}{"Duration", "9000"}},
						map[string]interface{}{"$neq": []interface{}{"StatusCode", "STATUS_CODE_OK"}},
					},
				}},
			},
		},
		{
			name: "string operators",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{
					"$or": []interface{}{
						map[string]interface{}{"$contains": []interface{}{"SpanName", "checkout"}},
						map[string]interface{}{"$icontains": []interface{}{"SpanName", "payment"}},
						map[string]interface{}{"$regex": []interface{}{"SpanName", "^/api/"}},
						map[string]interface{}{"$ieq": []interface{}{"ServiceName", "API"}},
					},
				}},
			},
		},
		{
			name: "$notnull operator rewritten to $neq",
			stages: []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{
					"$notnull": []interface{}{"TraceId"},
				}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := SanitizeTraceJSONQuery(tt.stages); err != nil {
				t.Errorf("expected no error, got: %v", err)
			}
		})
	}
}

func TestSanitizeTraceJSONQuery_InvalidFieldReferences(t *testing.T) {
	tests := []struct {
		name        string
		field       string
		errContains string
	}{
		{
			name:        "flat resource_ prefix",
			field:       "resource_k8s.cluster",
			errContains: `resources['k8s.cluster']`,
		},
		{
			name:        "resource_service.name should suggest ServiceName",
			field:       "resource_service.name",
			errContains: `"ServiceName"`,
		},
		{
			name:        "flat event_ prefix",
			field:       "event_exception.type",
			errContains: `events['exception.type']`,
		},
		{
			name:        "SpanAttributes dot notation",
			field:       "SpanAttributes.http.method",
			errContains: `attributes['http.method']`,
		},
		{
			name:        "ResourceAttributes dot notation",
			field:       "ResourceAttributes.k8s.cluster",
			errContains: `resources['k8s.cluster']`,
		},
		{
			name:        "double-quoted bracket syntax attributes",
			field:       `attributes["http.method"]`,
			errContains: `single quotes`,
		},
		{
			name:        "double-quoted bracket syntax events",
			field:       `events["exception.type"]`,
			errContains: `single quotes`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := SanitizeTraceJSONQuery([]map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{
					"$eq": []interface{}{tt.field, "value"},
				}},
			})
			if err == nil {
				t.Fatalf("expected error for field %q, got nil", tt.field)
			}
			if !strings.Contains(err.Error(), tt.errContains) {
				t.Errorf("expected error to contain %q, got: %v", tt.errContains, err)
			}
		})
	}
}

func TestSanitizeTraceJSONQuery_EdgeCases(t *testing.T) {
	t.Run("empty pipeline passes", func(t *testing.T) {
		if err := SanitizeTraceJSONQuery([]map[string]interface{}{}); err != nil {
			t.Errorf("expected no error for empty pipeline, got: %v", err)
		}
	})

	t.Run("aggregate with no aggregates key passes (upstream validates)", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "aggregate"},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Errorf("missing aggregates key should pass sanitizer (upstream validates), got: %v", err)
		}
	})

	t.Run("aggregate entry with non-slice aggregates passes", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "aggregate", "aggregates": "bad"},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Errorf("non-slice aggregates should pass sanitizer (upstream validates type), got: %v", err)
		}
	})

	t.Run("aggregate entry that is not a map passes", func(t *testing.T) {
		stages := []map[string]interface{}{
			{
				"type":       "aggregate",
				"aggregates": []interface{}{"not_a_map"},
			},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Errorf("non-map aggregate entry should pass sanitizer, got: %v", err)
		}
	})
}

func TestSanitizeTraceJSONQuery_WrapsTopLevelFilterInAnd(t *testing.T) {
	t.Run("bare single field operator is wrapped in $and", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{
				"$eq": []interface{}{"SpanKind", "SPAN_KIND_INTERNAL"},
			}},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("expected no error, got: %v", err)
		}
		want := map[string]interface{}{
			"$and": []interface{}{
				map[string]interface{}{"$eq": []interface{}{"SpanKind", "SPAN_KIND_INTERNAL"}},
			},
		}
		if got := stages[0]["query"]; !reflect.DeepEqual(got, want) {
			t.Errorf("query not wrapped in $and:\n got: %#v\nwant: %#v", got, want)
		}
	})

	t.Run("where stage is wrapped too", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "where", "query": map[string]interface{}{
				"$eq": []interface{}{"ServiceName", "checkout"},
			}},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("expected no error, got: %v", err)
		}
		query, ok := stages[0]["query"].(map[string]interface{})
		if !ok {
			t.Fatalf("query is not a map: %#v", stages[0]["query"])
		}
		if _, ok := query["$and"]; !ok {
			t.Errorf("expected $and wrapper, got: %#v", query)
		}
	})

	t.Run("multiple bare field operators are each wrapped in $and (sorted)", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{
				"$eq":  []interface{}{"ServiceName", "checkout"},
				"$neq": []interface{}{"StatusCode", "STATUS_CODE_OK"},
			}},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("expected no error, got: %v", err)
		}
		want := map[string]interface{}{
			"$and": []interface{}{
				map[string]interface{}{"$eq": []interface{}{"ServiceName", "checkout"}},
				map[string]interface{}{"$neq": []interface{}{"StatusCode", "STATUS_CODE_OK"}},
			},
		}
		if got := stages[0]["query"]; !reflect.DeepEqual(got, want) {
			t.Errorf("multiple conditions not wrapped deterministically:\n got: %#v\nwant: %#v", got, want)
		}
	})

	t.Run("already-wrapped $and is left unchanged", func(t *testing.T) {
		inner := []interface{}{
			map[string]interface{}{"$eq": []interface{}{"SpanKind", "SPAN_KIND_INTERNAL"}},
		}
		stages := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{"$and": inner}},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("expected no error, got: %v", err)
		}
		want := map[string]interface{}{"$and": inner}
		if got := stages[0]["query"]; !reflect.DeepEqual(got, want) {
			t.Errorf("already-wrapped query should be unchanged:\n got: %#v\nwant: %#v", got, want)
		}
	})

	t.Run("top-level $or is left unchanged", func(t *testing.T) {
		or := []interface{}{
			map[string]interface{}{"$eq": []interface{}{"SpanKind", "SPAN_KIND_CLIENT"}},
			map[string]interface{}{"$eq": []interface{}{"SpanKind", "SPAN_KIND_SERVER"}},
		}
		stages := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{"$or": or}},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("expected no error, got: %v", err)
		}
		query := stages[0]["query"].(map[string]interface{})
		if _, ok := query["$or"]; !ok {
			t.Errorf("top-level $or should be preserved, got: %#v", query)
		}
		if _, ok := query["$and"]; ok {
			t.Errorf("top-level $or should not be re-wrapped in $and, got: %#v", query)
		}
	})

	t.Run("empty query map is left unchanged", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{}},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("expected no error, got: %v", err)
		}
		if got := stages[0]["query"]; !reflect.DeepEqual(got, map[string]interface{}{}) {
			t.Errorf("empty query should be unchanged, got: %#v", got)
		}
	})
}

func TestSanitizeTraceJSONQuery_RewritesBrokenExistenceOperators(t *testing.T) {
	neq := func(field string) map[string]interface{} {
		return map[string]interface{}{"$neq": []interface{}{field, ""}}
	}

	t.Run("top-level $exists rewritten to $neq empty string", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{
				"$exists": []interface{}{"attributes['mcp.session.id']"},
			}},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		// Sanitizer wraps top-level conditions in $and; unwrap for the check.
		query := stages[0]["query"].(map[string]interface{})
		if _, hasExists := query["$exists"]; hasExists {
			t.Fatalf("$exists survived rewrite: %#v", query)
		}
		want := neq("attributes['mcp.session.id']")
		if got, hasNeq := query["$neq"]; hasNeq {
			if !reflect.DeepEqual(map[string]interface{}{"$neq": got}, want) {
				t.Fatalf("wrong rewrite: got %#v want %#v", query, want)
			}
		} else if and, ok := query["$and"].([]interface{}); !ok || !reflect.DeepEqual(and[0], want) {
			t.Fatalf("wrong rewrite: got %#v want %#v", query, want)
		}
	})

	t.Run("$exists nested in $and and $not rewritten", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{
				"$and": []interface{}{
					map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}},
					map[string]interface{}{"$exists": []interface{}{"attributes['user.id']"}},
					map[string]interface{}{"$not": []interface{}{
						map[string]interface{}{"$exists": []interface{}{"attributes['error']"}},
					}},
				},
			}},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		blob, _ := json.Marshal(stages)
		s := string(blob)
		if strings.Contains(s, "$exists") {
			t.Fatalf("$exists survived nested rewrite: %s", s)
		}
		for _, want := range []string{
			`{"$neq":["attributes['user.id']",""]}`,
			`{"$neq":["attributes['error']",""]}`,
		} {
			if !strings.Contains(s, want) {
				t.Fatalf("missing rewrite %s in: %s", want, s)
			}
		}
	})

	t.Run("$exists with no args is rejected with guidance", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{
				"$exists": []interface{}{},
			}},
		}
		err := SanitizeTraceJSONQuery(stages)
		if err == nil {
			t.Fatal("expected error for arg-less $exists")
		}
		if !strings.Contains(err.Error(), `{"$neq": [field, ""]}`) {
			t.Fatalf("error should teach the $neq idiom, got: %v", err)
		}
	})

	t.Run("$notnull rewritten to $neq empty string", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{
				"$notnull": []interface{}{"attributes['user.id']"},
			}},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		blob, _ := json.Marshal(stages)
		s := string(blob)
		if strings.Contains(s, "$notnull") {
			t.Fatalf("$notnull survived rewrite: %s", s)
		}
		if !strings.Contains(s, `{"$neq":["attributes['user.id']",""]}`) {
			t.Fatalf("missing $notnull rewrite in: %s", s)
		}
	})

	t.Run("$exists alongside sibling $neq folds into $and", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{
				"$exists": []interface{}{"attributes['user.id']"},
				"$neq":    []interface{}{"attributes['error.message']", ""},
			}},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		blob, _ := json.Marshal(stages)
		s := string(blob)
		if strings.Contains(s, "$exists") {
			t.Fatalf("$exists survived rewrite: %s", s)
		}
		for _, want := range []string{
			`{"$neq":["attributes['user.id']",""]}`,
			`{"$neq":["attributes['error.message']",""]}`,
		} {
			if !strings.Contains(s, want) {
				t.Fatalf("missing condition %s in: %s", want, s)
			}
		}
	})
}

func TestSanitizeTraceJSONQuery_RewritesLegacyDotNotationFields(t *testing.T) {
	t.Run("attributes.db.system rewritten to bracket syntax", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{
				"$eq": []interface{}{"attributes.db.system", "postgresql"},
			}},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		blob, _ := json.Marshal(stages)
		s := string(blob)
		if !strings.Contains(s, `attributes['db.system']`) {
			t.Fatalf("missing bracket rewrite in: %s", s)
		}
		if strings.Contains(s, "attributes.db.system") {
			t.Fatalf("legacy dot notation survived rewrite: %s", s)
		}
	})

	t.Run("resource.attributes.deployment.environment rewritten", func(t *testing.T) {
		stages := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{
				"$and": []interface{}{
					map[string]interface{}{"$eq": []interface{}{"attributes.net.peer.name", "db.example.com"}},
					map[string]interface{}{"$eq": []interface{}{"resource.attributes.deployment.environment", "prod"}},
				},
			}},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		blob, _ := json.Marshal(stages)
		s := string(blob)
		for _, want := range []string{
			`attributes['net.peer.name']`,
			`resources['deployment.environment']`,
		} {
			if !strings.Contains(s, want) {
				t.Fatalf("missing rewrite %q in: %s", want, s)
			}
		}
		for _, bad := range []string{
			"attributes.net.peer.name",
			"resource.attributes.deployment.environment",
		} {
			if strings.Contains(s, bad) {
				t.Fatalf("legacy dot notation %q survived rewrite: %s", bad, s)
			}
		}
	})

	t.Run("events, plural resources and bare resource prefixes rewritten", func(t *testing.T) {
		for _, tc := range []struct{ field, want string }{
			{"events.exception.type", `events['exception.type']`},
			{"resources.deployment.environment", `resources['deployment.environment']`},
			{"resource.deployment.environment", `resources['deployment.environment']`},
			{"resource.service.name", `ServiceName`},
		} {
			stages := []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{
					"$eq": []interface{}{tc.field, "x"},
				}},
			}
			if err := SanitizeTraceJSONQuery(stages); err != nil {
				t.Fatalf("%s: unexpected error: %v", tc.field, err)
			}
			blob, _ := json.Marshal(stages)
			s := string(blob)
			if !strings.Contains(s, tc.want) {
				t.Errorf("%s: expected %q in: %s", tc.field, tc.want, s)
			}
			if strings.Contains(s, `"`+tc.field+`"`) {
				t.Errorf("%s: legacy dot notation survived rewrite: %s", tc.field, s)
			}
		}
	})

	t.Run("singular event. prefix rewritten", func(t *testing.T) {
		if got := normalizeTraceFilterField("event.exception.type"); got != `events['exception.type']` {
			t.Errorf("normalizeTraceFilterField(event.exception.type) = %q, want events['exception.type']", got)
		}
	})

	t.Run("already-bracketed fields pass through untouched", func(t *testing.T) {
		for _, field := range []string{
			`attributes['db.system']`,
			`resources['deployment.environment']`,
			`events['exception.type']`,
			"ServiceName",
			"Duration",
		} {
			if got := normalizeTraceFilterField(field); got != field {
				t.Errorf("normalizeTraceFilterField(%q) = %q, want unchanged", field, got)
			}
		}
	})

	// A prefix with an empty remainder must never be rewritten: the empty key
	// misses enrichAttribute's length guards and falls through to the span
	// attribute branch, landing on the wrong map column.
	t.Run("prefix-only fields are not rewritten", func(t *testing.T) {
		for _, field := range []string{
			"events.", "event.", "resources.", "resource.", "resource.attributes.", "attributes.",
		} {
			if got := normalizeTraceFilterField(field); got != field {
				t.Errorf("normalizeTraceFilterField(%q) = %q, want unchanged", field, got)
			}
		}
	})
}
