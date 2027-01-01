package logindex

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/constants"
	"last9-mcp/internal/last9api"
	apilogs "last9-mcp/internal/last9api/logs"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"golang.org/x/sync/singleflight"
)

const (
	physicalPrefix       = "physical_index:"
	rehydrationPrefix    = "rehydration_index:"
	physicalIDPrefix     = "physical:"
	rehydrationIDPrefix  = "rehydration:"
	indexCacheTTL        = 60 * time.Second
	maxIndexCacheEntries = 256
)

type indexCacheKey struct {
	apiBaseURL     string
	region         string
	orgSlug        string
	kind           kind
	tokenHash      [sha256.Size]byte
	callerIdentity auth.CallerIdentity
	hasCaller      bool
}

// singleflightKey keeps refreshes apart from plain fetches: a plain flight may
// be answered from the very cache entry a refresh is meant to replace.
func (k indexCacheKey) singleflightKey(refresh bool) string {
	return fmt.Sprintf("%d:%s|%d:%s|%d:%s|%s|%x|%x|%t|%t",
		len(k.apiBaseURL), k.apiBaseURL,
		len(k.region), k.region,
		len(k.orgSlug), k.orgSlug,
		k.kind, k.tokenHash, k.callerIdentity, k.hasCaller, refresh)
}

type cachedIndexes struct {
	physical    []apilogs.PhysicalIndex
	rehydration []apilogs.RehydrationIndex
	expiresAt   time.Time
}

type indexCache struct {
	mu      sync.Mutex
	entries map[indexCacheKey]cachedIndexes
	group   singleflight.Group
}

var (
	cacheNow = time.Now
	// indexFetchTimeout bounds the shared fetch, which outlives any single
	// caller's context, so a hung upstream cannot pin every waiter forever.
	indexFetchTimeout = constants.DefaultHTTPTimeout
	defaultIndexCache = newIndexCache()
)

func newIndexCache() *indexCache {
	return &indexCache{entries: make(map[indexCacheKey]cachedIndexes)}
}

// ResetCache drops every cached index list. Tests in other packages call it so
// each test sees its own upstream lookups instead of another test's entries.
func ResetCache() {
	c := defaultIndexCache
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}

func makeIndexCacheKey(ctx context.Context, cfg models.Config, k kind) (indexCacheKey, bool) {
	if strings.TrimSpace(cfg.APIBaseURL) == "" || strings.TrimSpace(cfg.Region) == "" || cfg.TokenManager == nil {
		return indexCacheKey{}, false
	}
	token := strings.TrimSpace(cfg.TokenManager.GetAccessToken(ctx))
	if token == "" {
		return indexCacheKey{}, false
	}
	key := indexCacheKey{
		apiBaseURL: cfg.APIBaseURL,
		region:     cfg.Region,
		orgSlug:    cfg.OrgSlug,
		kind:       k,
		tokenHash:  sha256.Sum256([]byte(token)),
	}
	if identity, ok := auth.CallerIdentityFromContext(ctx); ok {
		key.callerIdentity = identity
		key.hasCaller = true
	}
	return key, true
}

func (c *indexCache) get(key indexCacheKey) (cachedIndexes, bool) {
	now := cacheNow()
	c.mu.Lock()
	entry, ok := c.entries[key]
	if ok && !now.Before(entry.expiresAt) {
		delete(c.entries, key)
		ok = false
	}
	c.mu.Unlock()
	return entry, ok
}

func (c *indexCache) set(key indexCacheKey, entry cachedIndexes) {
	now := cacheNow()
	entry.expiresAt = now.Add(indexCacheTTL)
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; !exists && len(c.entries) >= maxIndexCacheEntries {
		var oldestKey indexCacheKey
		var oldestExpiry time.Time
		for k, v := range c.entries {
			if !now.Before(v.expiresAt) {
				delete(c.entries, k)
				continue
			}
			if oldestExpiry.IsZero() || v.expiresAt.Before(oldestExpiry) {
				oldestKey, oldestExpiry = k, v.expiresAt
			}
		}
		if len(c.entries) >= maxIndexCacheEntries && !oldestExpiry.IsZero() {
			delete(c.entries, oldestKey)
		}
	}
	c.entries[key] = entry
}

