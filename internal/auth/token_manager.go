package auth

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/constants"

	last9mcp "github.com/last9/mcp-go-sdk/mcp"
)

var (
	httpClient     *http.Client
	httpClientOnce sync.Once
)

// HTTPError is returned when an HTTP request receives a non-200 response.
// Callers can use errors.As to inspect the StatusCode directly.
type HTTPError struct {
	StatusCode int
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("unexpected status code: %d", e.StatusCode)
}

type TokenManager struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    time.Time

	// mu guards the token fields (AccessToken, ExpiresAt). It is kept as an
	// RWMutex so the hot read path can take just a read lock.
	mu sync.RWMutex

	// condMu guards refreshing and is the locker that backs refreshCond. It
	// must be a dedicated sync.Mutex (not tm.mu): refreshCond.Wait() performs
	// an implicit c.L.Unlock() followed by c.L.Lock(), and those resolve to
	// the *exclusive* Lock/Unlock of whatever Locker NewCond was given. If
	// refreshCond were bound to tm.mu, a caller holding only tm.mu.RLock()
	// would trigger a runtime fatal ("sync: Unlock of unlocked RWMutex") on
	// Wait(). Using a plain Mutex here means Wait()'s Unlock/Lock operates
	// on a lock the slow-path caller actually holds.
	condMu     sync.Mutex
	refreshing bool
	// refreshGen, guarded by condMu, counts completed refreshes: a waiter stops
	// once it changes, so it never waits out a refresh started after its own.
	refreshGen  uint64
	refreshCond *sync.Cond

	// Configuration
	refreshBuffer time.Duration
}

// ExtractOrgSlugFromToken extracts organization slug from JWT token
func ExtractOrgSlugFromToken(accessToken string) (string, error) {
	claims, err := ExtractClaimsFromToken(accessToken)
	if err != nil {
		return "", fmt.Errorf("failed to extract claims from token: %w", err)
	}

	orgSlug, ok := claims["organization_slug"].(string)
	if !ok {
		return "", errors.New("organization slug not found in token")
	}

	return orgSlug, nil
}

func ExtractClaimsFromToken(accessToken string) (map[string]interface{}, error) {
	// Split the token into parts
	parts := strings.Split(accessToken, ".")
	if len(parts) != 3 {
		return nil, errors.New("invalid JWT token format")
	}

	// Decode the payload (second part)
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("failed to decode token payload: %w", err)
	}

	// Parse the JSON payload
	var claims map[string]interface{}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, fmt.Errorf("failed to parse token claims: %w", err)
	}

	return claims, nil
}

func ExtractActionURLFromToken(accessToken string) (string, error) {
	// Extract ActionURL from token claims
	claims, err := ExtractClaimsFromToken(accessToken)
	if err != nil {
		return "", fmt.Errorf("failed to extract claims from token: %w", err)
	}

	// Get ActionURL from aud field
	aud, ok := claims["aud"].([]interface{})
	if !ok || len(aud) == 0 {
		return "", errors.New("no audience found in token claims")
	}

	// Handle case where audience already includes protocol
	audStr := aud[0].(string)
	if strings.HasPrefix(audStr, "https://") || strings.HasPrefix(audStr, "http://") {
		return audStr, nil
	}
	// Default to HTTPS if no protocol specified
	return fmt.Sprintf("https://%s", audStr), nil
}

// RefreshAccessToken gets a new access token using the refresh token
func RefreshAccessToken(ctx context.Context, client *http.Client, refreshToken string) (string, error) {
	data := map[string]string{
		"refresh_token": refreshToken,
	}

	jsonData, err := json.Marshal(data)
	if err != nil {
		return "", fmt.Errorf("failed to marshal request: %w", err)
	}
	// Extract ActionURL from token claims
	actionURL, err := ExtractActionURLFromToken(refreshToken)
	if err != nil {
		return "", fmt.Errorf("failed to extract action URL from refresh token: %w", err)
	}

	// Handle case where actionURL already includes /api path
	oauthURL := actionURL
	if strings.HasSuffix(actionURL, "/api") {
		oauthURL = strings.TrimSuffix(actionURL, "/api")
	}
	u, err := url.Parse(oauthURL + "/api/v4/oauth/access_token")
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", u.String(), bytes.NewReader(jsonData))
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set(constants.HeaderContentType, constants.HeaderContentTypeJSON)

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", &HTTPError{StatusCode: resp.StatusCode}
	}

	var result struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", fmt.Errorf("failed to decode response: %w", err)
	}

	return result.AccessToken, nil
}

func NewTokenManager(refreshToken string) (*TokenManager, error) {
	client := GetHTTPClient()
	accessToken, err := RefreshAccessToken(context.Background(), client, refreshToken)
	if err != nil {
		return nil, fmt.Errorf("failed to obtain initial access token: %w", err)
	}

	expiry, err := GetTokenExpiry(accessToken)
	if err != nil {
		return nil, fmt.Errorf("failed to parse access token expiry: %w", err)
	}

	tm := &TokenManager{
		AccessToken:   accessToken,
		RefreshToken:  refreshToken,
		ExpiresAt:     expiry,
		refreshBuffer: expiry.Sub(time.Now()) / 2, // 50% of token lifespan
	}
	tm.refreshCond = sync.NewCond(&tm.condMu)

	// background refresh goroutine
	go tm.backgroundRefresh()

	return tm, nil
}

