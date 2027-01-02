package traces

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

type aggregateRuleCase struct {
	name   string
	fn     map[string]interface{}
	suffix string
	substr string
}

type fieldError struct{ path, substr string }

func fn1(op string, args ...interface{}) map[string]interface{} {
	return map[string]interface{}{op: append([]interface{}{}, args...)}
}

func aggStage(fn map[string]interface{}, as interface{}) map[string]interface{} {
	entry := map[string]interface{}{"function": fn}
	if as != nil {
		entry["as"] = as
	}
	return map[string]interface{}{"type": "aggregate", "aggregates": []interface{}{entry}}
}

func winStage(fn map[string]interface{}, as string) map[string]interface{} {
	return map[string]interface{}{
		"type": "window_aggregate", "function": fn, "as": as,
		"window": []interface{}{"5", "minutes"},
	}
}

func requireTraceInvalidField(t *testing.T, err error, want fieldError) {
	t.Helper()
	var perr *tracePipelineError
	if !errors.As(err, &perr) {
		t.Fatalf("expected *tracePipelineError, got %T (%v)", err, err)
	}
	if perr.Category() != traceCategoryInvalidField {
		t.Fatalf("category = %q (%v)", perr.Category(), err)
	}
	if perr.Path() != want.path {
		t.Fatalf("path = %q, want %q (%v)", perr.Path(), want.path, err)
	}
	if !strings.Contains(err.Error(), want.substr) {
		t.Fatalf("error %q does not contain %q", err.Error(), want.substr)
	}
}

const trF = "Duration"

func TestSanitizeTraceJSONQuery_AcceptsEveryAggregateFunction(t *testing.T) {
	fns := []map[string]interface{}{
		fn1("$count"), fn1("$count", "*"), fn1("$rate"),
		fn1("$sum", trF), fn1("$min", trF), fn1("$max", trF), fn1("$avg", trF),
		fn1("$median", trF), fn1("$stddev", trF), fn1("$stddev_pop", trF),
		fn1("$variance", trF), fn1("$variance_pop", trF),
		fn1("$uniq", "TraceId"), fn1("$uniq", "resources['k8s.pod.name']"),
		fn1("$avg", "attributes['http.response_time']"),
		fn1("$quantile", 0.99, trF), fn1("$quantile_exact", 0.99, trF),
		fn1("$apdex_score", 0.5, trF), fn1("$avg_over_time", trF),
	}
	for _, fn := range fns {
		for _, as := range []string{"v", "p99_latency", "_x1", "39b_1", "1x"} {
			if err := SanitizeTraceJSONQuery([]map[string]interface{}{aggStage(fn, as)}); err != nil {
				t.Errorf("aggregate %v as=%q: %v", fn, as, err)
			}
			if err := SanitizeTraceJSONQuery([]map[string]interface{}{winStage(fn, as)}); err != nil {
				t.Errorf("window %v as=%q: %v", fn, as, err)
			}
		}
	}
	if err := SanitizeTraceJSONQuery([]map[string]interface{}{aggStage(fn1("$count"), nil)}); err != nil {
		t.Errorf("missing as: %v", err)
	}
	stages := []map[string]interface{}{
		{"type": "transform", "transforms": []interface{}{map[string]interface{}{
			"function": map[string]interface{}{"$split": []interface{}{"SpanName", "/", 1}},
			"as":       []interface{}{"endpoint"},
		}}},
		aggStage(fn1("$uniq", "endpoint"), "n"),
	}
	if err := SanitizeTraceJSONQuery(stages); err != nil {
		t.Errorf("transform alias: %v", err)
	}
}

