package logs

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

func aggregateStage(fn map[string]interface{}, as string) map[string]interface{} {
	return map[string]interface{}{
		"type": "aggregate",
		"aggregates": []interface{}{
			map[string]interface{}{"function": fn, "as": as},
		},
	}
}

func windowStage(fn map[string]interface{}, as string) map[string]interface{} {
	return map[string]interface{}{
		"type":     "window_aggregate",
		"function": fn,
		"as":       as,
		"window":   []interface{}{"5", "minutes"},
	}
}

func requireInvalidField(t *testing.T, err error, want fieldError) {
	t.Helper()
	var verr *LogPipelineValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("expected *LogPipelineValidationError, got %T (%v)", err, err)
	}
	if verr.Category != LogValidationInvalidField {
		t.Fatalf("category = %q, want %q (%v)", verr.Category, LogValidationInvalidField, err)
	}
	if verr.Path != want.path {
		t.Fatalf("path = %q, want %q (%v)", verr.Path, want.path, err)
	}
	if !strings.Contains(err.Error(), want.substr) {
		t.Fatalf("error %q does not contain %q", err.Error(), want.substr)
	}
}

const aggF = "attributes['latency_ms']"

func TestPrepareLogJSONQueryAcceptsEveryAggregateFunction(t *testing.T) {
	fns := []map[string]interface{}{
		fn1("$count"), fn1("$count", "*"), fn1("$rate"),
		fn1("$sum", aggF), fn1("$min", aggF), fn1("$max", aggF), fn1("$avg", aggF),
		fn1("$median", aggF), fn1("$stddev", aggF), fn1("$stddev_pop", aggF),
		fn1("$variance", aggF), fn1("$variance_pop", aggF),
		fn1("$uniq", "TraceId"),
		fn1("$quantile", 0.99, aggF), fn1("$quantile_exact", 0.99, aggF),
		fn1("$apdex_score", 0.5, aggF), fn1("$avg_over_time", aggF),
	}
	for _, fn := range fns {
		for _, as := range []string{"v", "p99_latency", "_x1", "39b_1", "1x"} {
			for kind, mk := range map[string]func(map[string]interface{}, string) map[string]interface{}{"aggregate": aggregateStage, "window": windowStage} {
				stages := []map[string]interface{}{testCanonicalNumericFilter(aggF), mk(fn, as)}
				if _, err := prepareLogJSONQuery(stages, "logjson_query"); err != nil {
					t.Errorf("%s %v as=%q: unexpected error: %v", kind, fn, as, err)
				}
			}
		}
	}
}

func TestPrepareLogJSONQueryChainedAggregateAliases(t *testing.T) {
	for kind, mk := range map[string]func(map[string]interface{}, string) map[string]interface{}{
		"aggregate": aggregateStage,
		"window":    windowStage,
	} {
		for _, field := range []string{"requests", "service", "unknown", "requests) OR (1=1"} {
			t.Run(kind+"/"+field, func(t *testing.T) {
				firstStage := mk(fn1("$count"), "requests")
				firstStage["groupby"] = map[string]interface{}{"ServiceName": "service"}
				stages := []map[string]interface{}{
					firstStage,
					aggregateStage(fn1("$uniq", field), "distinct_requests"),
				}
				result, err := prepareLogJSONQuery(stages, "logjson_query")
				if field != "requests" && field != "service" {
					requireInvalidField(t, err, fieldError{"logjson_query[1].aggregates[0].function.$uniq[0]", "invalid log field reference"})
					return
				}
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				aggregate := result[1]["aggregates"].([]interface{})[0].(map[string]interface{})
				got := aggregate["function"].(map[string]interface{})["$uniq"].([]interface{})[0]
				if got != field {
					t.Fatalf("aggregate operand = %v, want %q", got, field)
				}
			})
		}
	}
}

