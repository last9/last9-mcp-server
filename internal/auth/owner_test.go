package auth

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

func ownerClaims(changes map[string]any) map[string]any {
	claims := map[string]any{
		"iss":               "last9.io",
		"organization_slug": "acme",
		"email":             "asha@example.test",
	}
	maps.Copy(claims, changes)
	return claims
}

func ownerToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal claims: %v", err)
	}
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func mustOwner(t *testing.T, claims map[string]any) string {
	t.Helper()
	owner, err := OwnerFromToken(ownerToken(t, claims))
	if err != nil {
		t.Fatalf("OwnerFromToken() error = %v", err)
	}
	return owner
}

func TestOwnerFromTokenSamePerson(t *testing.T) {
	base := mustOwner(t, ownerClaims(nil))
	if decoded, err := hex.DecodeString(base); err != nil || len(decoded) != 32 {
		t.Fatalf("OwnerFromToken() = %q, want a hex SHA-256", base)
	}

	cases := map[string]map[string]any{
		"refreshed token":       {"exp": 2000000000, "iat": 1900000000, "jti": "j-2"},
		"first refresh token":   {"refresh_token_id": "rt-1"},
		"second refresh token":  {"refresh_token_id": "rt-2"},
		"shared subject":        {"sub": "shared-subject"},
		"gateway token":         {"token_id": "t-1", "properties": map[string]any{"source": "gateway"}},
		"read-only token":       {"scopes": []string{"read"}},
		"email case and space":  {"email": " Asha@Example.TEST "},
		"issuer and org spaces": {"iss": " last9.io ", "organization_slug": " acme "},
	}
	for name, changes := range cases {
		t.Run(name, func(t *testing.T) {
			if owner := mustOwner(t, ownerClaims(changes)); owner != base {
				t.Fatalf("OwnerFromToken() = %q, want %q", owner, base)
			}
		})
	}
}

func TestOwnerFromTokenDifferentOwners(t *testing.T) {
	cases := map[string]map[string]any{
		"base":           nil,
		"another user":   {"sub": "shared-subject", "email": "ravi@example.test"},
		"another org":    {"organization_slug": "globex"},
		"another issuer": {"iss": "other.example"},
		"service key 1":  {"email": "service-one@example.test"},
		"service key 2":  {"email": "service-two@example.test"},
		"shifted fields": {"iss": "last9.ioa", "organization_slug": "cme"},
	}
	seen := map[string]string{}
	for name, changes := range cases {
		owner := mustOwner(t, ownerClaims(changes))
		if other, ok := seen[owner]; ok {
			t.Fatalf("%q and %q have the same owner", name, other)
		}
		seen[owner] = name
	}
}

func TestOwnerFromTokenMissingClaim(t *testing.T) {
	for _, claim := range []string{"iss", "organization_slug", "email"} {
		absent := ownerClaims(nil)
		delete(absent, claim)
		cases := map[string]map[string]any{
			"absent": absent,
			"blank":  ownerClaims(map[string]any{claim: "  "}),
			"number": ownerClaims(map[string]any{claim: 42}),
		}
		for name, claims := range cases {
			t.Run(claim+" "+name, func(t *testing.T) {
				owner, err := OwnerFromToken(ownerToken(t, claims))
				if owner != "" || err == nil || err.Error() != "token has no "+claim+" claim" {
					t.Fatalf("OwnerFromToken() = %q, %v", owner, err)
				}
			})
		}
	}
}

func TestOwnerFromTokenMalformed(t *testing.T) {
	owner, err := OwnerFromToken("not-a-jwt")
	if owner != "" || err == nil || strings.Contains(err.Error(), "not-a-jwt") {
		t.Fatalf("OwnerFromToken() = %q, %v", owner, err)
	}
}

func TestOwnerFromContext(t *testing.T) {
	token := ownerToken(t, ownerClaims(nil))
	noEmail := ownerClaims(nil)
	delete(noEmail, "email")
	background := context.Background()

	cases := map[string]struct {
		ctx       context.Context
		wantOwner string
		wantError string
	}{
		"no token":           {ctx: background, wantOwner: ServerOwner},
		"verified token":     {ctx: WithRequestToken(background, token), wantOwner: mustOwner(t, ownerClaims(nil))},
		"unverified token":   {ctx: WithCallerIdentity(background, token), wantOwner: ServerOwner},
		"verified, no email": {ctx: WithRequestToken(background, ownerToken(t, noEmail)), wantError: "token has no email claim"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			owner, err := OwnerFromContext(tc.ctx)
			gotError := ""
			if err != nil {
				gotError = err.Error()
			}
			if owner != tc.wantOwner || gotError != tc.wantError {
				t.Fatalf("OwnerFromContext() = %q, %q, want %q, %q", owner, gotError, tc.wantOwner, tc.wantError)
			}
		})
	}
}