func TestSanitizeTraceJSONQuery_RejectsInvalidAggregateFunctions(t *testing.T) {
	const p = "tracejson_query[0].aggregates[0].function"
	cases := []aggregateRuleCase{
		{name: "p99", suffix: ".$p99", substr: "$quantile", fn: fn1("$p99", trF)},
		{name: "percentile", suffix: ".$percentile", substr: "$quantile", fn: fn1("$percentile", 99.0, trF)},
		{name: "count_distinct", suffix: ".$count_distinct", substr: "$uniq", fn: fn1("$count_distinct", trF, "SpanId")},
		{name: "foo", suffix: ".$foo", substr: "$apdex_score", fn: fn1("$foo")},

		{name: "two keys", suffix: "", substr: "exactly one key", fn: map[string]interface{}{"$count": []interface{}{}, "$avg": []interface{}{trF}}},
		{name: "empty", suffix: "", substr: "exactly one key", fn: map[string]interface{}{}},
		{name: "uniq none", suffix: ".$uniq", substr: `{"$uniq":["TraceId"]}`, fn: fn1("$uniq")},
		{name: "uniq two", suffix: ".$uniq", substr: `{"$uniq":["TraceId"]}`, fn: fn1("$uniq", trF, "TraceId")},
		{name: "avg two", suffix: ".$avg", substr: "wrong arguments", fn: fn1("$avg", trF, trF)},
		{name: "count string", suffix: ".$count", substr: "wrong arguments", fn: map[string]interface{}{"$count": "x"}},
		{name: "avg number", suffix: ".$avg[0]", substr: "wrong arguments", fn: fn1("$avg", 42.0)},
		{name: "qe one", suffix: ".$quantile_exact", substr: "[level, field]", fn: fn1("$quantile_exact", 0.99)},
		{name: "qe swapped", suffix: ".$quantile_exact[0]", substr: "[level, field]", fn: fn1("$quantile_exact", trF, 0.99)},
		{name: "qe range", suffix: ".$quantile_exact[0]", substr: "[level, field]", fn: fn1("$quantile_exact", 1.5, trF)},
		{name: "apdex one", suffix: ".$apdex_score", substr: "[threshold, field]", fn: fn1("$apdex_score", trF)},
		{name: "apdex string", suffix: ".$apdex_score[0]", substr: "[threshold, field]", fn: fn1("$apdex_score", "0.5", trF)},

		{name: "avg ref", suffix: ".$avg[0]", substr: "invalid aggregate field", fn: fn1("$avg", "Duration) OR (1=1")},
		{name: "numeric ref", suffix: ".$sum[0]", substr: "invalid aggregate field", fn: fn1("$sum", "123")},
		{name: "quantile ref", suffix: ".$quantile[1]", substr: "invalid aggregate field", fn: fn1("$quantile", 0.95, "Duration) OR (1=1")},
		{name: "uniq ref", suffix: ".$uniq[0]", substr: "invalid aggregate field", fn: fn1("$uniq", "attributes['a') OR ('1'='1']")},
		{name: "uniq backslash", suffix: ".$uniq[0]", substr: "invalid aggregate field", fn: fn1("$uniq", `attributes['a\\b']`)},
		{name: "double quotes", suffix: ".$sum[0]", substr: "single quotes", fn: fn1("$sum", `attributes["http.status_code"]`)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := SanitizeTraceJSONQuery([]map[string]interface{}{aggStage(c.fn, "v")})
			requireTraceInvalidField(t, err, fieldError{p + c.suffix, c.substr})
		})
	}
}

func TestSanitizeTraceJSONQuery_RejectsMissingAggregateFieldOperands(t *testing.T) {
	functions := []string{"$sum", "$min", "$max", "$avg", "$median", "$stddev", "$stddev_pop", "$variance", "$variance_pop"}
	for _, function := range functions {
		for _, suffix := range []string{"", "_over_time"} {
			name := function + suffix
			for kind, stage := range map[string]map[string]interface{}{
				"aggregate": aggStage(fn1(name), "v"),
				"window":    winStage(fn1(name), "v"),
			} {
				t.Run(kind+"/"+name, func(t *testing.T) {
					err := SanitizeTraceJSONQuery([]map[string]interface{}{stage})
					path := "tracejson_query[0].function." + name
					if kind == "aggregate" {
						path = "tracejson_query[0].aggregates[0].function." + name
					}
					requireTraceInvalidField(t, err, fieldError{path, "wrong arguments"})
				})
			}
		}
	}
}

func TestSanitizeTraceJSONQuery_AcceptsSupportedAggregateFieldSyntax(t *testing.T) {
	for _, field := range []string{`attributes['label[0]']`, `resources['deployment[zone]']`, "Events.Name[1]"} {
		for _, stage := range []map[string]interface{}{
			aggStage(fn1("$uniq", field), "n"),
			winStage(fn1("$uniq", field), "n"),
		} {
			if err := SanitizeTraceJSONQuery([]map[string]interface{}{stage}); err != nil {
				t.Errorf("%s field %q: %v", stage["type"], field, err)
			}
		}
	}
}

func TestSanitizeTraceJSONQuery_RejectsMalformedAggregateMapKeys(t *testing.T) {
	for _, field := range []string{`attributes["label"]`, `resources['deployment\zone']`} {
		for _, stage := range []map[string]interface{}{
			aggStage(fn1("$uniq", field), "n"),
			winStage(fn1("$uniq", field), "n"),
		} {
			if err := SanitizeTraceJSONQuery([]map[string]interface{}{stage}); err == nil {
				t.Errorf("%s field %q: expected an error", stage["type"], field)
			}
		}
	}
}

// implicitOperandForms are numeric aggregates written without their field operand.
var implicitOperandForms = []struct {
	op   string
	args []interface{}
}{
	{"$sum", nil}, {"$avg", nil}, {"$min", nil}, {"$max", nil}, {"$median", nil},
	{"$stddev", nil}, {"$stddev_pop", nil}, {"$variance", nil}, {"$variance_pop", nil},
	{"$quantile", []interface{}{0.9}}, {"$quantile_exact", []interface{}{0.95}}, {"$apdex_score", []interface{}{0.5}},
}

func TestSanitizeTraceJSONQueryDefaultsMissingOperandToPreviousResult(t *testing.T) {
	stages := func(producerType, alias string, consumerType string, fn map[string]interface{}) []map[string]interface{} {
		producer := winStage(fn1("$count"), alias)
		if producerType == "aggregate" {
			producer = aggStage(fn1("$count"), alias)
		}
		consumer := winStage(fn, "v")
		if consumerType == "aggregate" {
			consumer = aggStage(fn, "v")
		}
		return []map[string]interface{}{producer, consumer}
	}
	for _, form := range implicitOperandForms {
		for _, producerType := range []string{"aggregate", "window"} {
			for _, consumerType := range []string{"aggregate", "window"} {
				t.Run(form.op+"/"+producerType+"/"+consumerType, func(t *testing.T) {
					fn := fn1(form.op, form.args...)
					if err := SanitizeTraceJSONQuery(stages(producerType, "__result__", consumerType, fn)); err != nil {
						t.Fatalf("implicit operand rejected: %v", err)
					}
					args := fn[form.op].([]interface{})
					if len(args) != len(form.args)+1 || args[len(args)-1] != "__result__" {
						t.Errorf("args = %#v, want __result__ appended", args)
					}

					// Without a preceding __result__ the operand stays required.
					if err := SanitizeTraceJSONQuery(stages(producerType, "n", consumerType, fn1(form.op, form.args...))); err == nil {
						t.Error("missing operand without a preceding __result__ was accepted")
					}
				})
			}
		}
	}
}

