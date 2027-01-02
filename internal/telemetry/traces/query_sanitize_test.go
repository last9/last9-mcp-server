package traces

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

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

func TestSanitizeTraceJSONQueryRejectsEventGroupby(t *testing.T) {
	stages := []map[string]interface{}{
		{
			"type": "aggregate",
			"aggregates": []interface{}{
				map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "count"},
			},
			"groupby": map[string]interface{}{"events['exception.type']": "exception_type"},
		},
	}

	err := SanitizeTraceJSONQuery(stages)
	if err == nil {
		t.Fatal("expected event groupby to be rejected")
	}
	for _, want := range []string{"event fields cannot be aggregate groupby keys", "get_exceptions"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not contain %q", err, want)
		}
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

func TestSanitizeTraceJSONQuery_ValidatesQuantileExactArguments(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []interface{}
		wantPath string
	}{
		{"valid", []interface{}{0.99, "Duration"}, ""},
		{"field only", []interface{}{"Duration"}, "tracejson_query[0].function.$quantile_exact"},
		{"swapped", []interface{}{"Duration", 0.99}, "tracejson_query[0].function.$quantile_exact[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := SanitizeTraceJSONQuery([]map[string]interface{}{{
				"type": "window_aggregate", "function": map[string]interface{}{"$quantile_exact": tc.args},
				"as": "p99", "window": []interface{}{"5", "minutes"},
			}})
			if tc.wantPath == "" {
				if err != nil {
					t.Fatalf("valid $quantile_exact rejected: %v", err)
				}
				return
			}
			var pipelineErr *tracePipelineError
			if err == nil || !errors.As(err, &pipelineErr) || pipelineErr.Path() != tc.wantPath || !strings.Contains(err.Error(), "$quantile_exact at tracejson_query[0].function.$quantile_exact must be exactly [level, field]") {
				t.Fatalf("expected actionable $quantile_exact error at %s, got: %v", tc.wantPath, err)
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

	t.Run("event $notnull rejects extra operands", func(t *testing.T) {
		pipeline := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{
				"$notnull": []interface{}{"events['exception.type']", "extra"},
			}},
		}
		err := SanitizeTraceJSONQuery(pipeline)
		if err == nil || !strings.Contains(err.Error(), "$notnull requires exactly one string field") {
			t.Fatalf("SanitizeTraceJSONQuery() error = %v, want event arity error", err)
		}
	})

	t.Run("$notnull rejects a non-string operand", func(t *testing.T) {
		pipeline := []map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{
				"$notnull": []interface{}{true},
			}},
		}
		err := SanitizeTraceJSONQuery(pipeline)
		if err == nil || !strings.Contains(err.Error(), "$notnull requires exactly one string field") {
			t.Fatalf("SanitizeTraceJSONQuery() error = %v, want operand type error", err)
		}
	})

	for _, tc := range []struct {
		name     string
		operator string
		args     []interface{}
	}{
		{name: "$notnull", operator: "$notnull", args: []interface{}{` `}},
		{name: "$exists", operator: "$exists", args: []interface{}{``, true}},
	} {
		t.Run(tc.name+" rejects an empty field", func(t *testing.T) {
			pipeline := []map[string]interface{}{
				{"type": "filter", "query": map[string]interface{}{tc.operator: tc.args}},
			}
			err := SanitizeTraceJSONQuery(pipeline)
			if err == nil || !strings.Contains(err.Error(), "requires a non-empty string field") {
				t.Fatalf("SanitizeTraceJSONQuery() error = %v, want empty-field error", err)
			}
		})
	}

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

