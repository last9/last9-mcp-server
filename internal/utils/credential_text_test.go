package utils

import "testing"

func TestRedactCredentialText(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "bearer", input: "Authorization: Bearer abc.def", want: "Authorization: [REDACTED]"},
		{name: "basic", input: "Authorization: Basic dXNlcjpwYXNz", want: "Authorization: [REDACTED]"},
		{name: "quoted", input: `password: "secret phrase!?"`, want: "password: [REDACTED]"},
		{name: "unquoted", input: "client.api_key=secret next", want: "client.api_key=[REDACTED] next"},
		{name: "unquoted accented", input: "password=pàss123 next", want: "password=[REDACTED] next"},
		{name: "unquoted CJK", input: "api_key=秘密123 next", want: "api_key=[REDACTED] next"},
		{name: "escaped quote", input: `api_key="escaped \"secret\" value"`, want: "api_key=[REDACTED]"},
		{name: "escaped delimiters", input: `password=\"dummy one two\"`, want: "password=[REDACTED]"},
		{name: "escaped JSON", input: `{\"password\":\"mcp-qa-credential\"}`, want: `{\"password\":[REDACTED]}`},
		{name: "bare basic", input: "Basic dXNlcjpwYXNzMQ==", want: "Basic [REDACTED]"},
		{name: "tab-separated bare bearer", input: "bearer\tsk-live-9f8e7d6c", want: "bearer\t[REDACTED]"},
		{name: "newline-separated bare basic", input: "Basic\ndXNlcjpwYXNzMQ==", want: "Basic\n[REDACTED]"},
		{name: "lowercase bare bearer", input: "header bearer sk-live-9f8e7d6c sent", want: "header bearer [REDACTED] sent"},
		{name: "non-ASCII bare bearer", input: "Bearer qa-dümmy-ünï-12345678", want: "Bearer [REDACTED]"},
		{name: "uppercase bare bearer", input: "BEARER eyJhbGciOiJIUzI1NiJ9.payload.signature", want: "BEARER [REDACTED]"},
		{name: "bearer prose", input: "the bearer of news basic idea", want: "the bearer of news basic idea"},
		{name: "newline-separated basic prose", input: "the Basic\nconfiguration remains", want: "the Basic\nconfiguration remains"},
		{name: "basic prose", input: "Basic authentication failed; basic configuration invalid", want: "Basic authentication failed; basic configuration invalid"},
		{name: "safe", input: "monkey=kept max_tokens=kept", want: "monkey=kept max_tokens=kept"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RedactCredentialText(tt.input, "[REDACTED]"); got != tt.want {
				t.Fatalf("RedactCredentialText() = %q, want %q", got, tt.want)
			}
		})
	}
}
