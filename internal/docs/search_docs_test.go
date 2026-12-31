package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"last9-mcp/internal/models"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const fixtureIndex = `{"generated_at":"2026-11-16T00:00:00Z","pages":[
{"url":"https://last9.io/docs/otel/kubernetes-operator/","title":"Kubernetes Operator","description":"Install telemetry","headings":["Resource attributes"],"sections":[{"heading":"Resource attributes","anchor":"resource-attributes","text":"The OpenTelemetry k8sattributes processor adds Kubernetes metadata to spans and metrics."}]},
{"url":"https://last9.io/docs/logs/kubernetes/","title":"Kubernetes logs","description":"Collect pod logs","headings":["Kubernetes resource attributes"],"sections":[{"heading":"Kubernetes resource attributes","anchor":"attributes","text":"Add pod and namespace resource attributes to Kubernetes logs."}]},
{"url":"https://last9.io/docs/metrics/kubernetes/","title":"Kubernetes metrics","description":"Collect cluster metrics","headings":["Kubernetes resource attributes"],"sections":[{"heading":"Kubernetes resource attributes","anchor":"resource-attributes","text":"Use pod resource attributes when querying Kubernetes metrics."}]},
{"url":"https://last9.io/docs/prometheus/","title":"Prometheus queries","description":"Query metrics","headings":[],"sections":[{"heading":"PromQL","anchor":"promql","text":"Write Prometheus expressions."}]}]}`

func TestSearchRanksKubernetesSynonyms(t *testing.T) {
	f := fixtureFetcher(t, fixtureIndex)
	hits, err := f.Search(context.Background(), "k8s attributes", 3)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"https://last9.io/docs/otel/kubernetes-operator/#resource-attributes": true,
		"https://last9.io/docs/logs/kubernetes/#attributes":                   true,
		"https://last9.io/docs/metrics/kubernetes/#resource-attributes":       true,
	}
	if len(hits) != 3 {
		t.Fatalf("got %d hits, want 3: %#v", len(hits), hits)
	}
	for _, hit := range hits {
		if !want[hit.URL] {
			t.Errorf("unexpected URL %q", hit.URL)
		}
	}
}

func TestSearchDocsHandlerOutputAndValidation(t *testing.T) {
	f := fixtureFetcher(t, fixtureIndex)
	handler := newSearchDocsHandler(f)
	result, _, err := handler(context.Background(), nil, SearchDocsArgs{Query: "promql"})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, `"url":"https://last9.io/docs/prometheus/#promql"`) {
		t.Fatalf("result = %s", text)
	}
	result, _, err = handler(context.Background(), nil, SearchDocsArgs{Query: "missing"})
	if err != nil || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "no matching Last9 documentation page") {
		t.Fatalf("no-match result=%#v err=%v", result, err)
	}
	if _, _, err := handler(context.Background(), nil, SearchDocsArgs{Query: "  "}); err == nil {
		t.Fatal("empty query accepted")
	}
}

func TestSearchDocsHandlerIndexURLOverride(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, fixtureIndex)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(IndexURLEnv, " "+srv.URL+" ")

	handler := NewSearchDocsHandler(srv.Client(), models.Config{})
	result, _, err := handler(context.Background(), nil, SearchDocsArgs{Query: "promql"})
	if err != nil {
		t.Fatal(err)
	}
	if text := result.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, "https://last9.io/docs/prometheus/#promql") {
		t.Fatalf("result = %s", text)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("override server got %d requests, want 1", got)
	}

	for _, v := range []string{"", "  "} {
		t.Setenv(IndexURLEnv, v)
		if got := indexURL(); got != IndexURL {
			t.Errorf("indexURL() with %s=%q = %q, want %q", IndexURLEnv, v, got, IndexURL)
		}
	}
}

