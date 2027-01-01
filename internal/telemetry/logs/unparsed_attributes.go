package logs

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"last9-mcp/internal/auth"
	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	maxAttributeDiscoveryCacheEntries = 128
	attributeDiscoveryBucketSec       = 60
	minBucketedAttributeWindowSec     = 2 * attributeDiscoveryBucketSec
)

type attributeDiscoveryCache struct {
	mu      sync.Mutex
	entries map[attributeDiscoveryKey]discoveredAttributes
	order   []attributeDiscoveryKey
}

// discoveredAttributes records the exact window discovery ran over, which can be
// narrower than a later window sharing its bucketed key.
type discoveredAttributes struct {
	attributes       []LogAttribute
	startSec, endSec int64
}

func (d discoveredAttributes) covers(startSec, endSec int64) bool {
	return d.startSec <= startSec && endSec <= d.endSec
}

type attributeDiscoveryKey struct {
	startSec, endSec int64
	index, service   string
	region           string
	requestToken     [sha256.Size]byte
}

type unparsedAttributeCheck struct {
	client         *http.Client
	cfg            models.Config
	stages         []map[string]interface{}
	startMs, endMs int64
	index          string
	admission      *scanAdmission
}

type unparsedAttributeQuery struct {
	unparsedAttributeCheck
	references []string
	service    string
}

func newAttributeDiscoveryCache() *attributeDiscoveryCache {
	return &attributeDiscoveryCache{entries: make(map[attributeDiscoveryKey]discoveredAttributes)}
}

func (c *attributeDiscoveryCache) get(key attributeDiscoveryKey) (discoveredAttributes, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	discovered, ok := c.entries[key]
	return discovered, ok
}

func (c *attributeDiscoveryCache) put(key attributeDiscoveryKey, discovered discoveredAttributes) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[key]; ok {
		c.entries[key] = discovered
		return
	}
	if len(c.order) == maxAttributeDiscoveryCacheEntries {
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
	c.entries[key] = discovered
	c.order = append(c.order, key)
}

func (c *attributeDiscoveryCache) check(ctx context.Context, input unparsedAttributeCheck) *mcp.CallToolResult {
	references := unparsedAttributeReferences(input.stages)
	if len(references) == 0 {
		return nil
	}

	query := unparsedAttributeQuery{
		unparsedAttributeCheck: input,
		references:             references,
		service:                mandatoryServiceEquality(input.stages),
	}
	// No logs exist after now, so discover up to now: a future end would anchor the
	// capped window in empty time and force a full-window recheck. An empty window
	// has nothing to discover, so the query runs unchecked.
	startSec, endSec := input.startMs/1000, min(input.endMs/1000, utils.Now().Unix())
	if startSec >= endSec {
		return nil
	}
	cappedStartSec := cappedAttributeDiscoveryStart(startSec, endSec)
	result := c.checkWindow(ctx, query, cappedStartSec, endSec)
	if result == nil || cappedStartSec == startSec {
		return result
	}
	// The capped window covers only the most recent hour; a field seen earlier in
	// the requested range is still valid, so confirm the miss before blocking.
	return c.checkWindow(ctx, query, startSec, endSec)
}

// checkWindow lets a cached entry from a nearby window allow a query, but rejects
// only from a discovery that spanned the whole window. A failed discovery lets the
// query run unchecked.
func (c *attributeDiscoveryCache) checkWindow(ctx context.Context, query unparsedAttributeQuery, startSec, endSec int64) *mcp.CallToolResult {
	cacheKey := newAttributeDiscoveryKey(ctx, query, startSec, endSec)
	if cached, ok := c.get(cacheKey); ok {
		result := unparsedAttributeError(query.references, cached.attributes)
		if result == nil || cached.covers(startSec, endSec) {
			return result
		}
	}
	queryParams := url.Values{}
	queryParams.Set("region", query.cfg.Region)
	queryParams.Set("start", fmt.Sprintf("%d", startSec))
	queryParams.Set("end", fmt.Sprintf("%d", endSec))
	if query.index != "" {
		queryParams.Set("index", query.index)
	}
	attributes, _, err := discoverLogAttributes(ctx, query.client, query.cfg, attributeDiscoveryScope(query.service), startSec, endSec, query.index, queryParams, query.admission)
	if err != nil {
		return nil
	}
	c.put(cacheKey, discoveredAttributes{attributes: attributes, startSec: startSec, endSec: endSec})
	return unparsedAttributeError(query.references, attributes)
}

