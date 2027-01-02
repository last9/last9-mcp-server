package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

const ServerOwner = "server"

func OwnerFromContext(ctx context.Context) (string, error) {
	token, ok := RequestTokenFromContext(ctx)
	if !ok {
		return ServerOwner, nil
	}
	return OwnerFromToken(token)
}

func OwnerFromToken(token string) (string, error) {
	claims, err := ExtractClaimsFromToken(token)
	if err != nil {
		return "", err
	}
	issuer, err := requiredStringClaim(claims, "iss")
	if err != nil {
		return "", err
	}
	organization, err := requiredStringClaim(claims, "organization_slug")
	if err != nil {
		return "", err
	}
	email, err := requiredStringClaim(claims, "email")
	if err != nil {
		return "", err
	}
	return hashLengthPrefixed(issuer, organization, strings.ToLower(email)), nil
}

func requiredStringClaim(claims map[string]interface{}, name string) (string, error) {
	raw, _ := claims[name].(string)
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", fmt.Errorf("token has no %s claim", name)
	}
	return value, nil
}

func hashLengthPrefixed(fields ...string) string {
	hash := sha256.New()
	for _, field := range fields {
		_, _ = fmt.Fprintf(hash, "%d:%s\x00", len(field), field)
	}
	return hex.EncodeToString(hash.Sum(nil))
}
