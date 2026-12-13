package auth

import (
	"context"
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