func newAttributeDiscoveryKey(ctx context.Context, query unparsedAttributeQuery, startSec, endSec int64) attributeDiscoveryKey {
	keyStartSec, keyEndSec := attributeDiscoveryKeyWindow(startSec, endSec)
	key := attributeDiscoveryKey{
		startSec: keyStartSec,
		endSec:   keyEndSec,
		index:    query.index,
		service:  query.service,
		region:   query.cfg.Region,
	}
	if token, ok := auth.RequestTokenFromContext(ctx); ok {
		key.requestToken = sha256.Sum256([]byte(token))
	}
	return key
}

func unparsedAttributeError(references []string, attributes []LogAttribute) *mcp.CallToolResult {
	indexed := make(map[string]struct{}, len(attributes))
	body := make(map[string]LogAttribute)
	for _, attribute := range attributes {
		if attribute.Source == "body" {
			body[attribute.FilterField] = attribute
			continue
		}
		indexed[attribute.FilterField] = struct{}{}
	}
	for _, field := range references {
		if _, ok := indexed[field]; ok {
			continue
		}
		message := fmt.Sprintf("%s is not an indexed attribute for this scope. If it is a field in the JSON Body, add {\"type\":\"parse\",\"parser\":\"json\",\"field\":\"Body\"} before the stage that uses it, or call get_log_attributes_for_pipeline to list body-derived fields.", field)
		if attribute, ok := body[field]; ok {
			message = fmt.Sprintf("%s is a body-derived field, not an indexed attribute for this scope. Add {\"type\":\"parse\",\"parser\":\"json\",\"field\":\"Body\"} before the stage that uses it. The get_log_attributes_for_pipeline discovery hint for this field is: %s", field, attribute.Hint)
		}
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
	}
	return nil
}

// Discovery tries the last MaxLogAttributeLookbackMinutes first, matching discover_log_attributes.go.
func cappedAttributeDiscoveryStart(startSec, endSec int64) int64 {
	maxWindowSec := int64(utils.MaxLogAttributeLookbackMinutes * 60)
	if endSec-startSec > maxWindowSec {
		return endSec - maxWindowSec
	}
	return startSec
}

// Bucket cache keys to 1m for windows >= 2m so rolling lookbacks hit cache;
// shorter windows stay exact so adjacent narrow ranges never share an entry.
func attributeDiscoveryKeyWindow(startSec, endSec int64) (keyStartSec, keyEndSec int64) {
	if endSec-startSec < minBucketedAttributeWindowSec {
		return startSec, endSec
	}
	return startSec - startSec%attributeDiscoveryBucketSec, endSec - endSec%attributeDiscoveryBucketSec
}

func attributeDiscoveryScope(service string) []map[string]interface{} {
	if service == "" {
		return nil
	}
	return []map[string]interface{}{{
		"type":  "filter",
		"query": map[string]interface{}{"$eq": []interface{}{"ServiceName", service}},
	}}
}

func mandatoryServiceEquality(stages []map[string]interface{}) string {
	var service string
	for _, stage := range stages {
		if stage["type"] != "filter" {
			continue
		}
		if !collectMandatoryServiceEqualities(stage["query"], &service) {
			return ""
		}
	}
	return service
}

