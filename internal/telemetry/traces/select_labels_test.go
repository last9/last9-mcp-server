package traces

import (
	"reflect"
	"strings"
	"testing"
)

func selectPipeline(labels map[string]interface{}, before ...map[string]interface{}) []map[string]interface{} {
	return append(before, map[string]interface{}{"type": "select", "labels": labels})
}

func TestSanitizeTraceJSONQueryRejectsUnknownSelectColumns(t *testing.T) {
	for _, column := range []string{"EventsAttributes", "service_name", "SpanAttributes"} {
		t.Run(column, func(t *testing.T) {
			err := SanitizeTraceJSONQuery(selectPipeline(map[string]interface{}{"TraceId": "trace", column: "x"}))
			if err == nil {
				t.Fatal("expected rejection")
			}
			for _, want := range []string{column, "ServiceName", "attributes['", "resources['"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %q", err, want)
				}
			}
		})
	}
}

func TestSanitizeTraceJSONQueryReportsFirstUnknownSelectColumnInKeyOrder(t *testing.T) {
	labels := map[string]interface{}{"Zeta": "z", "Alpha": "a", "Mid": "m", "TraceId": "trace"}
	for i := 0; i < 20; i++ {
		err := SanitizeTraceJSONQuery(selectPipeline(labels))
		if err == nil || !strings.Contains(err.Error(), `"Alpha"`) {
			t.Fatalf("error = %v, want the first unknown column in sorted order (Alpha)", err)
		}
	}
}

func TestSanitizeTraceJSONQueryNormalizesSelectLabels(t *testing.T) {
	stages := selectPipeline(map[string]interface{}{
		"ServiceName":                  "service",
		"attributes.http.route":        "route",
		"resources['k8s.pod.name']":    "pod",
		"events['exception.type']":     "exception",
		"resource.deployment.env.name": "env",
	})
	if err := SanitizeTraceJSONQuery(stages); err != nil {
		t.Fatalf("SanitizeTraceJSONQuery error = %v", err)
	}
	want := map[string]interface{}{
		"ServiceName":                      "service",
		"attributes['http.route']":         "route",
		"resources['k8s.pod.name']":        "pod",
		"events['exception.type']":         "exception",
		"resources['deployment.env.name']": "env",
	}
	if got := stages[0]["labels"]; !reflect.DeepEqual(got, want) {
		t.Errorf("labels = %v, want %v", got, want)
	}
}

func TestSanitizeTraceJSONQueryRejectsDoubleQuotedSelectLabel(t *testing.T) {
	err := SanitizeTraceJSONQuery(selectPipeline(map[string]interface{}{`attributes["http.route"]`: "route"}))
	if err == nil || !strings.Contains(err.Error(), "single quotes") {
		t.Fatalf("error = %v, want single-quote guidance", err)
	}
}

func TestSanitizeTraceJSONQueryAllowsSelectOfEarlierAliases(t *testing.T) {
	for name, stage := range map[string]map[string]interface{}{
		"aggregate": {"type": "aggregate", "aggregates": []interface{}{
			map[string]interface{}{"function": map[string]interface{}{"$count": []interface{}{}}, "as": "span_count"},
		}, "groupby": map[string]interface{}{"ServiceName": "svc"}},
		"select": {"type": "select", "labels": map[string]interface{}{"ServiceName": "svc"}},
	} {
		t.Run(name, func(t *testing.T) {
			stages := selectPipeline(map[string]interface{}{"span_count": "count", "svc": "service"}, stage)
			if err := SanitizeTraceJSONQuery(stages); err != nil {
				t.Fatalf("SanitizeTraceJSONQuery error = %v", err)
			}
		})
	}
}