func TestSanitizeTraceJSONQuery_GroupByNormalization(t *testing.T) {
	t.Run("unwraps outer-quoted and raw ClickHouse map keys in aggregate groupby", func(t *testing.T) {
		stages := []map[string]interface{}{
			{
				"type": "aggregate",
				"aggregates": []interface{}{
					map[string]interface{}{
						"function": map[string]interface{}{"$count": []interface{}{}},
						"as":       "count",
					},
					map[string]interface{}{
						"function": map[string]interface{}{"$quantile": []interface{}{0.95, `"attributes['latency_ms']"`}},
						"as":       "p95",
					},
				},
				"groupby": map[string]interface{}{
					`"attributes['logs.result_format']"`:        "format",
					`'attributes['http.status_code']'`:          "status",
					"`resources['deployment.environment']`":     "env",
					"ResourceAttributes['k8s.deployment.name']": "dep",
					"SpanAttributes['mcp.tool.name']":           "tool",
					"attributes.server.address":                 "dest",
					"service.name":                              "service",
				},
			},
		}

		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("SanitizeTraceJSONQuery returned error: %v", err)
		}

		wantGroupBy := map[string]interface{}{
			"attributes['logs.result_format']":    "format",
			"attributes['http.status_code']":      "status",
			"resources['deployment.environment']": "env",
			"resources['k8s.deployment.name']":    "dep",
			"attributes['mcp.tool.name']":         "tool",
			"attributes['server.address']":        "dest",
			"ServiceName":                         "service",
		}
		if got := stages[0]["groupby"]; !reflect.DeepEqual(got, wantGroupBy) {
			t.Fatalf("groupby mismatch:\n got: %#v\nwant: %#v", got, wantGroupBy)
		}

		aggregates := stages[0]["aggregates"].([]interface{})
		qFn := aggregates[1].(map[string]interface{})["function"].(map[string]interface{})
		if got := qFn["$quantile"].([]interface{})[1]; got != "attributes['latency_ms']" {
			t.Fatalf("quantile field not unwrapped: got %#v", got)
		}
	})

	t.Run("normalizes outer-quoted keys in window_aggregate groupby and function", func(t *testing.T) {
		stages := []map[string]interface{}{
			{
				"type":     "window_aggregate",
				"function": map[string]interface{}{"$avg": []interface{}{"SpanAttributes['db.duration_ms']"}},
				"as":       "avg_ms",
				"window":   []interface{}{"60", "minutes"},
				"groupby": map[string]interface{}{
					`"resources['service.version']"`: "ver",
				},
			},
		}

		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("SanitizeTraceJSONQuery returned error: %v", err)
		}

		wantGroupBy := map[string]interface{}{"resources['service.version']": "ver"}
		if got := stages[0]["groupby"]; !reflect.DeepEqual(got, wantGroupBy) {
			t.Fatalf("window_aggregate groupby mismatch:\n got: %#v\nwant: %#v", got, wantGroupBy)
		}
		avgArgs := stages[0]["function"].(map[string]interface{})["$avg"].([]interface{})
		if got := avgArgs[0]; got != "attributes['db.duration_ms']" {
			t.Fatalf("window_aggregate function arg not normalized: got %#v", got)
		}
	})

	t.Run("rejects invalid groupby shapes, syntax, events, and collisions", func(t *testing.T) {
		tests := []struct {
			name        string
			stage       map[string]interface{}
			errContains string
		}{
			{
				name: "non-object groupby on aggregate",
				stage: map[string]interface{}{
					"type":       "aggregate",
					"aggregates": []interface{}{map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "c"}},
					"groupby":    []interface{}{"ServiceName"},
				},
				errContains: "must be an object",
			},
			{
				name: "event groupby on window_aggregate",
				stage: map[string]interface{}{
					"type":     "window_aggregate",
					"function": map[string]interface{}{"$count": []interface{}{}},
					"as":       "c",
					"window":   []interface{}{"5", "minutes"},
					"groupby":  map[string]interface{}{`"events['exception.type']"`: "exc"},
				},
				errContains: "event fields cannot be aggregate groupby keys",
			},
			{
				name: "double-quoted bracket syntax inside outer quotes",
				stage: map[string]interface{}{
					"type":       "aggregate",
					"aggregates": []interface{}{map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "c"}},
					"groupby":    map[string]interface{}{`"attributes["http.status_code"]"`: "status"},
				},
				errContains: "single quotes",
			},
			{
				name: "groupby collision after normalization",
				stage: map[string]interface{}{
					"type":       "aggregate",
					"aggregates": []interface{}{map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "c"}},
					"groupby": map[string]interface{}{
						"attributes['bash_argv0']":   "cmd1",
						`"attributes['bash_argv0']"`: "cmd2",
					},
				},
				errContains: "groupby collision",
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				err := SanitizeTraceJSONQuery([]map[string]interface{}{tt.stage})
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tt.errContains)
				}
				if !strings.Contains(err.Error(), tt.errContains) {
					t.Errorf("error %q does not contain %q", err, tt.errContains)
				}
			})
		}
	})

	t.Run("classifies normalized groupby string fields and normalizes over_time operands", func(t *testing.T) {
		for _, rawField := range []string{`"ServiceName"`, "service.name"} {
			stages := []map[string]interface{}{
				{
					"type": "aggregate",
					"aggregates": []interface{}{
						map[string]interface{}{"function": map[string]interface{}{"$sum": []interface{}{"svc"}}, "as": "total"},
					},
					"groupby": map[string]interface{}{rawField: "svc"},
				},
			}
			err := SanitizeTraceJSONQuery(stages)
			if err == nil || !strings.Contains(err.Error(), "string-backed output") {
				t.Fatalf("rawField=%q: expected string-backed output error, got %v", rawField, err)
			}
		}

		windowStages := []map[string]interface{}{
			{
				"type":     "window_aggregate",
				"function": map[string]interface{}{"$avg_over_time": []interface{}{"SpanAttributes['db.duration_ms']"}},
				"as":       "avg_ms",
				"window":   []interface{}{"60", "minutes"},
			},
		}
		if err := SanitizeTraceJSONQuery(windowStages); err != nil {
			t.Fatalf("SanitizeTraceJSONQuery returned error: %v", err)
		}
		avgArgs := windowStages[0]["function"].(map[string]interface{})["$avg_over_time"].([]interface{})
		if avgArgs[0] != "attributes['db.duration_ms']" {
			t.Fatalf("window_aggregate $avg_over_time arg not normalized: got %#v", avgArgs[0])
		}
	})
}

