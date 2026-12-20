package keywords

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"googlenotcn/internal/dataset"
	"googlenotcn/internal/network"
	"googlenotcn/internal/state"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestParseTrendsRSS(t *testing.T) {
	data := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Trends</title>
<item><title> 東京 天気 </title></item>
<item><title></title></item>
<item><title>地震</title></item>
</channel></rss>`
	words, err := parseTrendsRSS([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(words, "|") != "東京 天気|地震" {
		t.Fatalf("words = %q", words)
	}
	if _, err := parseTrendsRSS([]byte("<rss")); err == nil {
		t.Fatal("expected xml error")
	}
}

func TestMergeKeywordsDedupeAndLimit(t *testing.T) {
	trending := []string{"a", "b", "a", " ", "c"}
	seed := []string{"c", "d", "e"}
	got := mergeKeywords(trending, seed, 4)
	if strings.Join(got, ",") != "a,b,c,d" {
		t.Fatalf("got %v", got)
	}
	got = mergeKeywords(trending, seed, 100)
	if strings.Join(got, ",") != "a,b,c,d,e" {
		t.Fatalf("got %v", got)
	}
}

func testSetup(t *testing.T) (*dataset.Store, *state.Store, *Provider, *dataset.Region) {
	t.Helper()
	dataRoot, err := filepath.Abs(filepath.Join("..", "..", "data"))
	if err != nil {
		t.Fatal(err)
	}
	store := dataset.NewStore(dataRoot, nil, quiet())
	store.Online = false
	st, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := NewProvider(store, st, quiet())
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	p.Now = func() time.Time { return now }
	region := &dataset.Region{Ref: "JP/Osaka", HL: "ja", GL: "JP", KeywordFile: "kw_JP.txt"}
	return store, st, p, region
}

type stubFetcher struct {
	status int
	body   string
	err    error
	calls  int
	last   string
}

func (s *stubFetcher) Fetch(_ context.Context, rawurl string, _ []network.Header) (int, []byte, error) {
	s.calls++
	s.last = rawurl
	return s.status, []byte(s.body), s.err
}

const rssTwo = `<rss><channel><item><title>live-one</title></item><item><title>live-two</title></item></channel></rss>`

func TestProviderLiveThenCache(t *testing.T) {
	_, st, p, region := testSetup(t)
	f := &stubFetcher{status: 200, body: rssTwo}
	words, src, err := p.Load(context.Background(), region, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(words[0], "live-one") || words[1] != "live-two" || !strings.Contains(src, "trends=trends+seed") {
		t.Fatalf("words=%v src=%q", words, src)
	}
	if len(words) > 100 {
		t.Fatalf("too many words: %d", len(words))
	}
	if f.last != "https://trends.google.com/trending/rss?geo=JP" {
		t.Fatalf("url = %q", f.last)
	}
	if _, err := os.Stat(st.Path("keyword_trends_JP.json")); err != nil {
		t.Fatalf("cache file not written: %v", err)
	}
	// Second call inside 24h must use cache and not call the fetcher.
	f2 := &stubFetcher{status: 500}
	words2, src2, err := p.Load(context.Background(), region, f2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f2.calls != 0 || !strings.Contains(src2, "trends=cache+seed") || words2[0] != "live-one" {
		t.Fatalf("calls=%d src=%q words=%v", f2.calls, src2, words2)
	}
	// Advance beyond TTL -> fetch again.
	p.Now = func() time.Time { return time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC) }
	f3 := &stubFetcher{status: 200, body: `<rss><channel><item><title>fresh</title></item></channel></rss>`}
	words3, src3, err := p.Load(context.Background(), region, f3, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f3.calls != 1 || words3[0] != "fresh" || !strings.Contains(src3, "trends=trends") {
		t.Fatalf("calls=%d words=%v src=%q", f3.calls, words3, src3)
	}
}

func TestProviderFallbackToSeedWhenTrendsFails(t *testing.T) {
	_, st, p, region := testSetup(t)
	f := &stubFetcher{status: 503}
	words, src, err := p.Load(context.Background(), region, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(words) == 0 || !strings.Contains(src, "trends=unavailable+seed") {
		t.Fatalf("words=%d src=%q", len(words), src)
	}
	// Failures must not be cached.
	if _, err := os.Stat(st.Path("keyword_trends_JP.json")); !os.IsNotExist(err) {
		t.Fatalf("failure was cached: %v", err)
	}
	// Next attempt retries live.
	f2 := &stubFetcher{status: 200, body: rssTwo}
	words, src, err = p.Load(context.Background(), region, f2, nil)
	if err != nil || f2.calls != 1 || words[0] != "live-one" {
		t.Fatalf("retry calls=%d words=%v src=%q err=%v", f2.calls, words, src, err)
	}
}

func TestProviderUsesCacheWhenOffline(t *testing.T) {
	_, st, p, region := testSetup(t)
	if err := st.WriteJSON("keyword_trends_JP.json", trendsCache{FetchedAt: p.Now(), Geo: "JP", Words: []string{"cached"}}); err != nil {
		t.Fatal(err)
	}
	words, src, err := p.Load(context.Background(), region, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if words[0] != "cached" || !strings.Contains(src, "trends=cache") {
		t.Fatalf("words=%v src=%q", words, src)
	}
}

func TestProviderNoKeywordsFails(t *testing.T) {
	_, _, p, _ := testSetup(t)
	region := &dataset.Region{Ref: "XX/Nowhere", HL: "xx", GL: "XX", KeywordFile: "kw_MISSING.txt"}
	if _, _, err := p.Load(context.Background(), region, &stubFetcher{status: 500}, nil); err == nil {
		t.Fatal("expected error")
	}
}

func TestProviderAutoCountryUsesTrendsOnly(t *testing.T) {
	_, st, p, _ := testSetup(t)
	region := &dataset.Region{Ref: "AUTO-PL", HL: "pl", GL: "PL", KeywordFile: "", Auto: true}
	f := &stubFetcher{status: 200, body: `<rss><channel><item><title>wiadomość</title></item><item><title>pogoda</title></item></channel></rss>`}
	words, src, err := p.Load(context.Background(), region, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(words) != 2 || words[0] != "wiadomość" || src != "trends=trends" {
		t.Fatalf("words=%v src=%q", words, src)
	}
	if !strings.Contains(f.last, "geo=PL") {
		t.Fatalf("trends url = %q", f.last)
	}
	if _, err := os.Stat(st.Path("keyword_trends_PL.json")); err != nil {
		t.Fatalf("PL cache missing: %v", err)
	}
	// Next call uses the cache and never touches a seed file.
	f2 := &stubFetcher{status: 500}
	words2, src2, err := p.Load(context.Background(), region, f2, nil)
	if err != nil || f2.calls != 0 || words2[0] != "wiadomość" || src2 != "trends=cache" {
		t.Fatalf("cached: calls=%d words=%v src=%q err=%v", f2.calls, words2, src2, err)
	}
}

func TestProviderAutoCountryTrendsFailureFails(t *testing.T) {
	_, st, p, _ := testSetup(t)
	region := &dataset.Region{Ref: "AUTO-PL", HL: "pl", GL: "PL", KeywordFile: "", Auto: true}
	if _, _, err := p.Load(context.Background(), region, &stubFetcher{status: 503}, nil); err == nil {
		t.Fatal("auto country without Trends must fail instead of using unrelated seed words")
	}
	if _, err := os.Stat(st.Path("keyword_trends_PL.json")); !os.IsNotExist(err) {
		t.Fatalf("failure was cached: %v", err)
	}
}