func TestSearchDocsHandlerIndexTTLOverride(t *testing.T) {
	var requests, notModified atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) > 1 && r.Header.Get("If-None-Match") == `"v1"` {
			notModified.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		fmt.Fprint(w, fixtureIndex)
	}))
	t.Cleanup(srv.Close)
	t.Setenv(IndexURLEnv, srv.URL)
	t.Setenv(IndexTTLEnv, " 0s ")

	handler := NewSearchDocsHandler(srv.Client(), models.Config{})
	for i := 0; i < 2; i++ {
		if _, _, err := handler(context.Background(), nil, SearchDocsArgs{Query: "promql"}); err != nil {
			t.Fatal(err)
		}
	}
	if got, revalidated := requests.Load(), notModified.Load(); got != 2 || revalidated != 1 {
		t.Fatalf("origin got %d requests (%d revalidated) with %s=0s, want 2 (1 revalidated)", got, revalidated, IndexTTLEnv)
	}

	for v, want := range map[string]time.Duration{
		"":      defaultIndexTTL,
		"  ":    defaultIndexTTL,
		"5m":    5 * time.Minute,
		"0":     0,
		"-1s":   defaultIndexTTL,
		"bogus": defaultIndexTTL,
	} {
		t.Setenv(IndexTTLEnv, v)
		if got := indexTTL(); got != want {
			t.Errorf("indexTTL() with %s=%q = %v, want %v", IndexTTLEnv, v, got, want)
		}
	}
}

func TestFetcherConditionalRefreshAndStaleFallback(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.Header().Set("ETag", `"v1"`)
			fmt.Fprint(w, fixtureIndex)
		case 2:
			if got := r.Header.Get("If-None-Match"); got != `"v1"` {
				t.Errorf("If-None-Match = %q", got)
			}
			w.WriteHeader(http.StatusNotModified)
		default:
			http.Error(w, "unavailable", http.StatusBadGateway)
		}
	}))
	defer srv.Close()
	f := NewFetcher(srv.Client(), srv.URL)
	f.ttl = 0
	for i := 0; i < 3; i++ {
		hits, err := f.Search(context.Background(), "promql", 5)
		if err != nil || len(hits) != 1 {
			t.Fatalf("search %d: hits=%#v err=%v", i, hits, err)
		}
	}
}

type waitingContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *waitingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestConcurrentRefreshSharesStaleResult(t *testing.T) {
	for _, status := range []int{http.StatusNotModified, http.StatusBadGateway} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls atomic.Int32
			started := make(chan struct{})
			release := make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := calls.Add(1)
				if n == 1 {
					w.Header().Set("ETag", `"v1"`)
					fmt.Fprint(w, fixtureIndex)
					return
				}
				if n == 2 {
					close(started)
					<-release
				}
				w.WriteHeader(status)
			}))
			defer srv.Close()
			defer unblock()

			f := NewFetcher(srv.Client(), srv.URL)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if hits, err := f.Search(ctx, "promql", 5); err != nil || len(hits) != 1 {
				t.Fatalf("initial search: hits=%v err=%v", hits, err)
			}
			f.mu.Lock()
			f.fetchedAt = f.fetchedAt.Add(-2 * time.Hour)
			f.mu.Unlock()

			results := make(chan error, 2)
			search := func(searchCtx context.Context) {
				hits, err := f.Search(searchCtx, "promql", 5)
				if err == nil && len(hits) != 1 {
					err = fmt.Errorf("hits=%v", hits)
				}
				results <- err
			}
			go search(ctx)
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			waiter := &waitingContext{Context: ctx, waiting: make(chan struct{})}
			go search(waiter)
			select {
			case <-waiter.waiting:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			unblock()
			for range 2 {
				select {
				case err := <-results:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("concurrent callers made %d requests; want initial load plus one shared refresh", got)
			}
		})
	}
}