// fetch serves cached lists only when usable accepts them. A list lacking the
// wanted index, or holding it mid-rehydration, may be stale, so it is refetched:
// an index created or rehydrated within the TTL resolves at once.
func (c *indexCache) fetch(
	ctx context.Context, cfg models.Config, k kind,
	load func(context.Context) (cachedIndexes, error),
	usable func(cachedIndexes) bool,
) (cachedIndexes, error) {
	key, cacheable := makeIndexCacheKey(ctx, cfg, k)
	if !cacheable {
		return load(ctx)
	}
	refresh := false
	if entry, ok := c.get(key); ok {
		if usable(entry) {
			return entry, nil
		}
		refresh = true
	}
	entry, led, err := c.fetchShared(ctx, key, refresh, load)
	// A joined caller shares only success: after the leader's transient failure
	// it fetches once more, so one blip fails one lookup, not all coalesced onto
	// it. A 404 or the shared deadline would only repeat, so those are final.
	if err != nil && !led && ctx.Err() == nil && !isNotFound(err) && !errors.Is(err, context.DeadlineExceeded) {
		entry, _, err = c.fetchShared(ctx, key, refresh, load)
	}
	return entry, err
}

// fetchShared joins the in-flight fetch for key, reporting whether this caller
// led it. Unless refresh is set, the leader first rechecks the cache, which an
// earlier flight may have filled.
func (c *indexCache) fetchShared(
	ctx context.Context, key indexCacheKey, refresh bool,
	load func(context.Context) (cachedIndexes, error),
) (cachedIndexes, bool, error) {
	if err := ctx.Err(); err != nil {
		return cachedIndexes{}, false, err
	}
	led := false
	ch := c.group.DoChan(key.singleflightKey(refresh), func() (any, error) {
		led = true
		if entry, ok := c.get(key); ok && !refresh {
			return entry, nil
		}
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), indexFetchTimeout)
		defer cancel()
		entry, err := load(fetchCtx)
		if err != nil {
			return nil, err
		}
		c.set(key, entry)
		return entry, nil
	})
	select {
	case <-ctx.Done():
		return cachedIndexes{}, false, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return cachedIndexes{}, led, res.Err
		}
		return res.Val.(cachedIndexes), led, nil
	}
}

// listPhysicalIndexes returns the physical index list, refetching a cached one
// in which found reports the wanted index missing.
func listPhysicalIndexes(
	ctx context.Context, client *http.Client, cfg models.Config,
	found func([]apilogs.PhysicalIndex) bool,
) ([]apilogs.PhysicalIndex, error) {
	entry, err := defaultIndexCache.fetch(ctx, cfg, kindPhysical, func(fetchCtx context.Context) (cachedIndexes, error) {
		items, err := apilogs.ListPhysicalIndexes(fetchCtx, last9api.NewClient(client, cfg))
		if err != nil {
			return cachedIndexes{}, err
		}
		return cachedIndexes{physical: items}, nil
	}, func(entry cachedIndexes) bool { return found(entry.physical) })
	return entry.physical, err
}

// listRehydrationIndexes returns the rehydration index list, refetching a cached
// one in which ready reports the wanted index missing or not yet queryable.
func listRehydrationIndexes(
	ctx context.Context, client *http.Client, cfg models.Config,
	ready func([]apilogs.RehydrationIndex) bool,
) ([]apilogs.RehydrationIndex, error) {
	entry, err := defaultIndexCache.fetch(ctx, cfg, kindRehydration, func(fetchCtx context.Context) (cachedIndexes, error) {
		items, err := apilogs.ListRehydrationIndexes(fetchCtx, last9api.NewClient(client, cfg))
		if err != nil {
			return cachedIndexes{}, err
		}
		return cachedIndexes{rehydration: items}, nil
	}, func(entry cachedIndexes) bool { return ready(entry.rehydration) })
	return entry.rehydration, err
}

type kind string

const (
	kindPhysical    kind = "physical"
	kindRehydration kind = "rehydration"
)

type parsedIndex struct {
	kind        kind
	name        string
	value       string
	resolveByID bool
	idPrefix    bool
}

type Resolved struct {
	QueryParam     string
	DashboardParam string
}

// stableError marks a resolution failure decided by the index string or the
// contents of the index list, so retrying the lookup cannot change it.
type stableError struct{ error }

