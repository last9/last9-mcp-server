package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"last9-mcp/internal/models"
	"last9-mcp/internal/utils"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	IndexURL      = "https://last9.io/docs-index.json"
	IndexURLEnv   = "LAST9_DOCS_INDEX_URL"
	IndexTTLEnv   = "LAST9_DOCS_INDEX_TTL"
	maxIndexBytes = 16 << 20
	fetchTimeout  = 10 * time.Second

	defaultIndexTTL = time.Hour
)

var querySynonyms = map[string][]string{
	"k8s":        {"kubernetes"},
	"kubernetes": {"k8s"},
	"otel":       {"opentelemetry"},
	"otlp":       {"opentelemetry"},
	"promql":     {"prometheus"},
	"pods":       {"pod"},
}

type Page struct {
	URL         string    `json:"url"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Headings    []string  `json:"headings"`
	Sections    []Section `json:"sections"`
}

type Section struct {
	Heading string `json:"heading"`
	Anchor  string `json:"anchor"`
	Text    string `json:"text"`
}

type Index struct {
	GeneratedAt string `json:"generated_at"`
	Pages       []Page `json:"pages"`
}

type Hit struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Excerpt string `json:"excerpt"`
}

type SearchDocsArgs struct {
	Query string `json:"query" jsonschema:"(Required) Nonempty documentation search terms. For query syntax use tool examples first."`
	Limit int    `json:"limit,omitempty" jsonschema:"Pages (1–5, default 5)"`
}

func NewSearchDocsHandler(client *http.Client, _ models.Config) func(context.Context, *mcp.CallToolRequest, SearchDocsArgs) (*mcp.CallToolResult, any, error) {
	fetcher := NewFetcher(client, indexURL())
	fetcher.ttl = indexTTL()
	return newSearchDocsHandler(fetcher)
}

// indexURL lets QA point search_docs at a fault-injecting proxy; production leaves it unset.
func indexURL() string {
	if v := strings.TrimSpace(os.Getenv(IndexURLEnv)); v != "" {
		return v
	}
	return IndexURL
}

// indexTTL lets QA expire the cached index without waiting an hour, to exercise
// ETag/304 and stale-on-fault refreshes live; invalid or negative values keep the default.
func indexTTL() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(os.Getenv(IndexTTLEnv))); err == nil && d >= 0 {
		return d
	}
	return defaultIndexTTL
}

func newSearchDocsHandler(fetcher *Fetcher) func(context.Context, *mcp.CallToolRequest, SearchDocsArgs) (*mcp.CallToolResult, any, error) {
	return func(ctx context.Context, _ *mcp.CallToolRequest, args SearchDocsArgs) (*mcp.CallToolResult, any, error) {
		limit := args.Limit
		if limit == 0 {
			limit = 5
		}
		hits, err := fetcher.Search(ctx, args.Query, limit)
		if err != nil {
			return nil, nil, err
		}
		if len(hits) == 0 {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "no matching Last9 documentation page"}}}, nil, nil
		}
		body, err := json.Marshal(struct {
			Results []Hit `json:"results"`
		}{Results: hits})
		if err != nil {
			return nil, nil, fmt.Errorf("encode docs search results: %w", err)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, nil, nil
	}
}

// ponytail: in-memory only; embed a snapshot if egress from restricted pods needs it
type Fetcher struct {
	client *http.Client
	url    string
	ttl    time.Duration

	mu         sync.Mutex
	index      *preparedIndex
	etag       string
	fetchedAt  time.Time
	refreshing chan struct{}
	refreshErr error
}

func NewFetcher(client *http.Client, url string) *Fetcher {
	c := *client
	c.Timeout = fetchTimeout
	return &Fetcher{client: &c, url: url, ttl: defaultIndexTTL}
}

func (f *Fetcher) Search(ctx context.Context, query string, limit int) ([]Hit, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("query must not be empty")
	}
	if limit < 1 {
		limit = 1
	} else if limit > 5 {
		limit = 5
	}
	index, err := f.load(ctx)
	if err != nil {
		return nil, err
	}
	return index.search(query, limit), nil
}

func (f *Fetcher) load(ctx context.Context) (*preparedIndex, error) {
	f.mu.Lock()
	if f.index != nil && utils.Now().Sub(f.fetchedAt) < f.ttl {
		index := f.index
		f.mu.Unlock()
		return index, nil
	}
	wait := f.refreshing
	if wait == nil {
		wait = make(chan struct{})
		f.refreshing = wait
		etag := f.etag
		// Detach leader cancellation so one dropped caller does not abort coalesced waiters.
		go f.refresh(context.WithoutCancel(ctx), etag, wait)
	}
	f.mu.Unlock()

	select {
	case <-wait:
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.index != nil {
			return f.index, nil
		}
		return nil, f.refreshErr
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (f *Fetcher) refresh(baseCtx context.Context, etag string, wait chan struct{}) {
	fetchCtx, cancel := context.WithTimeout(baseCtx, fetchTimeout)
	defer cancel()
	index, nextETag, notModified, err := f.fetch(fetchCtx, etag)
	var prepared *preparedIndex
	if err == nil && !notModified {
		prepared = prepareIndex(index)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	defer close(wait)
	f.refreshing = nil
	if err == nil {
		if notModified && f.index == nil {
			err = fmt.Errorf("fetch docs index: HTTP 304 before an index was loaded")
		} else if !notModified {
			f.index = prepared
			f.etag = nextETag
		}
		if err == nil {
			f.fetchedAt = utils.Now()
		}
	}
	f.refreshErr = err
}

func (f *Fetcher) fetch(ctx context.Context, etag string) (*Index, string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url, nil)
	if err != nil {
		return nil, "", false, err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, "", false, fmt.Errorf("fetch docs index: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return nil, etag, true, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", false, fmt.Errorf("fetch docs index: HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxIndexBytes {
		return nil, "", false, fmt.Errorf("fetch docs index: response exceeds %d bytes", maxIndexBytes)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxIndexBytes+1))
	if err != nil {
		return nil, "", false, fmt.Errorf("read docs index: %w", err)
	}
	if len(body) > maxIndexBytes {
		return nil, "", false, fmt.Errorf("fetch docs index: response exceeds %d bytes", maxIndexBytes)
	}
	var index Index
	if err := json.Unmarshal(body, &index); err != nil {
		return nil, "", false, fmt.Errorf("decode docs index: %w", err)
	}
	return &index, resp.Header.Get("ETag"), false, nil
}

type indexedDoc struct {
	title  string
	url    string
	text   string
	norm   float64
	pageID int32
}

type posting struct {
	docID int32
	tf    int32
}

type termEntry struct {
	idf      float64
	postings []posting
}

type searchScratch struct {
	gen           uint32
	docGen        []uint32
	docScores     []float64
	matched       []int32
	pageGen       []uint32
	pageBestDoc   []int32
	pageBestScore []float64
	matchedPages  []int32
}

type preparedIndex struct {
	docs     []indexedDoc
	numPages int
	terms    map[string]termEntry
	pool     sync.Pool
}

func prepareIndex(index *Index) *preparedIndex {
	if index == nil || len(index.Pages) == 0 {
		return &preparedIndex{}
	}
	totalDocs := 0
	for i := range index.Pages {
		totalDocs += len(index.Pages[i].Sections)
	}
	if totalDocs == 0 {
		return &preparedIndex{}
	}
	docs := make([]indexedDoc, 0, totalDocs)
	docLens := make([]int32, 0, totalDocs)
	pageIDs := make(map[string]int32, len(index.Pages))
	postings := make(map[string][]posting)
	counter := termCounter{counts: make(map[string]int32)}
	totalLength := 0

	for i := range index.Pages {
		page := &index.Pages[i]
		if len(page.Sections) == 0 {
			continue
		}
		pageID, ok := pageIDs[page.URL]
		if !ok {
			pageID = int32(len(pageIDs))
			pageIDs[page.URL] = pageID
		}
		for j := range page.Sections {
			section := &page.Sections[j]
			clear(counter.counts)
			docLen := counter.add(page.Title, 3)
			docLen += counter.add(section.Heading, 2)
			docLen += counter.add(page.Description, 1)
			docLen += counter.add(section.Text, 1)
			totalLength += int(docLen)

			docID := int32(len(docs))
			url := page.URL
			if section.Anchor != "" {
				url += "#" + section.Anchor
			}
			docs = append(docs, indexedDoc{
				title:  page.Title,
				url:    url,
				text:   section.Text,
				pageID: pageID,
			})
			docLens = append(docLens, docLen)
			for term, tf := range counter.counts {
				postings[term] = append(postings[term], posting{docID: docID, tf: tf})
			}
		}
	}

	avgLength := float64(totalLength) / float64(len(docs))
	for i := range docs {
		docs[i].norm = 1.2 * (0.25 + 0.75*float64(docLens[i])/avgLength)
	}
	terms := make(map[string]termEntry, len(postings))
	numDocs := float64(len(docs))
	for term, list := range postings {
		df := float64(len(list))
		idf := math.Log(1 + (numDocs-df+0.5)/(df+0.5))
		terms[term] = termEntry{idf: idf, postings: list}
	}
	return &preparedIndex{
		docs:     docs,
		numPages: len(pageIDs),
		terms:    terms,
	}
}

func (p *preparedIndex) getScratch() *searchScratch {
	if sc, ok := p.pool.Get().(*searchScratch); ok {
		return sc
	}
	return &searchScratch{
		docGen:        make([]uint32, len(p.docs)),
		docScores:     make([]float64, len(p.docs)),
		pageGen:       make([]uint32, p.numPages),
		pageBestDoc:   make([]int32, p.numPages),
		pageBestScore: make([]float64, p.numPages),
	}
}

func (p *preparedIndex) putScratch(sc *searchScratch) {
	p.pool.Put(sc)
}

func (p *preparedIndex) search(query string, limit int) []Hit {
	if p == nil || len(p.docs) == 0 || limit <= 0 {
		return nil
	}
	terms := expand(tokenize(query))
	if len(terms) == 0 {
		return nil
	}
	sc := p.getScratch()
	defer p.putScratch(sc)

	sc.gen++
	if sc.gen == 0 {
		clear(sc.docGen)
		clear(sc.pageGen)
		sc.gen = 1
	}
	gen := sc.gen
	sc.matched = sc.matched[:0]
	sc.matchedPages = sc.matchedPages[:0]

	for _, term := range terms {
		entry, ok := p.terms[term]
		if !ok {
			continue
		}
		for _, pos := range entry.postings {
			tf := float64(pos.tf)
			contrib := entry.idf * tf * 2.2 / (tf + p.docs[pos.docID].norm)
			if sc.docGen[pos.docID] != gen {
				sc.docGen[pos.docID] = gen
				sc.docScores[pos.docID] = contrib
				sc.matched = append(sc.matched, pos.docID)
			} else {
				sc.docScores[pos.docID] += contrib
			}
		}
	}
	if len(sc.matched) == 0 {
		return nil
	}
	for _, docID := range sc.matched {
		score := sc.docScores[docID]
		pageID := p.docs[docID].pageID
		if sc.pageGen[pageID] != gen {
			sc.pageGen[pageID] = gen
			sc.pageBestDoc[pageID] = docID
			sc.pageBestScore[pageID] = score
			sc.matchedPages = append(sc.matchedPages, pageID)
		} else if score > sc.pageBestScore[pageID] || (score == sc.pageBestScore[pageID] && docID < sc.pageBestDoc[pageID]) {
			sc.pageBestDoc[pageID] = docID
			sc.pageBestScore[pageID] = score
		}
	}

	type rankedDoc struct {
		docID int32
		score float64
	}
	better := func(a, b rankedDoc) bool {
		if a.score == b.score {
			return p.docs[a.docID].url < p.docs[b.docID].url
		}
		return a.score > b.score
	}
	var top []rankedDoc
	if limit <= 5 {
		var buf [5]rankedDoc
		top = buf[:0]
		for _, pageID := range sc.matchedPages {
			cand := rankedDoc{docID: sc.pageBestDoc[pageID], score: sc.pageBestScore[pageID]}
			if len(top) == limit && !better(cand, top[limit-1]) {
				continue
			}
			if len(top) < limit {
				top = append(top, cand)
			} else {
				top[limit-1] = cand
			}
			for i := len(top) - 1; i > 0 && better(top[i], top[i-1]); i-- {
				top[i], top[i-1] = top[i-1], top[i]
			}
		}
	} else {
		top = make([]rankedDoc, len(sc.matchedPages))
		for i, pageID := range sc.matchedPages {
			top[i] = rankedDoc{docID: sc.pageBestDoc[pageID], score: sc.pageBestScore[pageID]}
		}
		sort.Slice(top, func(i, j int) bool { return better(top[i], top[j]) })
		if len(top) > limit {
			top = top[:limit]
		}
	}
	hits := make([]Hit, len(top))
	for i, r := range top {
		doc := p.docs[r.docID]
		hits[i] = Hit{Title: doc.title, URL: doc.url, Excerpt: excerpt(doc.text)}
	}
	return hits
}

func search(index *Index, query string, limit int) []Hit {
	return prepareIndex(index).search(query, limit)
}

// termCounter accumulates weighted term frequencies for one document, reusing
// lower as scratch so lowercasing ASCII tokens does not allocate per token.
type termCounter struct {
	counts map[string]int32
	lower  []byte
}

func (c *termCounter) add(s string, weight int32) int32 {
	if !isASCII(s) {
		tokens := tokenize(s)
		for _, tok := range tokens {
			c.counts[tok] += weight
		}
		return int32(len(tokens)) * weight
	}
	var count int32
	for i := 0; i < len(s); {
		for i < len(s) && !isASCIIAlnum(s[i]) {
			i++
		}
		start := i
		hasUpper := false
		for i < len(s) && isASCIIAlnum(s[i]) {
			if s[i] >= 'A' && s[i] <= 'Z' {
				hasUpper = true
			}
			i++
		}
		if i == start {
			break
		}
		if !hasUpper {
			c.counts[s[start:i]] += weight
		} else {
			b := c.lower[:0]
			for j := start; j < i; j++ {
				ch := s[j]
				if ch >= 'A' && ch <= 'Z' {
					ch += 'a' - 'A'
				}
				b = append(b, ch)
			}
			c.lower = b
			c.counts[string(b)] += weight
		}
		count++
	}
	return count * weight
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func tokenize(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func expand(terms []string) []string {
	if len(terms) == 0 {
		return nil
	}
	out := make([]string, len(terms), len(terms)*2)
	copy(out, terms)
	for _, term := range terms {
		out = append(out, querySynonyms[term]...)
	}
	return out
}

func excerpt(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if len(text) <= 800 {
		return text
	}
	count := 0
	end800 := 0
	lastSpace := -1
	for i, r := range text {
		if count == 800 {
			end800 = i
		}
		if count == 801 {
			if lastSpace <= 0 {
				return text[:end800]
			}
			return text[:lastSpace]
		}
		if r == ' ' {
			lastSpace = i
		}
		count++
	}
	if count <= 800 {
		return text
	}
	if lastSpace <= 0 {
		return text[:end800]
	}
	return text[:lastSpace]
}