func TestSanitizeTraceExpandsInAndNin(t *testing.T) {
	const (
		upperTraceA = "0123456789ABCDEF0123456789ABCDEF"
		upperTraceB = "FEDCBA9876543210FEDCBA9876543210"
	)

	t.Run("multi-value $in expands to $or of $eq and normalizes OTel IDs", func(t *testing.T) {
		stages := []map[string]interface{}{{
			"type": "filter",
			"query": map[string]interface{}{
				"$in": []interface{}{"TraceId", []interface{}{upperTraceA, upperTraceB}},
			},
		}}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		query := stages[0]["query"].(map[string]interface{})
		branches, ok := query["$or"].([]interface{})
		if !ok || len(branches) != 2 {
			t.Fatalf("expected 2-branch $or, got %#v", query)
		}
		for i, wantID := range []string{strings.ToLower(upperTraceA), strings.ToLower(upperTraceB)} {
			eq := branches[i].(map[string]interface{})["$eq"].([]interface{})
			if eq[0] != "TraceId" || eq[1] != wantID {
				t.Fatalf("branch %d = %#v, want [TraceId %s]", i, eq, wantID)
			}
		}
	})

	t.Run("multi-value $nin coerces scalars and preserves sibling conditions", func(t *testing.T) {
		stages := []map[string]interface{}{{
			"type": "filter",
			"query": map[string]interface{}{
				"$nin": []interface{}{"attributes['http.status_code']", []interface{}{404, 400}},
				"$eq":  []interface{}{"ServiceName", "api"},
			},
		}}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		andList, ok := stages[0]["query"].(map[string]interface{})["$and"].([]interface{})
		if !ok || len(andList) != 2 {
			t.Fatalf("expected 2 entries in $and preserving sibling, got %#v", stages[0]["query"])
		}
	})

	t.Run("SanitizeTraceFilterConditions expands $nin and single-value $in and catches invalid field syntax", func(t *testing.T) {
		got, err := SanitizeTraceFilterConditions([]map[string]interface{}{
			{"$nin": []interface{}{"SpanKind", []interface{}{"SPAN_KIND_INTERNAL", "SPAN_KIND_CLIENT"}}},
			{"$in": []interface{}{"ServiceName", []interface{}{"api"}}},
		}, "filters")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 3 {
			t.Fatalf("expected 3 flattened conditions ($nin->2 $neq + $in->1 $eq), got %#v", got)
		}

		err = SanitizeTraceJSONQuery([]map[string]interface{}{{
			"type":  "filter",
			"query": map[string]interface{}{"$in": []interface{}{`attributes["bad"]`, []interface{}{"x", "y"}}},
		}})
		if err == nil || !strings.Contains(err.Error(), "single quotes") {
			t.Fatalf("expected single-quotes syntax error after expansion, got %v", err)
		}
	})

	// A lone $in/$nin is rewritten in place. Go may or may not visit a key
	// inserted mid-range; a presized map (as decoders may build) makes that
	// visible, so repeat enough times for a revisit to surface.
	t.Run("SanitizeTraceFilterConditions expands a lone $in or $nin deterministically", func(t *testing.T) {
		for i := 0; i < 500; i++ {
			for _, op := range []struct {
				name   string
				values []interface{}
			}{
				{"$in", []interface{}{"GET"}},
				{"$nin", []interface{}{"GET"}},
				{"$nin", []interface{}{"GET", "POST"}},
			} {
				condition := make(map[string]interface{}, 64)
				condition[op.name] = []interface{}{"attributes['http.method']", op.values}
				if _, err := SanitizeTraceFilterConditions([]map[string]interface{}{condition}, "filters"); err != nil {
					t.Fatalf("iteration %d: unexpected error for %s %v: %v", i, op.name, op.values, err)
				}
			}
		}
	})

	t.Run("SanitizeTraceFilterConditions rejects multi-value $in with filters-array guidance", func(t *testing.T) {
		for _, condition := range []map[string]interface{}{
			{"$in": []interface{}{"ServiceName", []interface{}{"api", "web"}}},
			{"$and": []interface{}{
				map[string]interface{}{"$in": []interface{}{"ServiceName", []interface{}{"api", "web"}}},
			}},
		} {
			_, err := SanitizeTraceFilterConditions([]map[string]interface{}{condition}, "filters")
			if err == nil {
				t.Fatalf("expected error for %#v", condition)
			}
			msg := err.Error()
			if !strings.Contains(msg, "$in") || !strings.Contains(msg, "exactly one value") || strings.Contains(msg, `"$or" logical operator`) {
				t.Fatalf("expected $in single-value guidance for %#v, got %v", condition, err)
			}
		}
	})

	t.Run("rejects empty, over-50, non-array, and non-scalar $in values", func(t *testing.T) {
		many := make([]interface{}, 51)
		for i := range many {
			many[i] = "x"
		}
		for _, query := range []map[string]interface{}{
			{"$in": []interface{}{"ServiceName", []interface{}{}}},
			{"$in": []interface{}{"ServiceName", many}},
			{"$in": []interface{}{"ServiceName", "api"}},
			{"$nin": []interface{}{"ServiceName", []interface{}{map[string]interface{}{"k": "v"}}}},
			{"$in": []interface{}{"ServiceName", []interface{}{nil}}},
		} {
			err := SanitizeTraceJSONQuery([]map[string]interface{}{{"type": "filter", "query": query}})
			if err == nil || !strings.Contains(err.Error(), "1 to 50 scalar values") {
				t.Fatalf("expected 1 to 50 scalar values error for %#v, got %v", query, err)
			}
		}
	})
}