func (e stableError) Unwrap() error { return e.error }

// IsStable reports whether err is a Resolve failure that a retry cannot change,
// as opposed to an upstream or transport failure that may succeed next time.
func IsStable(err error) bool {
	var stable stableError
	return errors.As(err, &stable)
}

func Validate(index string) error {
	_, err := parse(index)
	return err
}

// VerifyNamed confirms a name-based index exists in the caller's cached settings
// and fails open on upstream settings errors so genuine outages keep their error.
func VerifyNamed(ctx context.Context, client *http.Client, cfg models.Config, index string) error {
	parsed, err := parse(index)
	if err != nil || parsed.kind == "" || parsed.resolveByID {
		return nil
	}
	switch parsed.kind {
	case kindPhysical:
		items, err := listPhysicalIndexes(ctx, client, cfg, func(items []apilogs.PhysicalIndex) bool {
			for i := range items {
				if strings.TrimSpace(items[i].Name) == parsed.name {
					return true
				}
			}
			return false
		})
		if err != nil {
			if isNotFound(err) {
				return settingsReadError(err, kindPhysical, parsed.name, cfg.Region)
			}
			return nil
		}
		for i := range items {
			if strings.TrimSpace(items[i].Name) == parsed.name {
				return nil
			}
		}
		return stableError{fmt.Errorf("physical index %q not found in region %q", parsed.name, cfg.Region)}
	case kindRehydration:
		items, err := listRehydrationIndexes(ctx, client, cfg, func(items []apilogs.RehydrationIndex) bool {
			for i := range items {
				if strings.TrimSpace(items[i].BlockName) == parsed.name && isQueryableRehydration(items[i].Status) {
					return true
				}
			}
			return false
		})
		if err != nil {
			if isNotFound(err) {
				return settingsReadError(err, kindRehydration, parsed.name, cfg.Region)
			}
			return nil
		}
		var fallback *apilogs.RehydrationIndex
		for i := range items {
			if strings.TrimSpace(items[i].BlockName) != parsed.name {
				continue
			}
			if isQueryableRehydration(items[i].Status) {
				return nil
			}
			if fallback == nil {
				fallback = &items[i]
			}
		}
		if fallback != nil {
			return stableError{fmt.Errorf("rehydration index %q is not queryable (status: %s)", parsed.name, fallback.Status)}
		}
		return stableError{fmt.Errorf("rehydration index %q not found in region %q", parsed.name, cfg.Region)}
	default:
		return nil
	}
}

func Resolve(ctx context.Context, client *http.Client, cfg models.Config, index string) (Resolved, error) {
	parsed, err := parse(index)
	if err != nil {
		return Resolved{}, stableError{err}
	}
	if parsed.kind == "" {
		return Resolved{}, nil
	}
	if !parsed.resolveByID {
		return Resolved{QueryParam: parsed.value}, nil
	}

	switch parsed.kind {
	case kindRehydration:
		return resolveRehydration(ctx, client, cfg, parsed)
	case kindPhysical:
		return resolvePhysical(ctx, client, cfg, parsed)
	default:
		return Resolved{}, stableError{fmt.Errorf("unsupported log index kind %q", parsed.kind)}
	}
}

func ResolveDashboardParam(ctx context.Context, client *http.Client, cfg models.Config, index string) (string, error) {
	normalized, err := utils.NormalizeLogIndex(index)
	if err != nil || normalized == "" {
		return "", err
	}
	parsed, err := parse(normalized)
	if err != nil {
		return "", err
	}

	switch parsed.kind {
	case kindPhysical:
		id, err := physicalIndexID(ctx, client, cfg, parsed.name)
		if err != nil {
			return "", err
		}
		return physicalIDPrefix + id, nil
	case kindRehydration:
		id, err := rehydrationIndexID(ctx, client, cfg, parsed.name)
		if err != nil {
			return "", err
		}
		return rehydrationIDPrefix + id, nil
	default:
		return "", fmt.Errorf("unsupported log index kind %q", parsed.kind)
	}
}

