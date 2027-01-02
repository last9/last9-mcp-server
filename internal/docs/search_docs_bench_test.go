package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var benchQueries = []string{
	"k8s attributes",
	"otel collector traces",
	"promql latency",
	"kubernetes pods logs",
	"alert notification",
}

var benchVocab = []string{
	"opentelemetry", "collector", "kubernetes", "namespace", "deployment",
	"prometheus", "metrics", "traces", "spans", "logs", "attributes",
	"resource", "processor", "exporter", "receiver", "pipeline",
	"latency", "throughput", "error", "alert", "notification", "dashboard",
	"cluster", "service", "endpoint", "timeout", "retry", "buffer",
	"ingestion", "sampling", "cardinality", "histogram", "counter", "gauge",
	"scrape", "interval", "retention", "query", "expression", "aggregation",
	"filter", "grouping", "annotation", "webhook", "slack", "routing",
	"configuration", "yaml", "environment", "variable", "token", "header",
	"agent", "daemonset", "sidecar", "container", "node", "pod",
	"status", "duration", "exception", "stacktrace", "correlation", "context",
}

func buildSyntheticIndex(pages, sectionsPerPage, wordsPerSection int) ([]byte, *Index) {
	idx := &Index{
		GeneratedAt: "2026-12-25T00:00:00Z",
		Pages:       make([]Page, pages),
	}
	var textBuf strings.Builder
	vLen := len(benchVocab)
	for p := range pages {
		sections := make([]Section, sectionsPerPage)
		headings := make([]string, sectionsPerPage)
		for s := range sectionsPerPage {
			textBuf.Reset()
			base := (p*31 + s*17) % vLen
			for w := range wordsPerSection {
				if w > 0 {
					textBuf.WriteByte(' ')
				}
				word := benchVocab[(base+w*7+(p+s))%vLen]
				if w == 0 {
					textBuf.WriteString("opentelemetry")
				} else {
					textBuf.WriteString(word)
				}
			}
			// Inject a few distinctive phrases so queries hit varied subsets of pages.
			switch (p + s) % 10 {
			case 0:
				textBuf.WriteString(" k8s pod resource attributes configuration")
			case 1:
				textBuf.WriteString(" otel collector traces exporter pipeline")
			case 2:
				textBuf.WriteString(" promql latency histogram query expression")
			case 3:
				textBuf.WriteString(" kubernetes pods logs daemonset filter")
			case 4:
				textBuf.WriteString(" alert notification webhook slack routing")
			}
			heading := fmt.Sprintf("Section %d %s %s", s+1, benchVocab[(p+s)%vLen], benchVocab[(p*3+s)%vLen])
			headings[s] = heading
			sections[s] = Section{
				Heading: heading,
				Anchor:  fmt.Sprintf("section-%d", s+1),
				Text:    textBuf.String(),
			}
		}
		idx.Pages[p] = Page{
			URL:         fmt.Sprintf("https://last9.io/docs/area-%d/page-%d/", p%12, p),
			Title:       fmt.Sprintf("Guide %d %s %s", p, benchVocab[p%vLen], benchVocab[(p*5)%vLen]),
			Description: fmt.Sprintf("Documentation for %s and %s workflows.", benchVocab[(p*2)%vLen], benchVocab[(p*3)%vLen]),
			Headings:    headings,
			Sections:    sections,
		}
	}
	raw, err := json.Marshal(idx)
	if err != nil {
		panic(err)
	}
	return raw, idx
}

type benchCorpus struct {
	name string
	raw  []byte
}

func benchCorpora() []benchCorpus {
	normalRaw, _ := buildSyntheticIndex(80, 6, 120)
	hugeRaw, _ := buildSyntheticIndex(300, 12, 160)
	return []benchCorpus{
		{name: "small", raw: []byte(fixtureIndex)},
		{name: "normal", raw: normalRaw},
		{name: "huge", raw: hugeRaw},
	}
}

var benchSink []Hit

func BenchmarkSearchDocsWarmCache(b *testing.B) {
	ctx := context.Background()
	for _, corpus := range benchCorpora() {
		b.Run(corpus.name, func(b *testing.B) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(corpus.raw)
			}))
			defer srv.Close()
			f := NewFetcher(srv.Client(), srv.URL)
			f.ttl = time.Hour
			if _, err := f.Search(ctx, "opentelemetry", 5); err != nil {
				b.Fatal(err)
			}
			b.ReportMetric(float64(len(corpus.raw)), "corpus_bytes")
			b.ReportAllocs()
			b.ResetTimer()
			for i := range b.N {
				hits, err := f.Search(ctx, benchQueries[i%len(benchQueries)], 5)
				if err != nil {
					b.Fatal(err)
				}
				benchSink = hits
			}
		})
	}
}

func BenchmarkSearchDocsBroadQuery(b *testing.B) {
	ctx := context.Background()
	raw, _ := buildSyntheticIndex(300, 12, 160)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(raw)
	}))
	defer srv.Close()
	f := NewFetcher(srv.Client(), srv.URL)
	f.ttl = time.Hour
	if _, err := f.Search(ctx, "opentelemetry", 5); err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(len(raw)), "corpus_bytes")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		hits, err := f.Search(ctx, "opentelemetry", 5)
		if err != nil {
			b.Fatal(err)
		}
		benchSink = hits
	}
}

func BenchmarkSearchDocsColdFetchAndSearch(b *testing.B) {
	ctx := context.Background()
	raw, _ := buildSyntheticIndex(300, 12, 160)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(raw)
	}))
	defer srv.Close()
	b.ReportMetric(float64(len(raw)), "corpus_bytes")
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		f := NewFetcher(srv.Client(), srv.URL)
		hits, err := f.Search(ctx, "k8s attributes", 5)
		if err != nil {
			b.Fatal(err)
		}
		benchSink = hits
	}
}
