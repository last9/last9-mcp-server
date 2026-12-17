package rum

import (
	"fmt"
	"strings"
)

// vital thresholds follow web.dev's Core Web Vitals: good at or below good,
// poor above poor, rated at the 75th percentile.
type vital struct {
	key        string
	span       string
	attr       string
	startType  string
	unit       string
	good, poor float64
}

var vitals = []vital{
	{key: "lcp", span: "Web Vital - LCP", unit: "ms", good: 2500, poor: 4000},
	{key: "inp", span: "Web Vital - INP", unit: "ms", good: 200, poor: 500},
	{key: "cls", span: "Web Vital - CLS", unit: "score", good: 0.1, poor: 0.25},
	{key: "fcp", span: "Web Vital - FCP", unit: "ms", good: 1800, poor: 3000},
	{key: "ttfb", span: "Web Vital - TTFB", unit: "ms", good: 800, poor: 1800},
}

var mobileVitals = []vital{
	{key: "app_start_cold", span: "AppStart", attr: fieldStartDuration, startType: "cold", unit: "ms", good: 2000, poor: 5000},
	{key: "app_start_warm", span: "AppStart", attr: fieldStartDuration, startType: "warm", unit: "ms", good: 1000, poor: 2000},
	{key: "app_start_hot", span: "AppStart", attr: fieldStartDuration, startType: "hot", unit: "ms", good: 500, poor: 1000},
	{key: "ttid", span: "View", attr: fieldViewTTID, unit: "ms", good: 500, poor: 1500},
	{key: "ttfd", span: "View", attr: fieldViewTTFD, unit: "ms", good: 1000, poor: 3000},
}

func vitalByKey(key string) (vital, bool) {
	normalized := strings.ToLower(strings.TrimSpace(key))
	for _, list := range [][]vital{vitals, mobileVitals} {
		for _, v := range list {
			if v.key == normalized {
				return v, true
			}
		}
	}
	return vital{}, false
}

func vitalBySpan(span string) (vital, bool) {
	for _, v := range vitals {
		if v.span == span {
			return v, true
		}
	}
	return vital{}, false
}

func (v vital) valueField() string {
	if v.attr != "" {
		return v.attr
	}
	return fmt.Sprintf("attributes['web_vital.%s.value']", v.key)
}

func (v vital) isMobile() bool { return v.attr != "" }

func appStartVitalKey(startType string) string {
	switch strings.ToLower(strings.TrimSpace(startType)) {
	case "cold":
		return "app_start_cold"
	case "warm":
		return "app_start_warm"
	case "hot":
		return "app_start_hot"
	}
	return ""
}

func (v vital) rate(p75 float64) string {
	switch {
	case p75 <= v.good:
		return "good"
	case p75 <= v.poor:
		return "needs-improvement"
	default:
		return "poor"
	}
}

func (v vital) places() int {
	if v.unit == "score" {
		return 3
	}
	return 0
}

// sampleValue drops non-numeric values and samples of 100,000 or more: live
// data holds LCP samples of minutes to hours, which swamp per-route p75s.
const sampleValue = "^([0-9]{1,5}([.][0-9]*)?|[0-9]+([.][0-9]+)?[eE]-[0-9]+)$"

// vitalSpans matches every vital's span; each span sets only its own value
// attribute, so concatenating them yields that one value.
func vitalSpansFilter() cond {
	names := make([]string, len(vitals))
	for i, v := range vitals {
		names[i] = strings.TrimPrefix(v.span, "Web Vital - ")
	}
	return re("SpanName", "^Web Vital - ("+strings.Join(names, "|")+")$")
}

func vitalValueStages() []map[string]any {
	fields := make([]any, len(vitals))
	for i, v := range vitals {
		fields[i] = v.valueField()
	}
	return []map[string]any{
		{"type": "transform", "transforms": []any{map[string]any{"function": cond{"$concat": fields}, "as": []any{"vital_value"}}}},
		filterStage([]cond{re("attributes['vital_value']", sampleValue)}),
	}
}

const vitalValueField = "attributes['vital_value']"

type vitalStat struct {
	Vital     string   `json:"vital"`
	Unit      string   `json:"unit"`
	P75       float64  `json:"p75"`
	Rating    string   `json:"rating"`
	Samples   int      `json:"samples"`
	PrevP75   *float64 `json:"previous_p75,omitempty"`
	ChangePct *float64 `json:"change_pct,omitempty"`
}