func parse(index string) (parsedIndex, error) {
	trimmed := strings.TrimSpace(index)
	if trimmed == "" {
		return parsedIndex{}, nil
	}

	switch {
	case strings.HasPrefix(trimmed, physicalPrefix):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, physicalPrefix))
		if name == "" {
			return parsedIndex{}, fmt.Errorf("index must include a physical index name after %q", physicalPrefix)
		}
		if name == utils.DefaultLogIndexName {
			return parsedIndex{}, nil
		}
		return parsedIndex{
			kind:        kindPhysical,
			name:        name,
			value:       physicalPrefix + name,
			resolveByID: isUUID(name),
		}, nil
	case strings.HasPrefix(trimmed, rehydrationPrefix):
		name := strings.TrimSpace(strings.TrimPrefix(trimmed, rehydrationPrefix))
		if name == "" {
			return parsedIndex{}, fmt.Errorf("index must include a rehydration block name after %q", rehydrationPrefix)
		}
		return parsedIndex{
			kind:        kindRehydration,
			name:        name,
			value:       rehydrationPrefix + name,
			resolveByID: isUUID(name),
		}, nil
	case strings.HasPrefix(trimmed, physicalIDPrefix):
		id := strings.TrimSpace(strings.TrimPrefix(trimmed, physicalIDPrefix))
		if id == "" {
			return parsedIndex{}, fmt.Errorf("index must include a physical index id after %q", physicalIDPrefix)
		}
		if id == utils.DefaultLogIndexName {
			return parsedIndex{}, nil
		}
		return parsedIndex{
			kind:        kindPhysical,
			name:        id,
			resolveByID: true,
			idPrefix:    true,
		}, nil
	case strings.HasPrefix(trimmed, rehydrationIDPrefix):
		id := strings.TrimSpace(strings.TrimPrefix(trimmed, rehydrationIDPrefix))
		if id == "" {
			return parsedIndex{}, fmt.Errorf("index must include a rehydration index id after %q", rehydrationIDPrefix)
		}
		return parsedIndex{
			kind:        kindRehydration,
			name:        id,
			resolveByID: true,
			idPrefix:    true,
		}, nil
	default:
		return parsedIndex{}, fmt.Errorf("index must use physical_index:<name>, rehydration_index:<block_name>, physical:<id>, or rehydration:<id>")
	}
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
	}
	return true
}

// A region with no index settings answers 404. That is not an API failure, and
// the region is the likelier mistake than the index, so the error says so; a
// retry against the same region cannot change it, so it is stable.
func settingsReadError(err error, k kind, name, region string) error {
	if isNotFound(err) {
		return stableError{fmt.Errorf("%s index %q not found: region %q has no %s index settings; confirm the region", k, name, region, k)}
	}
	return err
}

func isNotFound(err error) bool {
	var upstream *utils.UpstreamHTTPError
	return errors.As(err, &upstream) && upstream.StatusCode == http.StatusNotFound
}

func resolveRehydration(ctx context.Context, client *http.Client, cfg models.Config, parsed parsedIndex) (Resolved, error) {
	items, err := listRehydrationIndexes(ctx, client, cfg, func(items []apilogs.RehydrationIndex) bool {
		matched := findRehydration(items, parsed)
		return matched != nil && isQueryableRehydration(matched.Status)
	})
	if err != nil {
		return Resolved{}, settingsReadError(err, kindRehydration, parsed.name, cfg.Region)
	}

	matched := findRehydration(items, parsed)
	if matched == nil {
		return Resolved{}, stableError{fmt.Errorf("rehydration index %q not found in region %q", parsed.name, cfg.Region)}
	}
	if !isQueryableRehydration(matched.Status) {
		if block := strings.TrimSpace(matched.BlockName); block != "" {
			return Resolved{}, stableError{fmt.Errorf("rehydration index %q (%s) is not queryable (status: %s)", parsed.name, block, matched.Status)}
		}
		return Resolved{}, stableError{fmt.Errorf("rehydration index %q is not queryable (status: %s)", parsed.name, matched.Status)}
	}

	blockName := strings.TrimSpace(matched.BlockName)
	if blockName == "" {
		return Resolved{}, stableError{fmt.Errorf("rehydration index %q was returned without a block_name", parsed.name)}
	}

	dashboardParam := ""
	if matched.ID != "" {
		dashboardParam = rehydrationIDPrefix + matched.ID
	}
	return Resolved{
		QueryParam:     rehydrationPrefix + blockName,
		DashboardParam: dashboardParam,
	}, nil
}