func TestSanitizeTraceJSONQueryDefaultsQuantileExactToPreviousResult(t *testing.T) {
	for _, operator := range []string{"$quantile_exact"} {
		t.Run(operator, func(t *testing.T) {
			for kind, consumer := range map[string]func(map[string]interface{}, string) map[string]interface{}{
				"aggregate": func(fn map[string]interface{}, as string) map[string]interface{} { return aggStage(fn, as) },
				"window":    winStage,
			} {
				stages := []map[string]interface{}{
					winStage(fn1("$count"), "__result__"),
					consumer(fn1(operator, 0.99), "p99"),
				}
				if err := SanitizeTraceJSONQuery(stages); err != nil {
					t.Fatalf("%s consumer: %v", kind, err)
				}
				var args []interface{}
				if kind == "aggregate" {
					entry := stages[1]["aggregates"].([]interface{})[0].(map[string]interface{})
					args = entry["function"].(map[string]interface{})[operator].([]interface{})
				} else {
					args = stages[1]["function"].(map[string]interface{})[operator].([]interface{})
				}
				if len(args) != 2 || args[1] != "__result__" {
					t.Errorf("%s args = %#v, want an implicit __result__ field", kind, args)
				}

				invalid := []map[string]interface{}{winStage(fn1("$count"), "__result__"), consumer(fn1(operator, 1.5), "p99")}
				if err := SanitizeTraceJSONQuery(invalid); err == nil || !strings.Contains(err.Error(), "numeric level in [0,1]") {
					t.Errorf("%s out-of-range level error = %v", kind, err)
				}
			}
		})
	}
}

func TestSanitizeTraceJSONQueryRejectsImplicitQuantileExactOverTime(t *testing.T) {
	stages := []map[string]interface{}{
		winStage(fn1("$count"), "__result__"),
		winStage(fn1("$quantile_exact_over_time", 0.95), "p95"),
	}
	err := SanitizeTraceJSONQuery(stages)
	requireTraceInvalidField(t, err, fieldError{"tracejson_query[1].function.$quantile_exact_over_time", "[level, field]"})
}

func TestSanitizeTraceJSONQueryRejectsExactQuantileOfKnownStringField(t *testing.T) {
	for _, operator := range []string{"$quantile_exact", "$quantile_exact_over_time"} {
		for kind, stage := range map[string]map[string]interface{}{
			"aggregate": aggStage(fn1(operator, 0.95, "SpanName"), "p95"),
			"window":    winStage(fn1(operator, 0.95, "SpanName"), "p95"),
		} {
			if err := SanitizeTraceJSONQuery([]map[string]interface{}{stage}); err == nil {
				t.Errorf("%s %s: expected a numeric-field error", kind, operator)
			}
		}
	}
}

func TestSanitizeTraceJSONQueryRejectsNumericAggregateOfBuiltInStringField(t *testing.T) {
	for _, field := range []string{"ServiceName", "SpanName", "StatusCode", "TraceId"} {
		for _, fn := range []map[string]interface{}{
			fn1("$sum", field), fn1("$avg", field), fn1("$sum_over_time", field),
			fn1("$quantile", 0.95, field), fn1("$apdex_score", 0.5, field),
		} {
			for kind, stage := range map[string]map[string]interface{}{
				"aggregate": aggStage(fn, "t"),
				"window":    winStage(fn, "t"),
			} {
				err := SanitizeTraceJSONQuery([]map[string]interface{}{stage})
				if err == nil || !strings.Contains(err.Error(), "must be numeric") {
					t.Errorf("%s %v over %s: error = %v, want a numeric-field error", kind, fn, field, err)
				}
			}
		}
	}

	for _, fn := range []map[string]interface{}{fn1("$count", "SpanName"), fn1("$uniq", "TraceId"), fn1("$sum", "Duration")} {
		if err := SanitizeTraceJSONQuery([]map[string]interface{}{aggStage(fn, "t")}); err != nil {
			t.Errorf("%v: %v", fn, err)
		}
	}
}

func TestSanitizeTraceJSONQueryDefaultsQuantileExactToEveryWindowResult(t *testing.T) {
	for _, operator := range []string{"$quantile_exact"} {
		for kind, consumer := range map[string]func(map[string]interface{}, string) map[string]interface{}{
			"aggregate": func(fn map[string]interface{}, as string) map[string]interface{} { return aggStage(fn, as) },
			"window":    winStage,
		} {
			grouped := winStage(fn1("$count"), "n")
			grouped["groupby"] = map[string]interface{}{"Duration": "__result__"}
			for producerName, producer := range map[string]map[string]interface{}{
				"groupby": grouped,
			} {
				stages := []map[string]interface{}{producer, consumer(fn1(operator, 0.99), "p99")}
				if err := SanitizeTraceJSONQuery(stages); err != nil {
					t.Errorf("%s consumed %s %s result: %v", kind, operator, producerName, err)
				}
			}
		}
	}
}

