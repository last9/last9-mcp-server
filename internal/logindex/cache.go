package logindex

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"last9-mcp/internal/last9api"
	apilogs "last9-mcp/internal/last9api/logs"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"
)

const (
	defaultCacheTTL     = 60 * time.Second
	defaultCacheMax     = 256
	defaultFetchTimeout = 30 * time.Second
)

type indexCacheKey struct {
	baseURL   string
	region    string
	kind      kind
	tokenHash [sha256.Size]byte
}

func (k indexCacheKey) singleflightKey(refresh bool) string {
	prefix := ""
	if refresh {
		prefix = "refresh\x00"
	}
	return prefix + k.baseURL + "\x00" + k.region + "\x00" + string(k.kind) + "\x00" + hex.EncodeToString(k.tokenHash[:])
}

type indexCacheEntry struct {
	key       indexCacheKey
	physical  []apilogs.PhysicalIndex
	rehyd     []apilogs.RehydrationIndex
	expiresAt time.Time
}

type indexCache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	now        func() time.Time
	entries    map[indexCacheKey]*list.Element
	lru        *list.List
	group      singleflight.Group
}

var defaultCache = newIndexCache(defaultCacheTTL, defaultCacheMax)

func newIndexCache(ttl time.Duration, maxEntries int) *indexCache {
	return &indexCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		now:        utils.Now,
		entries:    make(map[indexCacheKey]*list.Element),
		lru:        list.New(),
	}
}

func makeCacheKey(ctx context.Context, cfg models.Config, k kind) (indexCacheKey, bool) {
	baseURL := strings.TrimSpace(cfg.APIBaseURL)
	region := strings.TrimSpace(cfg.Region)
	if baseURL == "" || region == "" || cfg.TokenManager == nil {
		return indexCacheKey{}, false
	}
	token := strings.TrimSpace(cfg.TokenManager.GetAccessToken(ctx))
	if token == "" {
		return indexCacheKey{}, false
	}
	return indexCacheKey{
		baseURL:   baseURL,
		region:    region,
		kind:      k,
		tokenHash: sha256.Sum256([]byte(token)),
	}, true
}

func (c *indexCache) get(key indexCacheKey) (indexCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	elem, ok := c.entries[key]
	if !ok {
		return indexCacheEntry{}, false
	}
	entry := elem.Value.(*indexCacheEntry)
	if !c.now().Before(entry.expiresAt) {
		c.lru.Remove(elem)
		delete(c.entries, key)
		return indexCacheEntry{}, false
	}
	c.lru.MoveToFront(elem)
	return *entry, true
}

func (c *indexCache) set(entry indexCacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.maxEntries <= 0 {
		return
	}
	now := c.now()
	entry.expiresAt = now.Add(c.ttl)

	if elem, ok := c.entries[entry.key]; ok {
		elem.Value = &entry
		c.lru.MoveToFront(elem)
		return
	}

	if len(c.entries) >= c.maxEntries {
		c.evictExpiredLocked(now)
	}
	for len(c.entries) >= c.maxEntries {
		oldest := c.lru.Back()
		if oldest == nil {
			break
		}
		evicted := oldest.Value.(*indexCacheEntry)
		delete(c.entries, evicted.key)
		c.lru.Remove(oldest)
	}

	elem := c.lru.PushFront(&entry)
	c.entries[entry.key] = elem
}

func (c *indexCache) evictExpiredLocked(now time.Time) {
	for elem := c.lru.Back(); elem != nil; {
		prev := elem.Prev()
		entry := elem.Value.(*indexCacheEntry)
		if !now.Before(entry.expiresAt) {
			delete(c.entries, entry.key)
			c.lru.Remove(elem)
		}
		elem = prev
	}
}

func (c *indexCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

func (c *indexCache) listPhysical(ctx context.Context, api *last9api.Client, cfg models.Config) ([]apilogs.PhysicalIndex, bool, error) {
	return c.fetchPhysical(ctx, api, cfg, false)
}

func (c *indexCache) refreshPhysical(ctx context.Context, api *last9api.Client, cfg models.Config) ([]apilogs.PhysicalIndex, error) {
	items, _, err := c.fetchPhysical(ctx, api, cfg, true)
	return items, err
}

func (c *indexCache) fetchPhysical(ctx context.Context, api *last9api.Client, cfg models.Config, refresh bool) ([]apilogs.PhysicalIndex, bool, error) {
	key, ok := makeCacheKey(ctx, cfg, kindPhysical)
	if !ok {
		items, err := apilogs.ListPhysicalIndexes(ctx, api)
		return items, false, err
	}
	if !refresh {
		if entry, hit := c.get(key); hit {
			return slices.Clone(entry.physical), true, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}

	ch := c.group.DoChan(key.singleflightKey(refresh), func() (any, error) {
		if !refresh {
			if entry, hit := c.get(key); hit {
				return slices.Clone(entry.physical), nil
			}
		}
		// Detach caller cancellation so one cancelled waiter does not abort concurrent callers.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultFetchTimeout)
		defer cancel()

		items, err := apilogs.ListPhysicalIndexes(fetchCtx, api)
		if err != nil {
			return nil, err
		}
		c.set(indexCacheEntry{
			key:      key,
			physical: slices.Clone(items),
		})
		return slices.Clone(items), nil
	})

	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, false, res.Err
		}
		return slices.Clone(res.Val.([]apilogs.PhysicalIndex)), false, nil
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

func (c *indexCache) listRehydration(ctx context.Context, api *last9api.Client, cfg models.Config) ([]apilogs.RehydrationIndex, bool, error) {
	return c.fetchRehydration(ctx, api, cfg, false)
}

func (c *indexCache) refreshRehydration(ctx context.Context, api *last9api.Client, cfg models.Config) ([]apilogs.RehydrationIndex, error) {
	items, _, err := c.fetchRehydration(ctx, api, cfg, true)
	return items, err
}

func (c *indexCache) fetchRehydration(ctx context.Context, api *last9api.Client, cfg models.Config, refresh bool) ([]apilogs.RehydrationIndex, bool, error) {
	key, ok := makeCacheKey(ctx, cfg, kindRehydration)
	if !ok {
		items, err := apilogs.ListRehydrationIndexes(ctx, api)
		return items, false, err
	}
	if !refresh {
		if entry, hit := c.get(key); hit {
			return slices.Clone(entry.rehyd), true, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}

	ch := c.group.DoChan(key.singleflightKey(refresh), func() (any, error) {
		if !refresh {
			if entry, hit := c.get(key); hit {
				return slices.Clone(entry.rehyd), nil
			}
		}
		// Detach caller cancellation so one cancelled waiter does not abort concurrent callers.
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultFetchTimeout)
		defer cancel()

		items, err := apilogs.ListRehydrationIndexes(fetchCtx, api)
		if err != nil {
			return nil, err
		}
		c.set(indexCacheEntry{
			key:   key,
			rehyd: slices.Clone(items),
		})
		return slices.Clone(items), nil
	})

	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, false, res.Err
		}
		return slices.Clone(res.Val.([]apilogs.RehydrationIndex)), false, nil
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}
