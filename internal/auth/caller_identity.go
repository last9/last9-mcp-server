package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
)

type callerIdentityKey struct{}

type CallerIdentity [sha256.Size]byte

var callerIdentitySecret = newCallerIdentitySecret()

func newCallerIdentitySecret() [sha256.Size]byte {
	var secret [sha256.Size]byte
	if _, err := rand.Read(secret[:]); err != nil {
		panic("generate caller identity secret: " + err.Error())
	}
	return secret
}

func WithCallerIdentity(ctx context.Context, token string) context.Context {
	mac := hmac.New(sha256.New, callerIdentitySecret[:])
	_, _ = mac.Write([]byte(token))
	var identity CallerIdentity
	copy(identity[:], mac.Sum(nil))
	return context.WithValue(ctx, callerIdentityKey{}, identity)
}

func CallerIdentityFromContext(ctx context.Context) (CallerIdentity, bool) {
	identity, ok := ctx.Value(callerIdentityKey{}).(CallerIdentity)
	return identity, ok
}