func TestSanitizeTraceJSONQueryDefaultsQuantileExactToSelectedResult(t *testing.T) {
	for _, operator := range []string{"$quantile_exact"} {
		for kind, consumer := range map[string]func(map[string]interface{}, string) map[string]interface{}{
			"aggregate": func(fn map[string]interface{}, as string) map[string]interface{} { return aggStage(fn, as) },
			"window":    winStage,
		} {
			selected := map[string]interface{}{
				"type":   "select",
				"labels": map[string]interface{}{"*": "", "Duration": "__result__"},
			}
			aggregateGroup := aggStage(fn1("$count"), "n")
			aggregateGroup["groupby"] = map[string]interface{}{"Duration": "__result__"}
			for producerName, producer := range map[string][]map[string]interface{}{
				"aggregate alias":   {aggStage(fn1("$count"), "__result__")},
				"aggregate groupby": {aggregateGroup},
				"select alias":      {selected},
				"select wildcard":   {aggStage(fn1("$count"), "__result__"), {"type": "select", "labels": map[string]interface{}{"*": ""}}},
			} {
				stages := append(producer, consumer(fn1(operator, 0.99), "p99"))
				if err := SanitizeTraceJSONQuery(stages); err != nil {
					t.Errorf("%s consumed %s %s result: %v", kind, operator, producerName, err)
				}
			}
		}
	}
}

func TestSanitizeTraceJSONQueryPreservesImplicitResultThroughSelect(t *testing.T) {
	selects := map[string]map[string]interface{}{
		"labels absent with order": {"type": "select", "order": "__result__"},
		"labels null with limit":   {"type": "select", "labels": nil, "limit": 10.0},
		"labels empty":             {"type": "select", "labels": map[string]interface{}{}},
		"wildcard":                 {"type": "select", "labels": map[string]interface{}{"*": ""}},
	}
	consumers := map[string]func(map[string]interface{}, string) map[string]interface{}{
		"aggregate": func(fn map[string]interface{}, as string) map[string]interface{} { return aggStage(fn, as) },
		"window":    winStage,
	}
	for selectName, selected := range selects {
		for consumerName, consumer := range consumers {
			t.Run(selectName+"/"+consumerName, func(t *testing.T) {
				stages := []map[string]interface{}{
					aggStage(fn1("$count"), "__result__"),
					selected,
					consumer(fn1("$quantile_exact", 0.95), "p95"),
				}
				if err := SanitizeTraceJSONQuery(stages); err != nil {
					t.Fatal(err)
				}
			})
		}
	}

	projected := map[string]interface{}{"type": "select", "labels": map[string]interface{}{"ServiceName": "service"}}
	for consumerName, consumer := range consumers {
		t.Run("explicit projection/"+consumerName, func(t *testing.T) {
			stages := []map[string]interface{}{
				aggStage(fn1("$count"), "__result__"),
				projected,
				consumer(fn1("$quantile_exact", 0.95), "p95"),
			}
			err := SanitizeTraceJSONQuery(stages)
			if err == nil || !strings.Contains(err.Error(), "[level, field]") {
				t.Fatalf("error = %v, want two-argument arity error", err)
			}
		})
	}
}

func TestSanitizeTraceJSONQueryDoesNotDefaultQuantileExactAfterResultProjection(t *testing.T) {
	for _, operator := range []string{"$quantile_exact", "$quantile_exact_over_time"} {
		for kind, consumer := range map[string]func(map[string]interface{}, string) map[string]interface{}{
			"aggregate": func(fn map[string]interface{}, as string) map[string]interface{} { return aggStage(fn, as) },
			"window":    winStage,
		} {
			for _, producer := range []map[string]interface{}{
				aggStage(fn1("$count"), "__result__"),
				winStage(fn1("$count"), "__result__"),
			} {
				project := map[string]interface{}{"type": "select", "labels": map[string]interface{}{"ServiceName": "service"}}
				stages := []map[string]interface{}{producer, project, consumer(fn1(operator, 0.99), "p99")}
				if err := SanitizeTraceJSONQuery(stages); err == nil || !strings.Contains(err.Error(), "[level, field]") {
					t.Errorf("%s to %s %s projection error = %v", producer["type"], kind, operator, err)
				}
			}
		}
	}
}

func TestSanitizeTraceJSONQuery_AggregatesEarlierDigitLeadingAlias(t *testing.T) {
	for _, as := range []string{"39b_1", "1x", "9_"} {
		for _, first := range []map[string]interface{}{
			aggStage(fn1("$count"), as),
			winStage(fn1("$count"), as),
		} {
			stages := []map[string]interface{}{first, aggStage(fn1("$sum", as), "total")}
			if err := SanitizeTraceJSONQuery(stages); err != nil {
				t.Errorf("%s alias %q: %v", first["type"], as, err)
			}
		}
	}
}

