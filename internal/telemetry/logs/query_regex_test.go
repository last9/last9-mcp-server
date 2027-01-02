package logs

import (
	"strings"
	"testing"
)

func TestPrepareLogJSONQueryRejectsNonRE2Patterns(t *testing.T) {
	cases := []struct {
		name  string
		stage map[string]interface{}
		path  string
	}{
		{
			name: "filter $regex lookahead",
			stage: map[string]interface{}{
				"type":  "filter",
				"query": map[string]interface{}{"$and": []interface{}{map[string]interface{}{"$regex": []interface{}{"Body", `^(?!health).*`}}}},
			},
			path: "logjson_query[0].query.$and[0].$regex[1]",
		},
		{
			name: "filter $inotregex lookbehind",
			stage: map[string]interface{}{
				"type":  "filter",
				"query": map[string]interface{}{"$inotregex": []interface{}{"Body", `(?<=user=)\w+`}},
			},
			path: "logjson_query[0].query.$inotregex[1]",
		},
		{
			name: "parse regexp backreference",
			stage: map[string]interface{}{
				"type":    "parse",
				"parser":  "regexp",
				"field":   "Body",
				"pattern": `(?P<word>\w+)\s+\1`,
			},
			path: "logjson_query[0].pattern",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := prepareLogJSONQuery([]map[string]interface{}{tc.stage}, "")
			if err == nil {
				t.Fatal("expected a non-RE2 pattern to be rejected before any upstream call")
			}
			for _, want := range []string{tc.path, "RE2"} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error %q missing %q", err, want)
				}
			}
		})
	}
}

func TestPrepareLogJSONQueryAcceptsRE2Patterns(t *testing.T) {
	_, err := prepareLogJSONQuery([]map[string]interface{}{
		{"type": "parse", "parser": "regexp", "field": "Body", "pattern": `status=(?P<status>\d{3})`},
		{"type": "filter", "query": map[string]interface{}{"$and": []interface{}{
			map[string]interface{}{"$regex": []interface{}{"attributes['status']", `^5[0-9]{2}$`}},
			map[string]interface{}{"$iregex": []interface{}{"Body", `(?i)timeout|refused`}},
		}}},
	}, "")
	if err != nil {
		t.Fatalf("valid RE2 patterns rejected: %v", err)
	}
}

func regexpParseStage(labels map[string]interface{}) []map[string]interface{} {
	stage := map[string]interface{}{"type": "parse", "parser": "regexp", "pattern": `cid=(?P<cid>\S+) user=(?P<user>\S+)`}
	if labels != nil {
		stage["labels"] = labels
	}
	return []map[string]interface{}{stage}
}

func TestPrepareLogJSONQueryDropsRedundantRegexpLabels(t *testing.T) {
	stages := regexpParseStage(map[string]interface{}{"cid": "cid", "user": "user"})
	got, err := prepareLogJSONQuery(stages, "logjson_query")
	if err != nil {
		t.Fatalf("prepareLogJSONQuery error = %v", err)
	}
	if _, ok := got[0]["labels"]; ok {
		t.Errorf("labels = %v, want dropped", got[0]["labels"])
	}
	if _, ok := stages[0]["labels"]; !ok {
		t.Error("caller's stage was mutated")
	}
}

func TestPrepareLogJSONQueryKeepsPositionalRegexpLabels(t *testing.T) {
	labels := map[string]interface{}{"$1": "cid"}
	got, err := prepareLogJSONQuery(regexpParseStage(labels), "logjson_query")
	if err != nil {
		t.Fatalf("prepareLogJSONQuery error = %v", err)
	}
	if got[0]["labels"].(map[string]interface{})["$1"] != "cid" {
		t.Errorf("labels = %v, want $1 kept", got[0]["labels"])
	}
}

func TestPrepareLogJSONQueryReportsFirstInvalidRegexpLabelInKeyOrder(t *testing.T) {
	labels := map[string]interface{}{"$c": "c", "$a": "a", "$b": "b", "$1": "one"}
	for i := 0; i < 20; i++ {
		_, err := prepareLogJSONQuery(regexpParseStage(labels), "logjson_query")
		if err == nil || !strings.Contains(err.Error(), `"$a"`) {
			t.Fatalf("error = %v, want the first invalid key in sorted order ($a)", err)
		}
	}
}

func TestPrepareLogJSONQueryRejectsUnusableRegexpLabels(t *testing.T) {
	cases := map[string]map[string]interface{}{
		"unknown capture": {"tenant": "tenant"},
		"rename":          {"cid": "customer_id"},
		"mixed":           {"cid": "cid", "$2": "user"},
		"bad positional":  {"$c id": "cid"},
		"zero group":      {"$0": "cid"},
		"named key":       {"$cid": "cid"},
		"leading zero":    {"$01": "cid"},
		"empty key":       {"": "cid"},
		"empty beside $1": {"": "cid", "$1": "pid"},
	}
	for name, labels := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := prepareLogJSONQuery(regexpParseStage(labels), "logjson_query")
			if err == nil || !strings.Contains(err.Error(), "omit labels") {
				t.Fatalf("error = %v, want guidance to omit labels", err)
			}
		})
	}
}