func TestSanitizeTraceJSONQuery_ENG3599RealFailingSpans(t *testing.T) {
	t.Run("normalizes filter operator casing typos in pipeline", func(t *testing.T) {
		cases := []struct {
			name    string
			inputOp string
			wantOp  string
			args    []interface{}
		}{
			{"$notContains", "$notContains", "$notcontains", []interface{}{"SpanName", "health"}},
			{"$iContains", "$iContains", "$icontains", []interface{}{"SpanName", "checkout"}},
			{"$containswords", "$containswords", "$containsWords", []interface{}{"StatusMessage", "timeout"}},
			{"$iNotContains", "$iNotContains", "$inotcontains", []interface{}{"StatusMessage", "ok"}},
			{"$iRegex", "$iRegex", "$iregex", []interface{}{"SpanName", "^/api/.*"}},
			{"$notRegex", "$notRegex", "$notregex", []interface{}{"SpanName", "^/health"}},
			{"$iNotRegex", "$iNotRegex", "$inotregex", []interface{}{"SpanName", "^/metrics"}},
			{"$EQ", "$EQ", "$eq", []interface{}{"ServiceName", "api"}},
			{"$notNull", "$notNull", "$neq", []interface{}{"attributes['db.statement']"}},
			{"$EXISTS", "$EXISTS", "$neq", []interface{}{"attributes['user.id']"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				stages := []map[string]interface{}{
					{"type": "filter", "query": map[string]interface{}{tc.inputOp: tc.args}},
				}
				if err := SanitizeTraceJSONQuery(stages); err != nil {
					t.Fatalf("SanitizeTraceJSONQuery error = %v", err)
				}
				andList := stages[0]["query"].(map[string]interface{})["$and"].([]interface{})
				cond := andList[0].(map[string]interface{})
				if _, ok := cond[tc.wantOp]; !ok {
					t.Fatalf("expected canonical operator %q, got %#v", tc.wantOp, cond)
				}
			})
		}
	})

	t.Run("normalizes logical and $in/$nin casing in pipeline and filter conditions", func(t *testing.T) {
		stages := []map[string]interface{}{
			{
				"type": "filter",
				"query": map[string]interface{}{
					"$AND": []interface{}{
						map[string]interface{}{"$IN": []interface{}{"ServiceName", []interface{}{"api", "web"}}},
						map[string]interface{}{"$OR": []interface{}{
							map[string]interface{}{"$notContains": []interface{}{"SpanName", "health"}},
							map[string]interface{}{"$NOT": []interface{}{map[string]interface{}{"$EQ": []interface{}{"StatusCode", "STATUS_CODE_OK"}}}},
						}},
					},
				},
			},
		}
		if err := SanitizeTraceJSONQuery(stages); err != nil {
			t.Fatalf("SanitizeTraceJSONQuery error = %v", err)
		}
		andList := stages[0]["query"].(map[string]interface{})["$and"].([]interface{})
		if len(andList) != 2 {
			t.Fatalf("expected 2 $and conditions, got %#v", andList)
		}
		if _, ok := andList[0].(map[string]interface{})["$or"]; !ok {
			t.Fatalf("expected $IN to expand to $or, got %#v", andList[0])
		}

		conds, err := SanitizeTraceFilterConditions([]map[string]interface{}{
			{"$notContains": []interface{}{"SpanName", "health"}},
			{"$EXISTS": []interface{}{"attributes['db.system']"}},
		}, "filters")
		if err != nil {
			t.Fatalf("SanitizeTraceFilterConditions error = %v", err)
		}
		if _, ok := conds[0]["$notcontains"]; !ok {
			t.Fatalf("expected $notcontains, got %#v", conds[0])
		}
		if _, ok := conds[1]["$neq"]; !ok {
			t.Fatalf("expected $neq from $EXISTS, got %#v", conds[1])
		}
	})

	t.Run("rejects colliding case-variant operators", func(t *testing.T) {
		err := SanitizeTraceJSONQuery([]map[string]interface{}{
			{"type": "filter", "query": map[string]interface{}{
				"$notContains": []interface{}{"SpanName", "a"},
				"$notcontains": []interface{}{"SpanName", "b"},
			}},
		})
		if err == nil || !strings.Contains(err.Error(), "conflicting filter operators") {
			t.Fatalf("expected conflicting filter operators error, got %v", err)
		}
	})

	t.Run("rejects empty logical operators locally", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			query    map[string]interface{}
			wantPath string
		}{
			{"empty $and", map[string]interface{}{"$and": []interface{}{}}, "tracejson_query[0].query.$and"},
			{"empty $or", map[string]interface{}{"$or": []interface{}{}}, "tracejson_query[0].query.$or"},
			{"empty $not array", map[string]interface{}{"$not": []interface{}{}}, "tracejson_query[0].query.$not"},
			{"empty $not map", map[string]interface{}{"$not": map[string]interface{}{}}, "tracejson_query[0].query.$not"},
			{"nested empty $or", map[string]interface{}{"$and": []interface{}{
				map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}},
				map[string]interface{}{"$or": []interface{}{}},
			}}, "tracejson_query[0].query.$and[1].$or"},
			{"non-array $and", map[string]interface{}{"$and": map[string]interface{}{"$eq": []interface{}{"ServiceName", "api"}}}, "tracejson_query[0].query.$and"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := SanitizeTraceJSONQuery([]map[string]interface{}{{"type": "filter", "query": tc.query}})
				if err == nil {
					t.Fatalf("expected error for %s, got nil", tc.name)
				}
				var pipeErr *tracePipelineError
				if !errors.As(err, &pipeErr) {
					t.Fatalf("expected tracePipelineError, got %T: %v", err, err)
				}
				if pipeErr.Path() != tc.wantPath {
					t.Fatalf("path = %q, want %q (err=%v)", pipeErr.Path(), tc.wantPath, err)
				}
			})
		}
	})

	t.Run("rejects invalid regexes including real span pattern and mistyped $iRegex", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			stage    map[string]interface{}
			wantPath string
		}{
			{
				name:     "unclosed paren in regexp parse",
				stage:    map[string]interface{}{"type": "parse", "parser": "regexp", "pattern": `VALUES ('(?P<o>[0-9a-f-]{36})'`},
				wantPath: "tracejson_query[0].pattern",
			},
			{
				name:     "unclosed paren in mistyped $iRegex",
				stage:    map[string]interface{}{"type": "filter", "query": map[string]interface{}{"$iRegex": []interface{}{"SpanName", `VALUES ('(?P<o>[0-9a-f-]{36})'`}}},
				wantPath: "tracejson_query[0].query.$iregex[1]",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := SanitizeTraceJSONQuery([]map[string]interface{}{tc.stage})
				if err == nil || !strings.Contains(err.Error(), tc.wantPath) {
					t.Fatalf("expected error containing %q, got %v", tc.wantPath, err)
				}
			})
		}
	})

	t.Run("regexp parse labels alignment with backend", func(t *testing.T) {
		redundant := []map[string]interface{}{
			{"type": "parse", "parser": "regexp", "pattern": `(?P<acct>\w+) pid=(\d+)`, "labels": map[string]interface{}{"acct": "acct"}},
		}
		if err := SanitizeTraceJSONQuery(redundant); err != nil {
			t.Fatalf("unexpected error for redundant labels: %v", err)
		}
		if _, hasLabels := redundant[0]["labels"]; hasLabels {
			t.Fatalf("expected redundant labels to be stripped, got %#v", redundant[0]["labels"])
		}

		positional := []map[string]interface{}{
			{"type": "parse", "parser": "regexp", "pattern": `(?P<acct>\w+) pid=(\d+)`, "labels": map[string]interface{}{"$1": "pid"}},
		}
		if err := SanitizeTraceJSONQuery(positional); err != nil {
			t.Fatalf("unexpected error for $1 label: %v", err)
		}
		if positional[0]["labels"].(map[string]interface{})["$1"] != "pid" {
			t.Fatalf("expected $1 label preserved, got %#v", positional[0]["labels"])
		}

		for _, badLabels := range []map[string]interface{}{
			{"pid": "$1"},
			{"$0": "pid"},
			{"$acct": "acct"},
			{"": "acct"},
			{"": "acct", "$1": "pid"},
		} {
			err := SanitizeTraceJSONQuery([]map[string]interface{}{
				{"type": "parse", "parser": "regexp", "pattern": `(?P<acct>\w+) pid=(\d+)`, "labels": badLabels},
			})
			if err == nil || !strings.Contains(err.Error(), "omit labels") {
				t.Fatalf("expected rejection for %#v, got %v", badLabels, err)
			}
		}
	})
}