func TestFetcherRejectsInitialFailureAndOversizeBody(t *testing.T) {
	tests := []struct {
		name string
		fn   http.HandlerFunc
	}{
		{"initial failure", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusBadGateway) }},
		{"oversize", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", fmt.Sprint(maxIndexBytes+1))
			w.WriteHeader(http.StatusOK)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(tt.fn)
			defer srv.Close()
			if _, err := NewFetcher(srv.Client(), srv.URL).Search(context.Background(), "logs", 5); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestConcurrentFetchLeaderCancelDoesNotFailWaiter(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		fmt.Fprint(w, fixtureIndex)
	}))
	defer srv.Close()
	defer unblock()

	f := NewFetcher(srv.Client(), srv.URL)
	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	defer cancelLeader()
	leaderErr := make(chan error, 1)
	go func() {
		_, err := f.Search(leaderCtx, "promql", 5)
		leaderErr <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("leader fetch did not start")
	}

	waiterCtx, cancelWaiter := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelWaiter()
	waiter := &waitingContext{Context: waiterCtx, waiting: make(chan struct{})}
	waiterResult := make(chan error, 1)
	go func() {
		hits, err := f.Search(waiter, "promql", 5)
		if err == nil && len(hits) != 1 {
			err = fmt.Errorf("got %d hits, want 1", len(hits))
		}
		waiterResult <- err
	}()
	select {
	case <-waiter.waiting:
	case <-waiterCtx.Done():
		t.Fatal(waiterCtx.Err())
	}

	cancelLeader()
	unblock()

	if err := <-waiterResult; err != nil {
		t.Fatalf("waiter failed after leader cancelled: %v", err)
	}
	if err := <-leaderErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("leader err = %v, want context.Canceled", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
}

func referenceSearch(index *Index, query string, limit int) []Hit {
	terms := expand(tokenize(query))
	type document struct {
		page    Page
		section Section
		terms   []string
	}
	var docs []document
	for _, page := range index.Pages {
		for _, section := range page.Sections {
			weighted := strings.Repeat(page.Title+" ", 3) + strings.Repeat(section.Heading+" ", 2) + page.Description + " " + section.Text
			docs = append(docs, document{page: page, section: section, terms: tokenize(weighted)})
		}
	}
	if len(docs) == 0 {
		return nil
	}
	df := make(map[string]int)
	totalLength := 0
	for _, doc := range docs {
		totalLength += len(doc.terms)
		seen := make(map[string]bool)
		for _, term := range doc.terms {
			if !seen[term] {
				df[term]++
				seen[term] = true
			}
		}
	}
	avgLength := float64(totalLength) / float64(len(docs))
	type scoredHit struct {
		Hit
		score float64
	}
	best := make(map[string]scoredHit)
	for _, doc := range docs {
		counts := make(map[string]int)
		for _, term := range doc.terms {
			counts[term]++
		}
		score := 0.0
		for _, term := range terms {
			tf := float64(counts[term])
			if tf == 0 {
				continue
			}
			idf := math.Log(1 + (float64(len(docs)-df[term])+0.5)/(float64(df[term])+0.5))
			score += idf * tf * 2.2 / (tf + 1.2*(0.25+0.75*float64(len(doc.terms))/avgLength))
		}
		if score == 0 {
			continue
		}
		url := doc.page.URL
		if doc.section.Anchor != "" {
			url += "#" + doc.section.Anchor
		}
		hit := scoredHit{Hit: Hit{Title: doc.page.Title, URL: url, Excerpt: referenceExcerpt(doc.section.Text)}, score: score}
		if old, ok := best[doc.page.URL]; !ok || hit.score > old.score {
			best[doc.page.URL] = hit
		}
	}
	ranked := make([]scoredHit, 0, len(best))
	for _, hit := range best {
		ranked = append(ranked, hit)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score == ranked[j].score {
			return ranked[i].URL < ranked[j].URL
		}
		return ranked[i].score > ranked[j].score
	})
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}
	if len(ranked) == 0 {
		return nil
	}
	hits := make([]Hit, len(ranked))
	for i := range ranked {
		hits[i] = ranked[i].Hit
	}
	return hits
}

func referenceExcerpt(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= 800 {
		return text
	}
	cut := strings.LastIndex(string(runes[:801]), " ")
	if cut <= 0 {
		return string(runes[:800])
	}
	return string(runes)[:cut]
}