func TestSanitizeTraceJSONQueryRejectsNumericAggregateOfStringGroupByAlias(t *testing.T) {
	first := aggStage(fn1("$count"), "n")
	first["groupby"] = map[string]interface{}{"SpanName": "span_alias"}
	for name, consumer := range map[string]map[string]interface{}{
		"aggregate": aggStage(fn1("$sum", "span_alias"), "total"),
		"window":    winStage(fn1("$sum", "span_alias"), "total"),
	} {
		t.Run(name, func(t *testing.T) {
			err := SanitizeTraceJSONQuery([]map[string]interface{}{first, consumer})
			path := "tracejson_query[1].function.$sum[0]"
			if name == "aggregate" {
				path = "tracejson_query[1].aggregates[0].function.$sum[0]"
			}
			requireTraceInvalidField(t, err, fieldError{path, "string-backed"})
		})
	}
}

func TestSanitizeTraceJSONQueryAcceptsNumericOutputNamedForBuiltInStringField(t *testing.T) {
	for _, field := range []string{"ServiceName", "SpanName"} {
		for _, operator := range []string{"$quantile", "$quantile_exact"} {
			for kind, consumer := range map[string]func(map[string]interface{}, string) map[string]interface{}{
				"aggregate": func(fn map[string]interface{}, as string) map[string]interface{} { return aggStage(fn, as) },
				"window":    winStage,
			} {
				stages := []map[string]interface{}{
					aggStage(fn1("$count"), field),
					consumer(fn1(operator, 0.95, field), "p95"),
				}
				if err := SanitizeTraceJSONQuery(stages); err != nil {
					t.Errorf("%s/%s/%s: %v", field, operator, kind, err)
				}
			}
		}
	}
}

func TestSanitizeTraceJSONQueryRejectsSameStageNumericAggregateOfStringGroupByAlias(t *testing.T) {
	stage := aggStage(fn1("$avg", "svc"), "bad")
	stage["groupby"] = map[string]interface{}{"ServiceName": "svc"}

	err := SanitizeTraceJSONQuery([]map[string]interface{}{stage})
	requireTraceInvalidField(t, err, fieldError{"tracejson_query[0].aggregates[0].function.$avg[0]", "string-backed"})
}

func TestSanitizeTraceJSONQueryRejectsNotNullOnAggregateOutput(t *testing.T) {
	stages := []map[string]interface{}{
		aggStage(fn1("$count"), "n"),
		{"type": "filter", "query": map[string]interface{}{"$notnull": []interface{}{"n"}}},
	}

	err := SanitizeTraceJSONQuery(stages)
	requireTraceInvalidField(t, err, fieldError{"tracejson_query[1].query.$neq[0]", "never null"})
}

func TestSanitizeTraceJSONQueryPreservesNumericOutputsThroughRegrouping(t *testing.T) {
	for _, output := range []string{"requests", "ServiceName", "SpanName"} {
		for _, consumer := range []struct {
			name  string
			stage map[string]interface{}
		}{
			{"aggregate", aggStage(fn1("$quantile_exact", 0.95, "bucket"), "p95")},
			{"window", winStage(fn1("$quantile_exact", 0.95, "bucket"), "p95")},
		} {
			t.Run(output+"/"+consumer.name, func(t *testing.T) {
				regroup := aggStage(fn1("$count"), "n")
				regroup["groupby"] = map[string]interface{}{output: "bucket"}
				stages := []map[string]interface{}{
					aggStage(fn1("$count"), output),
					regroup,
					consumer.stage,
				}
				if err := SanitizeTraceJSONQuery(stages); err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			})
		}
	}
}