func collectMandatoryServiceEqualities(raw interface{}, service *string) bool {
	query, ok := raw.(map[string]interface{})
	if !ok {
		return true
	}
	if args, ok := query["$eq"].([]interface{}); ok && len(args) >= 2 {
		field, fieldOK := args[0].(string)
		value, valueOK := args[1].(string)
		if fieldOK && valueOK && value != "" && (field == "ServiceName" || field == "service_name" || field == "service") {
			if *service != "" && *service != value {
				return false
			}
			*service = value
		}
	}
	if children, ok := query["$and"].([]interface{}); ok {
		for _, child := range children {
			if !collectMandatoryServiceEqualities(child, service) {
				return false
			}
		}
	}
	return true
}

func unparsedAttributeReferences(stages []map[string]interface{}) []string {
	produced := make(map[string]struct{})
	seen := make(map[string]struct{})
	var references []string
	add := func(field string) {
		if !strings.HasPrefix(field, "attributes['") {
			return
		}
		if _, ok := produced["attributes['*']"]; ok {
			return
		}
		if _, ok := produced[field]; ok {
			return
		}
		if _, ok := seen[field]; ok {
			return
		}
		seen[field] = struct{}{}
		references = append(references, field)
	}

	for _, stage := range stages {
		switch stage["type"] {
		case "filter":
			collectFilterAttributeReferences(stage["query"], add)
		case "aggregate":
			collectAggregateAttributeReferences(stage, add)
		case "window_aggregate":
			collectFunctionAttributeReferences(stage["function"], add)
			collectGroupByAttributeReferences(stage["groupby"], add)
		case "parse":
			recordParsedAttributes(stage, produced)
		}
	}
	return references
}

func collectFilterAttributeReferences(node interface{}, add func(string)) {
	switch value := node.(type) {
	case map[string]interface{}:
		for operator, raw := range value {
			if fieldIndex, ok := logFilterFieldOperators[operator]; ok {
				args, _ := raw.([]interface{})
				if fieldIndex < len(args) {
					field, _ := args[fieldIndex].(string)
					add(field)
				}
				continue
			}
			collectFilterAttributeReferences(raw, add)
		}
	case []interface{}:
		for _, child := range value {
			collectFilterAttributeReferences(child, add)
		}
	}
}

func collectAggregateAttributeReferences(stage map[string]interface{}, add func(string)) {
	aggregates, _ := stage["aggregates"].([]interface{})
	for _, raw := range aggregates {
		aggregate, _ := raw.(map[string]interface{})
		collectFunctionAttributeReferences(aggregate["function"], add)
	}
	collectGroupByAttributeReferences(stage["groupby"], add)
}

func collectFunctionAttributeReferences(raw interface{}, add func(string)) {
	function, _ := raw.(map[string]interface{})
	for name, indexes := range logAggregateFieldArgIndexes {
		args, _ := function[name].([]interface{})
		for _, index := range indexes {
			if index < len(args) {
				field, _ := args[index].(string)
				add(field)
			}
		}
	}
}

func collectGroupByAttributeReferences(raw interface{}, add func(string)) {
	groupBy, _ := raw.(map[string]interface{})
	for field := range groupBy {
		add(field)
	}
}

func recordParsedAttributes(stage map[string]interface{}, produced map[string]struct{}) {
	parser, _ := stage["parser"].(string)
	labels, labelsDeclared := stage["labels"].(map[string]interface{})
	if (parser == "json" || parser == "logfmt") && (!labelsDeclared || len(labels) == 0) {
		produced["attributes['*']"] = struct{}{}
		return
	}
	for source, rawAlias := range labels {
		produced[attributeFieldRef(source)] = struct{}{}
		if alias, ok := rawAlias.(string); ok {
			produced[attributeFieldRef(alias)] = struct{}{}
		}
	}
	if parser == "regexp" {
		pattern, _ := stage["pattern"].(string)
		for _, match := range namedCapturePattern.FindAllStringSubmatch(pattern, -1) {
			produced[attributeFieldRef(match[1])] = struct{}{}
		}
	}
}