func TestPrepareLogJSONQueryUsesClosestAggregateForImplicitResult(t *testing.T) {
	for name, middle := range map[string]map[string]interface{}{
		"stale result":   aggregateStage(fn1("$count"), "n"),
		"closest result": aggregateStage(fn1("$count"), "__result__"),
	} {
		t.Run(name, func(t *testing.T) {
			stages := []map[string]interface{}{
				aggregateStage(fn1("$count"), "__result__"),
				middle,
				aggregateStage(fn1("$quantile_exact", 0.95), "p95"),
			}
			_, err := prepareLogJSONQuery(stages, "logjson_query")
			if name == "stale result" {
				requireInvalidField(t, err, fieldError{
					"logjson_query[2].aggregates[0].function.$quantile_exact",
					"[level, field]",
				})
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestPrepareLogJSONQueryAcceptsSupportedAggregateMapKeys(t *testing.T) {
	for _, field := range []string{
		`attributes['label']`,
		`resources['deployment.zone']`,
		`attributes['label[0]']`,
		`resources['deployment[zone]']`,
	} {
		for kind, stage := range map[string]map[string]interface{}{
			"aggregate": aggregateStage(fn1("$uniq", field), "n"),
			"window":    windowStage(fn1("$uniq", field), "n"),
		} {
			result, err := prepareLogJSONQuery([]map[string]interface{}{stage}, "logjson_query")
			if err != nil {
				t.Errorf("%s field %q: %v", kind, field, err)
				continue
			}
			var got interface{}
			if kind == "aggregate" {
				entry := result[0]["aggregates"].([]interface{})[0].(map[string]interface{})
				got = entry["function"].(map[string]interface{})["$uniq"].([]interface{})[0]
			} else {
				got = result[0]["function"].(map[string]interface{})["$uniq"].([]interface{})[0]
			}
			if got != field {
				t.Errorf("%s field = %v, want %q", kind, got, field)
			}
		}
	}
}

func TestPrepareLogJSONQueryRejectsMalformedAggregateMapKeys(t *testing.T) {
	for _, field := range []string{`attributes["label"]`, `resources['deployment\zone']`} {
		for kind, stage := range map[string]map[string]interface{}{
			"aggregate": aggregateStage(fn1("$uniq", field), "n"),
			"window":    windowStage(fn1("$uniq", field), "n"),
		} {
			_, err := prepareLogJSONQuery([]map[string]interface{}{stage}, "logjson_query")
			if err == nil {
				t.Errorf("%s field %q: expected an error", kind, field)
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

func TestPrepareLogJSONQueryDefaultsMissingOperandToPreviousResult(t *testing.T) {
	consumers := map[string]func(map[string]interface{}, string) map[string]interface{}{
		"aggregate": aggregateStage,
		"window":    windowStage,
	}
	producers := map[string]func(map[string]interface{}, string) map[string]interface{}{
		"aggregate": aggregateStage,
		"window":    windowStage,
	}
	for _, form := range implicitOperandForms {
		for producerName, producer := range producers {
			for consumerName, consumer := range consumers {
				t.Run(form.op+"/"+producerName+"/"+consumerName, func(t *testing.T) {
					stages := []map[string]interface{}{producer(fn1("$count"), "__result__"), consumer(fn1(form.op, form.args...), "v")}
					result, err := prepareLogJSONQuery(stages, "logjson_query")
					if err != nil {
						t.Fatalf("implicit operand rejected: %v", err)
					}
					function := result[1]["function"]
					if consumerName == "aggregate" {
						function = result[1]["aggregates"].([]interface{})[0].(map[string]interface{})["function"]
					}
					args := function.(map[string]interface{})[form.op].([]interface{})
					if len(args) != len(form.args)+1 || args[len(args)-1] != "__result__" {
						t.Errorf("args = %#v, want __result__ appended", args)
					}

					// Without a preceding __result__ the operand stays required.
					missing := []map[string]interface{}{producer(fn1("$count"), "n"), consumer(fn1(form.op, form.args...), "v")}
					if _, err := prepareLogJSONQuery(missing, "logjson_query"); err == nil {
						t.Error("missing operand without a preceding __result__ was accepted")
					}
				})
			}
		}
	}
}

func TestPrepareLogJSONQueryDefaultsQuantileExactToPreviousResult(t *testing.T) {
	for _, operator := range []string{"$quantile_exact", "$quantile_exact_over_time"} {
		t.Run(operator, func(t *testing.T) {
			for kind, consumer := range map[string]func(map[string]interface{}, string) map[string]interface{}{
				"aggregate": func(fn map[string]interface{}, as string) map[string]interface{} { return aggregateStage(fn, as) },
				"window":    windowStage,
			} {
				stages := []map[string]interface{}{
					windowStage(fn1("$count"), "__result__"),
					consumer(fn1(operator, 0.99), "p99"),
				}
				result, err := prepareLogJSONQuery(stages, "logjson_query")
				if err != nil {
					t.Fatalf("%s consumer: %v", kind, err)
				}
				var args []interface{}
				if kind == "aggregate" {
					entry := result[1]["aggregates"].([]interface{})[0].(map[string]interface{})
					args = entry["function"].(map[string]interface{})[operator].([]interface{})
				} else {
					args = result[1]["function"].(map[string]interface{})[operator].([]interface{})
				}
				if len(args) != 2 || args[1] != "__result__" {
					t.Errorf("%s args = %#v, want an implicit __result__ field", kind, args)
				}

				invalid := []map[string]interface{}{windowStage(fn1("$count"), "__result__"), consumer(fn1(operator, 1.5), "p99")}
				_, err = prepareLogJSONQuery(invalid, "logjson_query")
				if err == nil || !strings.Contains(err.Error(), "numeric level in [0,1]") {
					t.Errorf("%s out-of-range level error = %v", kind, err)
				}
			}
		})
	}
}

func TestPrepareLogJSONQueryRejectsQuantileOfBuiltInStringField(t *testing.T) {
	for _, field := range []string{"Body", "ServiceName", "SeverityText"} {
		for _, operator := range []string{"$quantile", "$quantile_over_time", "$quantile_exact", "$quantile_exact_over_time"} {
			for kind, stage := range map[string]map[string]interface{}{
				"aggregate": aggregateStage(fn1(operator, 0.95, field), "p95"),
				"window":    windowStage(fn1(operator, 0.95, field), "p95"),
			} {
				t.Run(field+"/"+operator+"/"+kind, func(t *testing.T) {
					stages := []map[string]interface{}{testCanonicalNumericFilter(field), stage}
					_, err := prepareLogJSONQuery(stages, "logjson_query")
					requireInvalidField(t, err, fieldError{"logjson_query[1]." + map[string]string{
						"aggregate": "aggregates[0].function.",
						"window":    "function.",
					}[kind] + operator + "[1]", "built-in string field"})
					if strings.Contains(err.Error(), "$regex") {
						t.Fatalf("error suggests an ineffective regex guard: %v", err)
					}
				})
			}
		}
	}

	grouped := countBy("n", map[string]interface{}{"ServiceName": "service"})
	quantile := aggregateStage(fn1("$quantile_exact", 0.95, "service"), "p95")
	_, err := prepareLogJSONQuery([]map[string]interface{}{testCanonicalNumericFilter("ServiceName"), grouped, quantile}, "logjson_query")
	requireInvalidField(t, err, fieldError{"logjson_query[2].aggregates[0].function.$quantile_exact[1]", "built-in string field"})
}

func TestPrepareLogJSONQueryRejectsNumericAggregateOfBuiltInStringField(t *testing.T) {
	for _, field := range []string{"Body", "ServiceName", "SeverityText"} {
		for _, operator := range []string{"$sum", "$avg", "$max", "$sum_over_time"} {
			for kind, stage := range map[string]map[string]interface{}{
				"aggregate": aggregateStage(fn1(operator, field), "t"),
				"window":    windowStage(fn1(operator, field), "t"),
			} {
				t.Run(field+"/"+operator+"/"+kind, func(t *testing.T) {
					_, err := prepareLogJSONQuery([]map[string]interface{}{stage}, "logjson_query")
					requireInvalidField(t, err, fieldError{"logjson_query[0]." + map[string]string{
						"aggregate": "aggregates[0].function.",
						"window":    "function.",
					}[kind] + operator + "[0]", "built-in string field"})
				})
			}
		}
	}

	for _, fn := range []map[string]interface{}{fn1("$count", "SeverityText"), fn1("$uniq", "ServiceName")} {
		if _, err := prepareLogJSONQuery([]map[string]interface{}{aggregateStage(fn, "t")}, "logjson_query"); err != nil {
			t.Errorf("%v: %v", fn, err)
		}
	}
}

func TestPrepareLogJSONQueryAcceptsNumericOutputNamedForBuiltInStringField(t *testing.T) {
	for _, field := range []string{"Body", "ServiceName"} {
		for _, operator := range []string{"$quantile", "$quantile_exact"} {
			for kind, consumer := range map[string]func(map[string]interface{}, string) map[string]interface{}{
				"aggregate": aggregateStage,
				"window":    windowStage,
			} {
				stages := []map[string]interface{}{
					aggregateStage(fn1("$count"), field),
					consumer(fn1(operator, 0.95, field), "p95"),
				}
				if _, err := prepareLogJSONQuery(stages, "logjson_query"); err != nil {
					t.Errorf("%s/%s/%s: %v", field, operator, kind, err)
				}
			}
		}
	}
}

func TestPrepareLogJSONQueryDefaultsQuantileExactToWindowGroupByResult(t *testing.T) {
	for _, operator := range []string{"$quantile_exact", "$quantile_exact_over_time"} {
		for kind, consumer := range map[string]func(map[string]interface{}, string) map[string]interface{}{
			"aggregate": func(fn map[string]interface{}, as string) map[string]interface{} { return aggregateStage(fn, as) },
			"window":    windowStage,
		} {
			producer := windowStage(fn1("$count"), "n")
			producer["groupby"] = map[string]interface{}{aggF: "__result__"}
			stages := []map[string]interface{}{testCanonicalNumericFilter(aggF), producer, consumer(fn1(operator, 0.99), "p99")}
			if _, err := prepareLogJSONQuery(stages, "logjson_query"); err != nil {
				t.Errorf("%s consumed %s groupby result: %v", kind, operator, err)
			}
			if _, err := prepareLogJSONQuery(stages[1:], "logjson_query"); err == nil || !strings.Contains(err.Error(), "numeric $regex") {
				t.Errorf("%s consumed %s unguarded groupby result: want numeric $regex error, got %v", kind, operator, err)
			}
		}
	}
}

func TestPrepareLogJSONQueryRejectsInvalidAggregateFunctions(t *testing.T) {
	const p = "logjson_query[0].aggregates[0].function"
	cases := []aggregateRuleCase{
		{name: "p99", suffix: ".$p99", substr: "$quantile", fn: fn1("$p99", aggF)},
		{name: "percentile", suffix: ".$percentile", substr: "$quantile", fn: fn1("$percentile", 99.0, aggF)},
		{name: "count_distinct", suffix: ".$count_distinct", substr: "$uniq", fn: fn1("$count_distinct", aggF, "TraceId")},
		{name: "foo", suffix: ".$foo", substr: "$apdex_score", fn: fn1("$foo")},

		{name: "two keys", suffix: "", substr: "exactly one key", fn: map[string]interface{}{"$count": []interface{}{}, "$avg": []interface{}{aggF}}},
		{name: "empty", suffix: "", substr: "exactly one key", fn: map[string]interface{}{}},
		{name: "uniq none", suffix: ".$uniq", substr: `{"$uniq":["TraceId"]}`, fn: fn1("$uniq")},
		{name: "uniq two", suffix: ".$uniq", substr: `{"$uniq":["TraceId"]}`, fn: fn1("$uniq", aggF, "TraceId")},
		{name: "avg two", suffix: ".$avg", substr: "wrong arguments", fn: fn1("$avg", aggF, aggF)},
		{name: "count string", suffix: ".$count", substr: "wrong arguments", fn: map[string]interface{}{"$count": "x"}},
		{name: "avg number", suffix: ".$avg[0]", substr: "wrong arguments", fn: fn1("$avg", 42.0)},
		{name: "qe one", suffix: ".$quantile_exact", substr: "[level, field]", fn: fn1("$quantile_exact", 0.99)},
		{name: "qe swapped", suffix: ".$quantile_exact[0]", substr: "[level, field]", fn: fn1("$quantile_exact", aggF, 0.99)},
		{name: "qe range", suffix: ".$quantile_exact[0]", substr: "[level, field]", fn: fn1("$quantile_exact", 1.5, aggF)},
		{name: "apdex one", suffix: ".$apdex_score", substr: "[threshold, field]", fn: fn1("$apdex_score", aggF)},
		{name: "apdex string", suffix: ".$apdex_score[0]", substr: "[threshold, field]", fn: fn1("$apdex_score", "0.5", aggF)},

		{name: "uniq ref", suffix: ".$uniq[0]", substr: "invalid log field reference", fn: fn1("$uniq", "Duration) OR (1=1")},
		{name: "count ref", suffix: ".$count[0]", substr: "invalid log field reference", fn: fn1("$count", "Body) OR (1=1")},
		{name: "median ref", suffix: ".$median[0]", substr: "invalid log field reference", fn: fn1("$median", "attributes['a') OR ('1'='1']")},
		{name: "qe ref", suffix: ".$quantile_exact[1]", substr: "invalid log field reference", fn: fn1("$quantile_exact", 0.99, "Duration) OR (1=1")},
		{name: "apdex ref", suffix: ".$apdex_score[1]", substr: "invalid log field reference", fn: fn1("$apdex_score", 0.5, "x) OR (1=1")},
		{name: "backslash", suffix: ".$avg[0]", substr: "invalid log field reference", fn: fn1("$avg", `attributes['a\']`)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := prepareLogJSONQuery([]map[string]interface{}{aggregateStage(c.fn, "v")}, "logjson_query")
			requireInvalidField(t, err, fieldError{p + c.suffix, c.substr})
		})
	}
}

func TestPrepareLogJSONQueryRejectsMissingAggregateFieldOperands(t *testing.T) {
	functions := []string{"$sum", "$min", "$max", "$avg", "$median", "$stddev", "$stddev_pop", "$variance", "$variance_pop"}
	for _, function := range functions {
		for _, suffix := range []string{"", "_over_time"} {
			name := function + suffix
			for kind, stage := range map[string]map[string]interface{}{
				"aggregate": aggregateStage(fn1(name), "v"),
				"window":    windowStage(fn1(name), "v"),
			} {
				t.Run(kind+"/"+name, func(t *testing.T) {
					_, err := prepareLogJSONQuery([]map[string]interface{}{stage}, "logjson_query")
					path := "logjson_query[0].function." + name
					if kind == "aggregate" {
						path = "logjson_query[0].aggregates[0].function." + name
					}
					requireInvalidField(t, err, fieldError{path, "wrong arguments"})
				})
			}
		}
	}
}

func TestPrepareLogJSONQueryRejectsInvalidAggregateAlias(t *testing.T) {
	for _, as := range []string{"p99 latency", "123", "a;b", "p99-latency"} {
		_, err := prepareLogJSONQuery([]map[string]interface{}{aggregateStage(fn1("$count"), as)}, "logjson_query")
		requireInvalidField(t, err, fieldError{"logjson_query[0].aggregates[0].as", "p99_latency"})
		_, err = prepareLogJSONQuery([]map[string]interface{}{windowStage(fn1("$count"), as)}, "logjson_query")
		requireInvalidField(t, err, fieldError{"logjson_query[0].as", "p99_latency"})
	}
	_, err := prepareLogJSONQuery([]map[string]interface{}{windowStage(fn1("$p99", aggF), "v")}, "logjson_query")
	requireInvalidField(t, err, fieldError{"logjson_query[0].function.$p99", "$quantile"})
	two := map[string]interface{}{"$count": []interface{}{}, "$avg": []interface{}{aggF}}
	_, err = prepareLogJSONQuery([]map[string]interface{}{windowStage(two, "v")}, "logjson_query")
	requireInvalidField(t, err, fieldError{"logjson_query[0].function", "exactly one key"})
}

func TestPrepareLogJSONQueryQuantileExactNeedsNumericGuard(t *testing.T) {
	for _, operator := range []string{"$quantile_exact", "$quantile_exact_over_time"} {
		for kind, consumer := range map[string]func(map[string]interface{}, string) map[string]interface{}{
			"aggregate": func(fn map[string]interface{}, as string) map[string]interface{} { return aggregateStage(fn, as) },
			"window":    windowStage,
		} {
			t.Run(operator+"/"+kind, func(t *testing.T) {
				stage := consumer(fn1(operator, 0.99, aggF), "v")
				_, err := prepareLogJSONQuery([]map[string]interface{}{stage}, "logjson_query")
				path := "logjson_query[0].function." + operator + "[1]"
				if kind == "aggregate" {
					path = "logjson_query[0].aggregates[0].function." + operator + "[1]"
				}
				requireInvalidField(t, err, fieldError{path, "canonical anchored numeric $regex"})
				_, err = prepareLogJSONQuery([]map[string]interface{}{testCanonicalNumericFilter(aggF), stage}, "logjson_query")
				if err != nil {
					t.Fatalf("unexpected error with guard: %v", err)
				}
				parse := map[string]interface{}{
					"type": "parse", "parser": "json", "field": "Body",
					"labels": map[string]interface{}{"latency_ms": "latency_ms"},
				}
				_, err = prepareLogJSONQuery([]map[string]interface{}{testCanonicalNumericFilter(aggF), parse, stage}, "logjson_query")
				requireInvalidField(t, err, fieldError{"logjson_query[2]" + strings.TrimPrefix(path, "logjson_query[0]"), "canonical anchored numeric $regex"})
			})
		}
	}
}

func TestPrepareLogJSONQueryPreservesNumericOutputsThroughRegrouping(t *testing.T) {
	for _, output := range []string{"requests", "ServiceName", "Body"} {
		for _, consumer := range []struct {
			name  string
			stage map[string]interface{}
		}{
			{"aggregate", aggregateStage(fn1("$quantile_exact", 0.95, "bucket"), "p95")},
			{"window", windowStage(fn1("$quantile_exact", 0.95, "bucket"), "p95")},
		} {
			t.Run(output+"/"+consumer.name, func(t *testing.T) {
				regroup := aggregateStage(fn1("$count"), "n")
				regroup["groupby"] = map[string]interface{}{output: "bucket"}
				stages := []map[string]interface{}{
					aggregateStage(fn1("$count"), output),
					regroup,
					consumer.stage,
				}
				if _, err := prepareLogJSONQuery(stages, "logjson_query"); err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			})
		}
	}
}

func TestPrepareLogJSONQueryTypesGroupByOutputsBySource(t *testing.T) {
	grouping := func(stageType, source, alias string) map[string]interface{} {
		stage := aggregateStage(fn1("$count"), "n")
		if stageType == "window" {
			stage = windowStage(fn1("$count"), "n")
		}
		stage["groupby"] = map[string]interface{}{source: alias}
		return stage
	}
	consumers := map[string]func(map[string]interface{}, string) map[string]interface{}{
		"aggregate": aggregateStage,
		"window":    windowStage,
	}
	numericSources := map[string]func(stageType, alias string) []map[string]interface{}{
		"aggregate output": func(stageType, alias string) []map[string]interface{} {
			return []map[string]interface{}{aggregateStage(fn1("$sum", aggF), "total"), grouping(stageType, "total", alias)}
		},
		"regrouped numeric alias": func(stageType, alias string) []map[string]interface{} {
			return []map[string]interface{}{
				aggregateStage(fn1("$sum", aggF), "total"),
				grouping("aggregate", "total", "ServiceName"),
				grouping(stageType, "ServiceName", alias),
			}
		},
	}
	stringSources := map[string]func(stageType, alias string) []map[string]interface{}{
		"raw SeverityText": func(stageType, alias string) []map[string]interface{} {
			return []map[string]interface{}{grouping(stageType, "SeverityText", alias)}
		},
		"regrouped string alias": func(stageType, alias string) []map[string]interface{} {
			return []map[string]interface{}{grouping("aggregate", "ServiceName", "svc"), grouping(stageType, "svc", alias)}
		},
	}

	for _, alias := range []string{"bucket", "ServiceName", "Body", "__result__"} {
		for _, producerType := range []string{"aggregate", "window"} {
			for kind, consumer := range consumers {
				for sourceName, source := range numericSources {
					stages := append(source(producerType, alias), consumer(fn1("$sum", alias), "v"))
					if _, err := prepareLogJSONQuery(stages, "logjson_query"); err != nil {
						t.Errorf("%s grouped by %s as %s, %s $sum: %v", sourceName, producerType, alias, kind, err)
					}
				}
				for sourceName, source := range stringSources {
					stages := append(source(producerType, alias), consumer(fn1("$sum", alias), "v"))
					path := fmt.Sprintf("logjson_query[%d].function.$sum[0]", len(stages)-1)
					if kind == "aggregate" {
						path = fmt.Sprintf("logjson_query[%d].aggregates[0].function.$sum[0]", len(stages)-1)
					}
					t.Run(sourceName+"/"+producerType+"/"+alias+"/"+kind, func(t *testing.T) {
						_, err := prepareLogJSONQuery(stages, "logjson_query")
						requireInvalidField(t, err, fieldError{path, "string"})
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
					if _, err := prepareLogJSONQuery(stages, "logjson_query"); err != nil {
						t.Errorf("%s grouped by %s as __result__, %s %s: %v", sourceName, producerType, kind, form.op, err)
					}
				}
			}
			for sourceName, source := range stringSources {
				for _, form := range implicitOperandForms {
					stages := append(source(producerType, "__result__"), consumer(fn1(form.op, form.args...), "v"))
					path := fmt.Sprintf("logjson_query[%d].function.%s[%d]", len(stages)-1, form.op, len(form.args))
					if kind == "aggregate" {
						path = fmt.Sprintf("logjson_query[%d].aggregates[0].function.%s[%d]", len(stages)-1, form.op, len(form.args))
					}
					t.Run(sourceName+"/"+producerType+"/__result__/"+kind+"/"+form.op, func(t *testing.T) {
						_, err := prepareLogJSONQuery(stages, "logjson_query")
						requireInvalidField(t, err, fieldError{path, "string"})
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
				result, err := prepareLogJSONQuery(stages, "logjson_query")
				if err != nil {
					t.Errorf("%s grouped by %s as __result__, %s $uniq: %v", sourceName, producerType, kind, err)
					continue
				}
				last := result[len(result)-1]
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

func TestPrepareLogJSONQueryMedianNeedsNumericGuard(t *testing.T) {
	fn := fn1("$median", aggF)
	_, err := prepareLogJSONQuery([]map[string]interface{}{aggregateStage(fn, "v")}, "logjson_query")
	requireInvalidField(t, err, fieldError{"logjson_query[0].aggregates[0].function.$median[0]", "canonical anchored numeric $regex"})
	_, err = prepareLogJSONQuery([]map[string]interface{}{testCanonicalNumericFilter(aggF), aggregateStage(fn, "v")}, "logjson_query")
	if err != nil {
		t.Fatalf("unexpected error with guard: %v", err)
	}
}

func cmpFilter(op string, args ...interface{}) map[string]interface{} {
	return map[string]interface{}{"type": "filter", "query": map[string]interface{}{op: args}}
}

func TestPrepareLogJSONQueryRequiresNumericComparisonValues(t *testing.T) {
	const f = "attributes['http.status_code']"
	bad := []struct {
		op     string
		args   []interface{}
		substr string
	}{
		{"$gt", []interface{}{f, "abc"}, ""},
		{"$lt", []interface{}{f, "5 OR 1=1"}, ""},
		{"$lte", []interface{}{f, true}, ""},
		{"$gt", []interface{}{f, ""}, ""},
		{"$gte", []interface{}{"Timestamp", "2026-06-04T00:00:00Z"}, "start_time_iso"},
	}
	for _, c := range bad {
		_, err := prepareLogJSONQuery([]map[string]interface{}{cmpFilter(c.op, c.args...)}, "logjson_query")
		requireInvalidField(t, err, fieldError{"logjson_query[0].query." + c.op + "[1]", "must be a number"})
		if c.substr != "" && !strings.Contains(err.Error(), c.substr) {
			t.Errorf("%v missing %q", err, c.substr)
		}
	}
	nested := map[string]interface{}{"type": "filter", "query": map[string]interface{}{
		"$and": []interface{}{map[string]interface{}{"$gt": []interface{}{f, "abc"}}},
	}}
	_, err := prepareLogJSONQuery([]map[string]interface{}{nested}, "logjson_query")
	requireInvalidField(t, err, fieldError{"logjson_query[0].query.$and[0].$gt[1]", "must be a number"})

	for _, v := range []interface{}{"500", 500.0, "1.5", "-2", "1e3"} {
		if _, err := prepareLogJSONQuery([]map[string]interface{}{cmpFilter("$gt", f, v)}, "logjson_query"); err != nil {
			t.Errorf("value %v: unexpected error %v", v, err)
		}
	}
}
