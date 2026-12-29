package utils

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	InstallRefHeader   = "X-Last9-Ref"
	InstallRefQuery    = "ref"
	maxInstallRefRunes = 64
)

type installRefKey struct{}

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

func WithInstallRef(ctx context.Context, ref string) context.Context {
	ref = NormalizeInstallRef(ref)
	if ref == "" {
		return ctx
	}
	return context.WithValue(ctx, installRefKey{}, ref)
}

func InstallRefFromContext(ctx context.Context) string {
	ref, _ := ctx.Value(installRefKey{}).(string)
	return ref
}