func TestSanitizeTraceJSONQueryTypesSelectOutputsBySource(t *testing.T) {
	numericAggregates := []map[string]interface{}{
		fn1("$sum", "x"), fn1("$avg", "x"), fn1("$sum_over_time", "x"), fn1("$quantile", 0.95, "x"),
	}
	consumers := map[string]func(map[string]interface{}, string) map[string]interface{}{
		"aggregate": func(fn map[string]interface{}, as string) map[string]interface{} { return aggStage(fn, as) },
		"window":    winStage,
	}
	retarget := func(fn map[string]interface{}, field string) map[string]interface{} {
		for name, raw := range fn {
			args := append([]interface{}{}, raw.([]interface{})...)
			args[len(args)-1] = field
			return map[string]interface{}{name: args}
		}
		return nil
	}

	for _, alias := range []string{"duration_alias", "ServiceName", "SpanName"} {
		producers := map[string][]map[string]interface{}{
			"column": {{"type": "select", "labels": map[string]interface{}{"Duration": alias}}},
			"column then ordering": {
				{"type": "select", "labels": map[string]interface{}{"Duration": alias}},
				{"type": "select", "order": []interface{}{alias}},
			},
			"column then retained": {
				{"type": "select", "labels": map[string]interface{}{"Duration": alias}},
				{"type": "select", "labels": map[string]interface{}{alias: ""}},
			},
			"column then retained with wildcard": {
				{"type": "select", "labels": map[string]interface{}{"Duration": alias}},
				{"type": "select", "labels": map[string]interface{}{"*": "", alias: ""}},
			},
			"aggregate output": {
				aggStage(fn1("$sum", "Duration"), "total"),
				{"type": "select", "labels": map[string]interface{}{"total": alias}},
			},
		}
		for producerName, producer := range producers {
			for kind, consumer := range consumers {
				for _, fn := range numericAggregates {
					stages := append(append([]map[string]interface{}{}, producer...), consumer(retarget(fn, alias), "v"))
					if err := SanitizeTraceJSONQuery(stages); err != nil {
						t.Errorf("numeric %s selected as %s, %s %v: %v", producerName, alias, kind, fn, err)
					}
				}
			}
		}
	}

	for _, source := range []string{"ServiceName", "TraceId"} {
		for kind, consumer := range consumers {
			for producerName, producer := range map[string][]map[string]interface{}{
				"selected": {{"type": "select", "labels": map[string]interface{}{source: "label"}}},
				"selected then retained": {
					{"type": "select", "labels": map[string]interface{}{source: "label"}},
					{"type": "select", "labels": map[string]interface{}{"label": ""}},
				},
			} {
				stages := append(append([]map[string]interface{}{}, producer...), consumer(fn1("$sum", "label"), "v"))
				err := SanitizeTraceJSONQuery(stages)
				if err == nil || !strings.Contains(err.Error(), "string-backed") {
					t.Errorf("%s %s as label, %s $sum: error = %v, want a string-backed error", source, producerName, kind, err)
				}
			}
		}
	}

	regroup := aggStage(fn1("$count"), "n")
	regroup["groupby"] = map[string]interface{}{"ServiceName": "bucket"}
	numericRegroup := []map[string]interface{}{
		{"type": "select", "labels": map[string]interface{}{"Duration": "ServiceName"}},
		regroup,
		aggStage(fn1("$sum", "bucket"), "v"),
	}
	if err := SanitizeTraceJSONQuery(numericRegroup); err != nil {
		t.Errorf("numeric ServiceName label regrouped: %v", err)
	}
	retainedRegroup := aggStage(fn1("$count"), "n")
	retainedRegroup["groupby"] = map[string]interface{}{"ServiceName": "bucket"}
	if err := SanitizeTraceJSONQuery([]map[string]interface{}{
		{"type": "select", "labels": map[string]interface{}{"Duration": "ServiceName"}},
		{"type": "select", "labels": map[string]interface{}{"ServiceName": ""}},
		retainedRegroup,
		aggStage(fn1("$sum", "bucket"), "v"),
	}); err != nil {
		t.Errorf("numeric ServiceName label retained then regrouped: %v", err)
	}

	stringRegroup := aggStage(fn1("$count"), "n")
	stringRegroup["groupby"] = map[string]interface{}{"label": "bucket"}
	err := SanitizeTraceJSONQuery([]map[string]interface{}{
		{"type": "select", "labels": map[string]interface{}{"ServiceName": "label"}},
		stringRegroup,
		aggStage(fn1("$sum", "bucket"), "v"),
	})
	requireTraceInvalidField(t, err, fieldError{"tracejson_query[2].aggregates[0].function.$sum[0]", "string-backed"})
}

