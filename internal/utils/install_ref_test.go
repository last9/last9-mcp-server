package utils

import (
	"strings"
	"testing"
)

func TestNormalizeInstallRef(t *testing.T) {
	ok := strings.Repeat("a", maxInstallRefRunes)
	for _, tc := range []struct {
		in, want string
	}{
		{"", ""},
		{"  cursor-marketplace  ", "cursor-marketplace"},
		{"gemini-ext", "gemini-ext"},
		{"launch.x", "launch.x"},
		{"a+b_c.d-e", "a+b_c.d-e"},
		{"bad/ref", ""},
		{"has space", ""},
		{"../../etc", ""},
		{string([]byte{0xff}), ""},
		{ok + "x", ""},
		{ok, ok},
	} {
		if got := NormalizeInstallRef(tc.in); got != tc.want {
			t.Errorf("NormalizeInstallRef(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestWithInstallRefIgnoresInvalid(t *testing.T) {
	ctx := WithInstallRef(t.Context(), "bad/ref")
	if got := InstallRefFromContext(ctx); got != "" {
		t.Fatalf("got %q, want empty", got)
	}
	ctx = WithInstallRef(t.Context(), "docker")
	if got := InstallRefFromContext(ctx); got != "docker" {
		t.Fatalf("got %q, want docker", got)
	}
}