func TestPreparedIndexMatchesReference(t *testing.T) {
	var fixture Index
	if err := json.Unmarshal([]byte(fixtureIndex), &fixture); err != nil {
		t.Fatal(err)
	}
	edge := &Index{
		Pages: []Page{
			{
				URL:         "https://last9.io/docs/dup/",
				Title:       "Café Metrics",
				Description: "Naïve setup",
				Sections: []Section{
					{Heading: "Alpha", Anchor: "a", Text: "otel collector résumé café"},
					{Heading: "Alpha", Anchor: "b", Text: "otel collector résumé café"},
				},
			},
			{
				URL:         "https://last9.io/docs/dup/",
				Title:       "Café Metrics",
				Description: "Naïve setup",
				Sections: []Section{
					{Heading: "Alpha", Anchor: "c", Text: "otel collector résumé café"},
				},
			},
			{
				URL:         "https://last9.io/docs/tie-1/",
				Title:       "Same",
				Description: "Desc",
				Sections:    []Section{{Heading: "H", Anchor: "x", Text: "promql k8s"}},
			},
			{
				URL:         "https://last9.io/docs/tie-2/",
				Title:       "Same",
				Description: "Desc",
				Sections:    []Section{{Heading: "H", Anchor: "x", Text: "promql k8s"}},
			},
			{
				URL:      "https://last9.io/docs/empty/",
				Title:    "Empty page",
				Sections: nil,
			},
		},
	}
	_, synth := buildSyntheticIndex(30, 5, 40)

	queries := []string{"k8s", "k8s kubernetes", "otel otlp", "café", "résumé", "promql", "!!!", "missing"}
	for _, tc := range []struct {
		name string
		idx  *Index
	}{
		{"fixture", &fixture},
		{"edge", edge},
		{"synth", synth},
	} {
		prep := prepareIndex(tc.idx)
		for _, q := range queries {
			for _, limit := range []int{1, 3, 5, 10} {
				want := referenceSearch(tc.idx, q, limit)
				got := prep.search(q, limit)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s q=%q limit=%d:\ngot:  %#v\nwant: %#v", tc.name, q, limit, got, want)
				}
			}
		}
	}
}

func TestExcerptMatchesReference(t *testing.T) {
	cases := []string{
		strings.Repeat("a", 800),
		strings.Repeat("a", 801),
		strings.Repeat("a", 800) + " tail",
		strings.Repeat("a", 799) + " tail",
		strings.Repeat("é", 500),
		strings.Repeat("é", 800) + " tail",
		strings.Repeat("é", 805),
		strings.Repeat("word ", 200),
		"  multiple   spaces\nand\ttabs  ",
	}
	for i, text := range cases {
		want := referenceExcerpt(text)
		got := excerpt(text)
		if got != want {
			t.Errorf("case %d: len(got)=%d len(want)=%d\ngot:  %q\nwant: %q", i, len(got), len(want), got, want)
		}
	}
}

func TestSearchLimitNoMatchAndExcerptBoundary(t *testing.T) {
	long := strings.Repeat("word ", 170) + "ending"
	index := strings.Replace(fixtureIndex, "Write Prometheus expressions.", long, 1)
	f := fixtureFetcher(t, index)
	hits, err := f.Search(context.Background(), "word", 99)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || len(hits[0].Excerpt) > 800 || !strings.HasSuffix(hits[0].Excerpt, "word") {
		t.Fatalf("bad excerpt: len=%d %q", len(hits[0].Excerpt), hits[0].Excerpt)
	}
	if hits, err = f.Search(context.Background(), "kubernetes", -2); err != nil || len(hits) != 1 {
		t.Fatalf("minimum limit: hits=%#v err=%v", hits, err)
	}
	if hits, err = f.Search(context.Background(), "kubernetes", 99); err != nil || len(hits) != 3 {
		t.Fatalf("maximum limit: hits=%#v err=%v", hits, err)
	}
	if hits, err = f.Search(context.Background(), "doesnotexist", -2); err != nil || len(hits) != 0 {
		t.Fatalf("no match: hits=%#v err=%v", hits, err)
	}
	if _, err := f.Search(context.Background(), "  ", 5); err == nil {
		t.Fatal("empty query accepted")
	}
}

func TestQuerySynonyms(t *testing.T) {
	for query, want := range map[string]string{
		"k8s": "kubernetes", "kubernetes": "k8s", "otel": "opentelemetry",
		"otlp": "opentelemetry", "promql": "prometheus", "pods": "pod",
	} {
		if got := expand(tokenize(query)); !contains(got, want) {
			t.Errorf("expand(%q) = %v, want %q", query, got, want)
		}
	}
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func fixtureFetcher(t *testing.T, body string) *Fetcher {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, body) }))
	t.Cleanup(srv.Close)
	f := NewFetcher(srv.Client(), srv.URL)
	f.ttl = time.Hour
	return f
}