// GetTokenExpiry extracts the expiration time from a JWT access token
func GetTokenExpiry(accessToken string) (time.Time, error) {
	claims, err := ExtractClaimsFromToken(accessToken)
	if err != nil {
		return time.Time{}, err
	}

	// Extract exp claim
	exp, ok := claims["exp"].(float64)
	if !ok {
		return time.Time{}, errors.New("no expiration time found in token")
	}

	return time.Unix(int64(exp), 0), nil
}

func (tm *TokenManager) GetAccessToken(ctx context.Context) string {
	if token, ok := RequestTokenFromContext(ctx); ok {
		return token
	}
	// Fast path: token is still within its refresh buffer. Read it under the
	// read lock and return without touching the cond.
	tm.mu.RLock()
	if time.Now().Before(tm.ExpiresAt.Add(-tm.refreshBuffer)) {
		tok := tm.AccessToken
		tm.mu.RUnlock()
		return tok
	}
	tm.mu.RUnlock()

	// Slow path: token needs refresh. refreshing and refreshCond are guarded
	// by condMu, and the cond is built on condMu, so refreshCond.Wait()'s
	// implicit Unlock/Lock operates on condMu -- a lock this goroutine holds.
	tm.condMu.Lock()
	gen := tm.refreshGen
	if !tm.refreshing {
		tm.refreshing = true
		// Other callers wait on this refresh, so it must outlive the tool call
		// that happened to start it. The HTTP client timeout still bounds it.
		go tm.refreshToken(context.WithoutCancel(ctx))
	}
	// Wake this waiter if its own context ends, so a canceled caller does not
	// stay parked until someone else's refresh finishes.
	stop := context.AfterFunc(ctx, func() {
		tm.condMu.Lock()
		tm.refreshCond.Broadcast()
		tm.condMu.Unlock()
	})
	for tm.refreshing && tm.refreshGen == gen && ctx.Err() == nil {
		tm.refreshCond.Wait()
	}
	tm.condMu.Unlock()
	stop()

	tm.mu.RLock()
	tok := tm.AccessToken
	tm.mu.RUnlock()
	return tok
}

// refreshToken performs a single OAuth refresh. It must be entered with
// tm.refreshing already set to true under condMu (the caller is responsible
// for the check-and-set, so there is no duplicate-refresh race between the
// set and the spawn). refreshToken owns clearing tm.refreshing and
// broadcasting waiters on completion.
func (tm *TokenManager) refreshToken(ctx context.Context) {
	defer func() {
		tm.condMu.Lock()
		tm.completeRefreshLocked()
		tm.condMu.Unlock()
	}()

	client := GetHTTPClient()
	newAccessToken, err := RefreshAccessToken(ctx, client, tm.RefreshToken)
	if err != nil {
		slog.Warn("access token refresh failed", "error", err)
		return
	}

	expiry, err := GetTokenExpiry(newAccessToken)
	if err != nil {
		slog.Warn("refreshed access token has no usable expiry", "error", err)
		return
	}

	tm.mu.Lock()
	tm.AccessToken = newAccessToken
	tm.ExpiresAt = expiry
	tm.mu.Unlock()
}

// completeRefreshLocked ends the in-flight refresh, successful or not, and
// wakes every waiter. The caller must hold condMu.
func (tm *TokenManager) completeRefreshLocked() {
	tm.refreshing = false
	tm.refreshGen++
	tm.refreshCond.Broadcast()
}

func (tm *TokenManager) backgroundRefresh() {
	ticker := time.NewTicker(45 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		tm.mu.RLock()
		needsRefresh := time.Now().After(tm.ExpiresAt.Add(-tm.refreshBuffer))
		tm.mu.RUnlock()

		if needsRefresh {
			tm.condMu.Lock()
			already := tm.refreshing
			if !already {
				tm.refreshing = true
			}
			tm.condMu.Unlock()
			if !already {
				tm.refreshToken(context.Background())
			}
		}
	}
}

const (
	defaultMaxIdleConns        = 100
	defaultMaxIdleConnsPerHost = 32
	defaultIdleConnTimeout     = 90 * time.Second
)

func newHTTPTransport() *http.Transport {
	var transport *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		transport = base.Clone()
	} else {
		transport = &http.Transport{}
	}
	transport.MaxIdleConns = defaultMaxIdleConns
	transport.MaxIdleConnsPerHost = defaultMaxIdleConnsPerHost
	transport.IdleConnTimeout = defaultIdleConnTimeout
	return transport
}

func GetHTTPClient() *http.Client {
	httpClientOnce.Do(func() {
		httpClient = last9mcp.WithHTTPTracing(&http.Client{
			Timeout:   constants.DefaultHTTPTimeout,
			Transport: newHTTPTransport(),
		})
	})

	return httpClient
}