func isQueryableRehydration(status string) bool {
	return status == "" || strings.EqualFold(status, "success")
}

func findRehydration(items []apilogs.RehydrationIndex, parsed parsedIndex) *apilogs.RehydrationIndex {
	for i := range items {
		if strings.EqualFold(items[i].ID, parsed.name) {
			return &items[i]
		}
	}
	if !parsed.idPrefix {
		return nil
	}
	var fallback *apilogs.RehydrationIndex
	for i := range items {
		if items[i].BlockName != parsed.name {
			continue
		}
		if isQueryableRehydration(items[i].Status) {
			return &items[i]
		}
		if fallback == nil {
			fallback = &items[i]
		}
	}
	return fallback
}

func resolvePhysical(ctx context.Context, client *http.Client, cfg models.Config, parsed parsedIndex) (Resolved, error) {
	items, err := listPhysicalIndexes(ctx, client, cfg, func(items []apilogs.PhysicalIndex) bool {
		return findPhysical(items, parsed) != nil
	})
	if err != nil {
		return Resolved{}, settingsReadError(err, kindPhysical, parsed.name, cfg.Region)
	}

	matched := findPhysical(items, parsed)
	if matched == nil {
		return Resolved{}, stableError{fmt.Errorf("physical index %q not found in region %q", parsed.name, cfg.Region)}
	}

	name := strings.TrimSpace(matched.Name)
	if name == "" {
		return Resolved{}, stableError{fmt.Errorf("physical index %q was returned without a name", parsed.name)}
	}

	dashboardParam := ""
	if matched.ID != "" {
		dashboardParam = physicalIDPrefix + matched.ID
	}
	return Resolved{
		QueryParam:     physicalPrefix + name,
		DashboardParam: dashboardParam,
	}, nil
}

func findPhysical(items []apilogs.PhysicalIndex, parsed parsedIndex) *apilogs.PhysicalIndex {
	for i := range items {
		if strings.EqualFold(items[i].ID, parsed.name) {
			return &items[i]
		}
	}
	if !parsed.idPrefix {
		return nil
	}
	for i := range items {
		if items[i].Name == parsed.name {
			return &items[i]
		}
	}
	return nil
}

func physicalIndexID(ctx context.Context, client *http.Client, cfg models.Config, name string) (string, error) {
	items, err := listPhysicalIndexes(ctx, client, cfg, func(items []apilogs.PhysicalIndex) bool {
		return findPhysicalByName(items, name) != nil
	})
	if err != nil {
		return "", err
	}

	matched := findPhysicalByName(items, name)
	if matched == nil {
		return "", fmt.Errorf("physical index %q not found", name)
	}
	if matched.ID == "" {
		return "", fmt.Errorf("physical index %q was returned without an id", name)
	}
	return matched.ID, nil
}

func findPhysicalByName(items []apilogs.PhysicalIndex, name string) *apilogs.PhysicalIndex {
	for i := range items {
		if items[i].Name == name {
			return &items[i]
		}
	}
	return nil
}

func rehydrationIndexID(ctx context.Context, client *http.Client, cfg models.Config, blockName string) (string, error) {
	items, err := listRehydrationIndexes(ctx, client, cfg, func(items []apilogs.RehydrationIndex) bool {
		matched := findRehydrationByBlock(items, blockName)
		return matched != nil && isQueryableRehydration(matched.Status)
	})
	if err != nil {
		return "", err
	}

	matched := findRehydrationByBlock(items, blockName)
	if matched == nil {
		return "", fmt.Errorf("rehydration index %q not found", blockName)
	}
	if matched.ID == "" {
		return "", fmt.Errorf("rehydration index %q was returned without an id", blockName)
	}
	return matched.ID, nil
}

// findRehydrationByBlock prefers a queryable index for blockName and falls back
// to the first one listed.
func findRehydrationByBlock(items []apilogs.RehydrationIndex, blockName string) *apilogs.RehydrationIndex {
	var fallback *apilogs.RehydrationIndex
	for i := range items {
		if items[i].BlockName != blockName {
			continue
		}
		if isQueryableRehydration(items[i].Status) {
			return &items[i]
		}
		if fallback == nil {
			fallback = &items[i]
		}
	}
	return fallback
}
