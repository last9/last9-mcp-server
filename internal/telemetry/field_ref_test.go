package telemetry

import "testing"

func TestUnwrapQuotedFieldRef(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"plain attribute", "attributes['bash_argv0']", "attributes['bash_argv0']"},
		{"double-quoted attribute", `"attributes['bash_argv0']"`, "attributes['bash_argv0']"},
		{"single-quoted attribute", `'attributes['http.status_code']'`, "attributes['http.status_code']"},
		{"backtick-quoted resource", "`resources['service.version']`", "resources['service.version']"},
		{"padded double-quoted resource", `  "resources['deployment.environment']"  `, "resources['deployment.environment']"},
		{"double-quoted top-level column", `"ServiceName"`, "ServiceName"},
		{"double-quoted inner double-quoted syntax", `"attributes["http.method"]"`, `attributes["http.method"]`},
		{"empty string", "", ""},
		{"empty quotes preserved", `""`, `""`},
		{"mismatched quotes preserved", `"attributes['foo']'`, `"attributes['foo']'`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := UnwrapQuotedFieldRef(tt.in); got != tt.want {
				t.Errorf("UnwrapQuotedFieldRef(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