func TestSanitizeTraceJSONQueryTypesGroupByOutputsBySource(t *testing.T) {
	grouping := func(stageType, source, alias string) map[string]interface{} {
		stage := aggStage(fn1("$count"), "n")
		if stageType == "window" {
			stage = winStage(fn1("$count"), "n")
		}
		stage["groupby"] = map[string]interface{}{source: alias}
		return stage
	}
	consumers := map[string]func(map[string]interface{}, string) map[string]interface{}{
		"aggregate": func(fn map[string]interface{}, as string) map[string]interface{} { return aggStage(fn, as) },
		"window":    winStage,
	}

	numericSources := map[string]func(stageType, alias string) []map[string]interface{}{
		"raw Duration": func(stageType, alias string) []map[string]interface{} {
			return []map[string]interface{}{grouping(stageType, "Duration", alias)}
		},
		"selected Duration": func(stageType, alias string) []map[string]interface{} {
			return []map[string]interface{}{
				{"type": "select", "labels": map[string]interface{}{"Duration": "SpanName"}},
				grouping(stageType, "SpanName", alias),
			}
		},
		"aggregate output": func(stageType, alias string) []map[string]interface{} {
			return []map[string]interface{}{aggStage(fn1("$sum", "Duration"), "total"), grouping(stageType, "total", alias)}
		},
		"regrouped numeric alias": func(stageType, alias string) []map[string]interface{} {
			return []map[string]interface{}{grouping("aggregate", "Duration", "ServiceName"), grouping(stageType, "ServiceName", alias)}
		},
	}
	stringSources := map[string]func(stageType, alias string) []map[string]interface{}{
		"raw ServiceName": func(stageType, alias string) []map[string]interface{} {
			return []map[string]interface{}{grouping(stageType, "ServiceName", alias)}
		},
		"selected ServiceName": func(stageType, alias string) []map[string]interface{} {
			return []map[string]interface{}{
				{"type": "select", "labels": map[string]interface{}{"ServiceName": "label"}},
				grouping(stageType, "label", alias),
			}
		},
		"regrouped string alias": func(stageType, alias string) []map[string]interface{} {
			return []map[string]interface{}{grouping("aggregate", "SpanName", "Duration"), grouping(stageType, "Duration", alias)}
		},
	}

	for _, alias := range []string{"bucket", "ServiceName", "TraceId", "__result__"} {
		for _, producerType := range []string{"aggregate", "window"} {
			for kind, consumer := range consumers {
				for sourceName, source := range numericSources {
					stages := append(source(producerType, alias), consumer(fn1("$sum", alias), "v"))
					if err := SanitizeTraceJSONQuery(stages); err != nil {
						t.Errorf("%s grouped by %s as %s, %s $sum: %v", sourceName, producerType, alias, kind, err)
					}
				}
				for sourceName, source := range stringSources {
					stages := append(source(producerType, alias), consumer(fn1("$sum", alias), "v"))
					path := fmt.Sprintf("tracejson_query[%d].function.$sum[0]", len(stages)-1)
					if kind == "aggregate" {
						path = fmt.Sprintf("tracejson_query[%d].aggregates[0].function.$sum[0]", len(stages)-1)
					}
					t.Run(sourceName+"/"+producerType+"/"+alias+"/"+kind, func(t *testing.T) {
						requireTraceInvalidField(t, SanitizeTraceJSONQuery(stages), fieldError{path, "numeric"})
					})
				}
			}
		}
	}

	// Numeric aggregates without a field read the implicit __result__ group-by output.
	for _, producerType := range []string{"aggregate", "window"} {
		for kind, consumer := range consumers {
			for sourceName, source := range numericSources {
				for _, form := range implicitOperandForms {
					stages := append(source(producerType, "__result__"), consumer(fn1(form.op, form.args...), "v"))
					if err := SanitizeTraceJSONQuery(stages); err != nil {
						t.Errorf("%s grouped by %s as __result__, %s %s: %v", sourceName, producerType, kind, form.op, err)
					}
				}
			}
			for sourceName, source := range stringSources {
				for _, form := range implicitOperandForms {
					stages := append(source(producerType, "__result__"), consumer(fn1(form.op, form.args...), "v"))
					path := fmt.Sprintf("tracejson_query[%d].function.%s[%d]", len(stages)-1, form.op, len(form.args))
					if kind == "aggregate" {
						path = fmt.Sprintf("tracejson_query[%d].aggregates[0].function.%s[%d]", len(stages)-1, form.op, len(form.args))
					}
					t.Run(sourceName+"/"+producerType+"/__result__/"+kind+"/"+form.op, func(t *testing.T) {
						requireTraceInvalidField(t, SanitizeTraceJSONQuery(stages), fieldError{path, "numeric"})
					})
				}
			}
		}
	}

	// $uniq accepts any type, so without a field it also reads a string-backed __result__.
	for _, producerType := range []string{"aggregate", "window"} {
		for kind, consumer := range consumers {
			for sourceName, source := range stringSources {
				stages := append(source(producerType, "__result__"), consumer(fn1("$uniq"), "v"))
				if err := SanitizeTraceJSONQuery(stages); err != nil {
					t.Errorf("%s grouped by %s as __result__, %s $uniq: %v", sourceName, producerType, kind, err)
					continue
				}
				last := stages[len(stages)-1]
				function := last["function"]
				if kind == "aggregate" {
					function = last["aggregates"].([]interface{})[0].(map[string]interface{})["function"]
				}
				if args := function.(map[string]interface{})["$uniq"].([]interface{}); len(args) != 1 || args[0] != "__result__" {
					t.Errorf("%s grouped by %s as __result__, %s $uniq args = %#v, want [__result__]", sourceName, producerType, kind, args)
				}
			}
		}
	}
}

func TestSanitizeTraceJSONQueryRejectsEmptyAlias(t *testing.T) {
	for name, stage := range map[string]map[string]interface{}{
		"aggregate": aggStage(fn1("$count"), ""),
		"window":    winStage(fn1("$count"), ""),
	} {
		t.Run(name, func(t *testing.T) {
			if err := SanitizeTraceJSONQuery([]map[string]interface{}{stage}); err == nil {
				t.Fatal("expected empty alias error")
			}
		})
	}
}

func TestSanitizeTraceJSONQueryRejectsShadowedAggregateAlias(t *testing.T) {
	for name, consumer := range map[string]map[string]interface{}{
		"filter":    {"type": "filter", "query": map[string]interface{}{"$gt": []interface{}{"n", 0}}},
		"aggregate": aggStage(fn1("$sum", "n"), "total"),
		"window":    winStage(fn1("$sum", "n"), "total"),
	} {
		t.Run(name, func(t *testing.T) {
			stages := []map[string]interface{}{
				aggStage(fn1("$count"), "n"),
				aggStage(fn1("$count"), "m"),
				consumer,
			}
			err := SanitizeTraceJSONQuery(stages)
			if err == nil || !strings.Contains(err.Error(), `aggregate output "n" is not available`) {
				t.Fatalf("error = %v, want shadowed aggregate output rejection", err)
			}
		})
	}
}

func TestSanitizeTraceJSONQueryChecksAggregateOutputVisibilityForEveryConsumer(t *testing.T) {
	producer := aggStage(fn1("$count"), "old_count")
	replacement := aggStage(fn1("$count"), "new_count")

	grouped := aggStage(fn1("$count"), "total")
	grouped["groupby"] = map[string]interface{}{"old_count": "old"}
	err := SanitizeTraceJSONQuery([]map[string]interface{}{producer, replacement, grouped})
	requireTraceInvalidField(t, err, fieldError{"tracejson_query[2].groupby.old_count", "not available"})

	wrapped := aggStage(fn1("$sum", "attributes['old_count']"), "total")
	err = SanitizeTraceJSONQuery([]map[string]interface{}{producer, wrapped})
	requireTraceInvalidField(t, err, fieldError{"tracejson_query[1].aggregates[0].function.$sum[0]", `must be referenced as "old_count"`})

	current := aggStage(fn1("$count"), "total")
	current["groupby"] = map[string]interface{}{"old_count": "old"}
	if err := SanitizeTraceJSONQuery([]map[string]interface{}{producer, current}); err != nil {
		t.Fatalf("closest output groupby: %v", err)
	}
	if err := SanitizeTraceJSONQuery([]map[string]interface{}{producer, aggStage(fn1("$sum", "old_count"), "total")}); err != nil {
		t.Fatalf("bare closest output aggregate: %v", err)
	}
}

