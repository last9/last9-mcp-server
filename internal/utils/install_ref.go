package utils

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// InstallRefHeader is the HTTP header that carries an install surface when
	// a client or gateway cannot keep ?ref= on the MCP URL.
	InstallRefHeader = "X-Last9-Ref"
	// InstallRefQuery is the preferred install-attribution query parameter.
	InstallRefQuery = "ref"
	maxInstallRefRunes = 64
)

type installRefKey struct{}

// NormalizeInstallRef returns a bounded install surface name, or "" when raw is
// absent or not a safe surface token (letters, digits, . _ + -).
func NormalizeInstallRef(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !utf8.ValidString(raw) {
		return ""
	}
	if utf8.RuneCountInString(raw) > maxInstallRefRunes {
		return ""
	}
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '_' || r == '+' || r == '-' {
			continue
		}
		return ""
	}
	return raw
}

// WithInstallRef attaches a normalized install ref to ctx. Empty ref leaves ctx unchanged.
func WithInstallRef(ctx context.Context, ref string) context.Context {
	ref = NormalizeInstallRef(ref)
	if ref == "" {
		return ctx
	}
	return context.WithValue(ctx, installRefKey{}, ref)
}

// InstallRefFromContext returns the install ref attached to ctx, if any.
func InstallRefFromContext(ctx context.Context) string {
	ref, _ := ctx.Value(installRefKey{}).(string)
	return ref
}
