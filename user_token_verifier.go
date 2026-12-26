package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"sync"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/last9api"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

const (
	// userTokenVerifyTTL bounds how long a verified token is trusted without
	// asking the API again, so a revoked token stops working within it.
	userTokenVerifyTTL = time.Minute
	// userTokenVerifyTimeout bounds the verification call; the caller waits.
	userTokenVerifyTimeout = 10 * time.Second
	// maxVerifiedUserTokens caps the cache (~100 B per entry); past it,
	// tokens are still verified, just not cached.
	maxVerifiedUserTokens = 10_000
	// userTokenSweepInterval rate-limits full-map expiry sweeps so bursts of
	// unique tokens stay O(1) instead of rescanning up to limit entries per miss.
	userTokenSweepInterval = time.Minute
)

// Unsigned claims cannot authenticate a token: verify it with the API before
// serving startup-cached data that makes no API call. Cache successes by hash
// rather than retaining the token.
type userTokenVerifier struct {
	check func(ctx context.Context, token string) error
	now   func() time.Time
	limit int

	mu        sync.Mutex
	entries   map[[sha256.Size]byte]*tokenVerification
	lastSweep time.Time
}

// tokenVerification is one cache entry; ready closes once result and expires
// are set, so concurrent callers for a token share one check.
type tokenVerification struct {
	ready   chan struct{}
	result  string
	expires time.Time
}

func newUserTokenVerifier(check func(ctx context.Context, token string) error) *userTokenVerifier {
	return &userTokenVerifier{
		check:   check,
		now:     time.Now,
		limit:   maxVerifiedUserTokens,
		entries: map[[sha256.Size]byte]*tokenVerification{},
	}
}

// apiUserTokenCheck verifies a token with an org-scoped read of the
// datasources the startup cache is built from, sent as that token.
func apiUserTokenCheck(cfg models.Config) func(context.Context, string) error {
	httpClient := *auth.GetHTTPClient()
	httpClient.Timeout = userTokenVerifyTimeout
	client := last9api.NewClient(&httpClient, cfg)
	return func(ctx context.Context, token string) error {
		req := last9api.Request{Method: http.MethodGet, Path: constants.EndpointDatasources}
		return client.Do(auth.WithRequestToken(ctx, token), "verify user token", req, nil)
	}
}

func userTokenKey(token string) [sha256.Size]byte {
	return sha256.Sum256([]byte(token))
}

// verify returns "ok" when the API accepts token, "unauthorized" when it
// refuses it (400/401/403), and "verify_failed" when it could not tell. A success
// is cached until min(exp, now+userTokenVerifyTTL); failures are not cached.
func (v *userTokenVerifier) verify(ctx context.Context, token string, exp time.Time) string {
	key := userTokenKey(token)
	v.mu.Lock()
	entry := v.entries[key]
	if entry != nil && entry.expired(v.now()) {
		delete(v.entries, key)
		entry = nil
	}
	leader := entry == nil
	if leader {
		entry = &tokenVerification{ready: make(chan struct{})}
		v.entries[key] = entry
	}
	v.mu.Unlock()

	if leader {
		v.run(key, entry, token, exp)
	}
	select {
	case <-entry.ready:
		return entry.result
	case <-ctx.Done():
		return "verify_failed"
	}
}

// run performs the check outside the lock. It ignores the caller's
// cancellation so one caller going away never fails others waiting on it.
func (v *userTokenVerifier) run(key [sha256.Size]byte, entry *tokenVerification, token string, exp time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), userTokenVerifyTimeout)
	defer cancel()
	result := classifyUserTokenCheck(v.check(ctx, token))

	v.mu.Lock()
	entry.result = result
	if result == "ok" {
		now := v.now()
		entry.expires = now.Add(userTokenVerifyTTL)
		if exp.Before(entry.expires) {
			entry.expires = exp
		}
		if v.lastSweep.IsZero() {
			v.lastSweep = now
		} else if !now.Before(v.lastSweep.Add(userTokenSweepInterval)) {
			v.sweep(now)
			v.lastSweep = now
		}
		if len(v.entries) > v.limit {
			delete(v.entries, key)
		}
	} else {
		delete(v.entries, key)
	}
	v.mu.Unlock()
	close(entry.ready)
}

// sweep drops expired entries; callers hold mu.
func (v *userTokenVerifier) sweep(now time.Time) {
	for key, entry := range v.entries {
		if entry.expired(now) {
			delete(v.entries, key)
		}
	}
}

// expired reports whether a settled entry is past its expiry; pending
// entries never are. Callers hold mu, which orders the read of expires.
func (e *tokenVerification) expired(now time.Time) bool {
	select {
	case <-e.ready:
		return !now.Before(e.expires)
	default:
		return false
	}
}

func classifyUserTokenCheck(err error) string {
	var upstream *utils.UpstreamHTTPError
	switch {
	case err == nil:
		return "ok"
	case errors.As(err, &upstream) && (upstream.StatusCode == http.StatusBadRequest ||
		upstream.StatusCode == http.StatusUnauthorized || upstream.StatusCode == http.StatusForbidden):
		// The API answers 400 to an access token it cannot validate (bad
		// signature, wrong issuer, revoked); the verify read sends no input of
		// its own, so a 400 here can only be about the token.
		return "unauthorized"
	default:
		return "verify_failed"
	}
}