func TestSanitizeTraceJSONQueryChecksLineageForEveryTraceReference(t *testing.T) {
	producer := aggStage(fn1("$count"), "old_count")
	replacement := aggStage(fn1("$count"), "new_count")
	cases := []struct {
		name, path string
		stage      map[string]interface{}
	}{
		{"count operand", "tracejson_query[2].aggregates[0].function.$count[0]", aggStage(fn1("$count", "old_count"), "n")},
		{"uniq operand", "tracejson_query[2].aggregates[0].function.$uniq[0]", aggStage(fn1("$uniq", "old_count"), "n")},
		{"transform operand", "tracejson_query[2].transforms[0].function.$split[0]", map[string]interface{}{
			"type": "transform", "transforms": []interface{}{map[string]interface{}{
				"function": map[string]interface{}{"$split": []interface{}{"old_count", "/", 1}}, "as": []interface{}{"part"},
			}},
		}},
		{"concat operand", "tracejson_query[2].transforms[0].function.$concat[1]", map[string]interface{}{
			"type": "transform", "transforms": []interface{}{map[string]interface{}{
				"function": map[string]interface{}{"$concat": []interface{}{"new_count", "old_count"}}, "as": []interface{}{"joined"},
			}},
		}},
		{"window groupby", "tracejson_query[2].groupby.old_count", func() map[string]interface{} {
			stage := winStage(fn1("$count"), "n")
			stage["groupby"] = map[string]interface{}{"old_count": "old"}
			return stage
		}()},
		{"select label", "tracejson_query[2].labels.old_count", map[string]interface{}{"type": "select", "labels": map[string]interface{}{"old_count": "old"}}},
		{"select order", "tracejson_query[2].order[0]", map[string]interface{}{"type": "select", "order": []interface{}{"old_count"}}},
		{"parse field", "tracejson_query[2].field", map[string]interface{}{"type": "parse", "parser": "json", "field": "old_count"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := SanitizeTraceJSONQuery([]map[string]interface{}{producer, replacement, tc.stage})
			requireTraceInvalidField(t, err, fieldError{tc.path, `aggregate output "old_count" is not available`})
		})
	}
}

func TestSanitizeTraceJSONQuery_RejectsInvalidAggregateAlias(t *testing.T) {
	for _, as := range []string{"p99 latency", "123", "a;b", "p99-latency"} {
		err := SanitizeTraceJSONQuery([]map[string]interface{}{aggStage(fn1("$count"), as)})
		requireTraceInvalidField(t, err, fieldError{"tracejson_query[0].aggregates[0].as", "p99_latency"})
		err = SanitizeTraceJSONQuery([]map[string]interface{}{winStage(fn1("$count"), as)})
		requireTraceInvalidField(t, err, fieldError{"tracejson_query[0].as", "p99_latency"})
	}
}

func TestSanitizeTraceJSONQuery_RequiresNumericComparisonValues(t *testing.T) {
	bad := []struct {
		op     string
		args   []interface{}
		substr string
	}{
		{"$gt", []interface{}{"Duration", "1s"}, ""},
		{"$lt", []interface{}{"Duration", "1 OR 1=1"}, ""},
		{"$lte", []interface{}{"Duration", true}, ""},
		{"$gt", []interface{}{"Duration", nil}, ""},
		{"$gte", []interface{}{"Timestamp", "2024-03-01T00:00:00Z"}, "start_time_iso"},
	}
	for _, stageType := range []string{"filter", "where"} {
		for _, c := range bad {
			stage := map[string]interface{}{"type": stageType, "query": map[string]interface{}{c.op: c.args}}
			err := SanitizeTraceJSONQuery([]map[string]interface{}{stage})
			requireTraceInvalidField(t, err, fieldError{"tracejson_query[0].query." + c.op + "[1]", "must be a number"})
			if c.substr != "" && !strings.Contains(err.Error(), c.substr) {
				t.Errorf("%v missing %q", err, c.substr)
			}
		}
	}
	_, err := SanitizeTraceFilterConditions([]map[string]interface{}{{"$gt": []interface{}{"Duration", "abc"}}}, "filters")
	requireTraceInvalidField(t, err, fieldError{"filters[0].$gt[1]", "must be a number"})

	for _, v := range []interface{}{"1000000000", 1e9, "1.5e3", "-1", int64(5)} {
		stage := map[string]interface{}{"type": "filter", "query": map[string]interface{}{"$gt": []interface{}{"Duration", v}}}
		if err := SanitizeTraceJSONQuery([]map[string]interface{}{stage}); err != nil {
			t.Errorf("value %v: %v", v, err)
		}
	}
}
