package auth

import (
	"context"
	"crypto/sha256"
	"testing"
)

func TestCallerIdentityIsStableAndCallerSpecific(t *testing.T) {
	first, ok := CallerIdentityFromContext(WithCallerIdentity(context.Background(), "caller-a"))
	if !ok {
		t.Fatal("caller identity missing")
	}
	again, _ := CallerIdentityFromContext(WithCallerIdentity(context.Background(), "caller-a"))
	other, _ := CallerIdentityFromContext(WithCallerIdentity(context.Background(), "caller-b"))
	if first != again {
		t.Fatal("same caller produced different identities")
	}
	if first == other {
		t.Fatal("different callers produced the same identity")
	}
}

// An unkeyed or fixed-key hash would let anyone who sees an identity link it
// to a token, and would make identities match across processes.
func TestCallerIdentityIsKeyedByProcessSecret(t *testing.T) {
	original := callerIdentitySecret
	t.Cleanup(func() { callerIdentitySecret = original })
	first, _ := CallerIdentityFromContext(WithCallerIdentity(context.Background(), "caller-a"))
	if first == CallerIdentity(sha256.Sum256([]byte("caller-a"))) {
		t.Fatal("caller identity is an unkeyed SHA-256 of the token")
	}
	callerIdentitySecret = newCallerIdentitySecret()
	rekeyed, _ := CallerIdentityFromContext(WithCallerIdentity(context.Background(), "caller-a"))
	if first == rekeyed {
		t.Fatal("caller identity does not depend on the process secret")
	}
}
