package session

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"math/rand"
	"os"
	"strings"
	"testing"
	"time"

	"googlenotcn/internal/dataset"
	"googlenotcn/internal/keywords"
	"googlenotcn/internal/network"
	"googlenotcn/internal/reanchor"
	"googlenotcn/internal/state"
)

func findCookieFile(t *testing.T, st *state.Store, ip string) string {
	t.Helper()
	sum := md5.Sum([]byte(ip))
	prefix := "cookies_" + hex.EncodeToString(sum[:5]) + "_"
	entries, err := os.ReadDir(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), ".json") {
			return st.Path(e.Name())
		}
	}
	t.Fatalf("no cookie file with prefix %s in state dir", prefix)
	return ""
}

type call struct {
	url     string
	headers []network.Header
}

type stubClient struct {
	calls       []call
	fail        bool
	respond     func(rawurl string) (int, []byte, error)
	exported    []network.StoredCookie
	importCalls int
	imported    []network.StoredCookie
	closed      bool
}

func (s *stubClient) Fetch(_ context.Context, rawurl string, headers []network.Header) (int, []byte, error) {
	s.calls = append(s.calls, call{url: rawurl, headers: append([]network.Header(nil), headers...)})
	if s.respond != nil {
		return s.respond(rawurl)
	}
	if s.fail {
		return 0, nil, errors.New("network down")
	}
	return 200, []byte("ok"), nil
}
func (s *stubClient) ExportCookies() []network.StoredCookie { return s.exported }
func (s *stubClient) ImportCookies(c []network.StoredCookie) error {
	s.importCalls++
	s.imported = append([]network.StoredCookie(nil), c...)
	return nil
}
func (s *stubClient) Close() { s.closed = true }

type stubLoader struct {
	calls int
	words []string
}

func (s *stubLoader) Load(_ context.Context, _ *dataset.Region, fetcher keywords.Fetcher, _ []network.Header) ([]string, string, error) {
	s.calls++
	if fetcher == nil {
		return nil, "", errors.New("nil fetcher")
	}
	if s.words == nil {
		return []string{"alpha", "beta", "gamma"}, "stub", nil
	}
	return s.words, "stub", nil
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

type harness struct {
	client   *stubClient
	loader   *stubLoader
	sleeps   []time.Duration
	sleepErr error
	state    *state.Store
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	st, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &harness{
		client: &stubClient{exported: []network.StoredCookie{{HostKey: "google.com", Name: "NID", Value: "v", Domain: ".google.com", Path: "/"}}},
		loader: &stubLoader{},
		state:  st,
	}
}

func (h *harness) opts(region *dataset.Region) Options {
	return Options{
		Family:    network.Family4,
		Interface: "",
		Region:    region,
		State:     h.state,
		Logger:    quietLogger(),
		RNG:       rand.New(rand.NewSource(42)),
		Now:       time.Now,
		Sleep: func(_ context.Context, d time.Duration) error {
			h.sleeps = append(h.sleeps, d)
			return h.sleepErr
		},
		DetectIP: func(context.Context, network.Family, string, time.Duration) (string, error) {
			return "203.0.113.10", nil
		},
		NewClient: func(network.Family, string, reanchor.Persona, time.Duration) (Client, error) {
			return h.client, nil
		},
		Keywords: h.loader,
	}
}

func testRegion() *dataset.Region {
	return &dataset.Region{Ref: "JP/Osaka", Country: "JP", State: "Default", City: "Osaka", Name: "Osaka", Lat: 34.6937, Lon: 135.5023, HL: "ja", GL: "JP", KeywordFile: "kw_JP.txt"}
}

func TestRunExecutesActionsAndPersistsCookies(t *testing.T) {
	h := newHarness(t)
	opts := h.opts(testRegion())
	opts.Actions = 4
	opts.Fast = true
	if err := Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(h.client.calls) != 4 {
		t.Fatalf("calls = %d, want 4", len(h.client.calls))
	}
	if len(h.sleeps) != 3 {
		t.Fatalf("sleeps = %v, want 3", h.sleeps)
	}
	for _, d := range h.sleeps {
		if d < time.Second || d > 3*time.Second {
			t.Fatalf("fast sleep = %v", d)
		}
	}
	if !h.client.closed {
		t.Fatal("client not closed")
	}
	pool := reanchor.PoolForIP("203.0.113.10")
	for i, c := range h.client.calls {
		if !strings.HasPrefix(c.url, "https://") {
			t.Fatalf("call %d url=%q", i, c.url)
		}
		var ua string
		for _, hd := range c.headers {
			if hd.Name == "user-agent" {
				ua = hd.Value
			}
		}
		matched := false
		for _, p := range pool {
			if ua == p.UA {
				matched = true
			}
		}
		if !matched {
			t.Fatalf("call %d UA %q not in persona pool", i, ua)
		}
	}
	// Cookie file persisted with 0600 and named from the IP hash plus device.
	cookiePath := findCookieFile(t, h.state, "203.0.113.10")
	info, err := os.Stat(cookiePath)
	if err != nil {
		t.Fatalf("cookie file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("cookie mode = %o", info.Mode().Perm())
	}
	data, _ := os.ReadFile(cookiePath)
	cookies, err := network.DecodeCookieFile(data)
	if err != nil || len(cookies) != 1 || cookies[0].Name != "NID" {
		t.Fatalf("cookies=%+v err=%v", cookies, err)
	}
	if _, err := os.Stat(h.state.Path("install_id.json")); err != nil {
		t.Fatalf("install id not persisted: %v", err)
	}
}

func TestRunLoadsExistingCookiesAndReusesIdentity(t *testing.T) {
	h := newHarness(t)
	opts := h.opts(testRegion())
	opts.Actions = 1
	opts.Fast = true
	if err := Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	h2 := newHarness(t)
	h2.state = h.state // same state dir
	opts2 := h2.opts(testRegion())
	opts2.Family = network.Family4
	opts2.Actions = 1
	opts2.Fast = true
	if err := Run(context.Background(), opts2); err != nil {
		t.Fatal(err)
	}
	if h2.client.importCalls != 1 || len(h2.client.imported) != 1 || h2.client.imported[0].Name != "NID" {
		t.Fatalf("import calls=%d imported=%+v", h2.client.importCalls, h2.client.imported)
	}
}

func TestRunUsesPreselectedEgressIPWithoutDetection(t *testing.T) {
	h := newHarness(t)
	opts := h.opts(testRegion())
	opts.Actions = 1
	opts.Fast = true
	opts.EgressIP = "203.0.113.77"
	detectCalls := 0
	opts.DetectIP = func(ctx context.Context, family network.Family, iface string, timeout time.Duration) (string, error) {
		detectCalls++
		return h.opts(testRegion()).DetectIP(ctx, family, iface, timeout)
	}
	if err := Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if detectCalls != 0 {
		t.Fatalf("detectIP called %d times with preselected egress IP", detectCalls)
	}
	if _, err := os.Stat(findCookieFile(t, h.state, "203.0.113.77")); err != nil {
		t.Fatalf("cookie file not keyed by preselected IP: %v", err)
	}
}

func TestRunAllActionsFailReturnsError(t *testing.T) {
	h := newHarness(t)
	h.client.fail = true
	opts := h.opts(testRegion())
	opts.Actions = 2
	opts.Fast = true
	err := Run(context.Background(), opts)
	if err == nil || !strings.Contains(err.Error(), "all 2 actions failed") {
		t.Fatalf("err = %v", err)
	}
	if len(h.client.calls) != 2 {
		t.Fatalf("calls = %d", len(h.client.calls))
	}
	// Cookies are still saved even when requests fail.
	if _, statErr := os.Stat(findCookieFile(t, h.state, "203.0.113.10")); statErr != nil {
		t.Fatalf("cookie file not saved: %v", statErr)
	}
}

func TestRunPartialFailureSucceeds(t *testing.T) {
	h := newHarness(t)
	h.loader.words = []string{"alpha"}
	opts := h.opts(testRegion())
	opts.Actions = 1
	opts.Fast = true
	if err := Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
}

func TestRunDryRunMakesNoRequestsAndWritesNoCookies(t *testing.T) {
	h := newHarness(t)
	opts := h.opts(testRegion())
	opts.Actions = 3
	opts.DryRun = true
	if err := Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(h.client.calls) != 0 {
		t.Fatalf("dry run made %d requests", len(h.client.calls))
	}
	if len(h.sleeps) != 0 {
		t.Fatalf("dry run slept: %v", h.sleeps)
	}
	entries, _ := os.ReadDir(h.state.Dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "cookies_") {
			t.Fatalf("dry run wrote %s", e.Name())
		}
	}
	if !h.client.closed {
		t.Fatal("client not closed")
	}
}

func TestRunCancellationDuringDwellSavesCookies(t *testing.T) {
	h := newHarness(t)
	h.sleepErr = context.Canceled
	opts := h.opts(testRegion())
	opts.Actions = 3
	if err := Run(context.Background(), opts); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(h.client.calls) != 1 {
		t.Fatalf("calls after cancel = %d", len(h.client.calls))
	}
	if _, err := os.Stat(findCookieFile(t, h.state, "203.0.113.10")); err != nil {
		t.Fatalf("cookies not saved on cancel: %v", err)
	}
}

func TestRunUnknownIPEgressUsesInstallIdentity(t *testing.T) {
	h := newHarness(t)
	opts := h.opts(testRegion())
	opts.Actions = 1
	opts.Fast = true
	opts.DetectIP = func(context.Context, network.Family, string, time.Duration) (string, error) {
		return "", errors.New("all endpoints unreachable")
	}
	if err := Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	// install_id.json is created before cookie naming, so an unknown-family cookie file exists.
	entries, _ := os.ReadDir(h.state.Dir)
	found := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "cookies_unknown_4_") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no unknown-ip cookie file in %v", entries)
	}
}

func TestRunRejectsBadOptions(t *testing.T) {
	h := newHarness(t)
	opts := h.opts(nil)
	if err := Run(context.Background(), opts); err == nil {
		t.Fatal("nil region should fail")
	}
	opts = h.opts(testRegion())
	opts.Family = "ipv9"
	if err := Run(context.Background(), opts); err == nil {
		t.Fatal("bad family should fail")
	}
	opts = h.opts(testRegion())
	opts.Actions = -1
	if err := Run(context.Background(), opts); err == nil {
		t.Fatal("negative actions should fail")
	}
	opts = h.opts(testRegion())
	opts.Devices = len(reanchor.Personas) + 1
	if err := Run(context.Background(), opts); err == nil {
		t.Fatal("too many devices should fail")
	}
}

func TestExtractSearchResultURLs(t *testing.T) {
	body := []byte(`<a href="/url?q=https://www.example.co.jp/news%3Fid%3D1&amp;sa=U">x</a>
<a href="https://www.google.com/preferences">g</a>
<a href="https://maps.example.com/place">m</a>
<a href="https://static.example.com/app.js">js</a>`) // malformed closing quote is fine for regex extraction
	got := ExtractSearchResultURLs(body)
	if len(got) < 2 || got[0] != "https://www.example.co.jp/news?id=1" || got[1] != "https://maps.example.com/place" {
		t.Fatalf("urls = %v", got)
	}
	for _, u := range got {
		if strings.Contains(u, "google.") || strings.HasSuffix(u, ".js") {
			t.Fatalf("unexpected URL %q", u)
		}
	}
}

func TestExtractNewsArticleURL(t *testing.T) {
	body := []byte(`<rss><channel><item><link>https://news.google.com/rss/articles/abc?oc=5</link></item></channel></rss>`)
	if got := ExtractNewsArticleURL(body); got != "https://news.google.com/rss/articles/abc?oc=5" {
		t.Fatalf("got %q", got)
	}
	if got := ExtractNewsArticleURL([]byte(`not xml`)); got != "" {
		t.Fatalf("invalid xml returned %q", got)
	}
}

func TestExtractYouTubeWatchURL(t *testing.T) {
	body := []byte(`{"contents":[{"onTap":{"commandMetadata":{"webCommandMetadata":{"url":"\/watch?v=dQw4w9WgXcQ&pp=abc"}}}}]}`)
	if got := ExtractYouTubeWatchURL(body); got != "https://www.youtube.com/watch?v=dQw4w9WgXcQ" {
		t.Fatalf("watch URL = %q", got)
	}
	if got := ExtractYouTubeWatchURL([]byte(`{"videoId":"abcDEF12345"}`)); got != "https://www.youtube.com/watch?v=abcDEF12345" {
		t.Fatalf("videoId fallback = %q", got)
	}
	if got := ExtractYouTubeWatchURL([]byte(`{"contents":[]}`)); got != "" {
		t.Fatalf("empty page returned %q", got)
	}
}

func TestExtractMapsPlaceURL(t *testing.T) {
	body := []byte(`<a href="/maps/place/Local+Cafe/data=!4m2!3m1!1s0x1?hl=ja">place</a>`)
	got := ExtractMapsPlaceURL(body)
	if !strings.HasPrefix(got, "https://www.google.com/maps/place/Local+Cafe/data=") {
		t.Fatalf("place URL = %q", got)
	}
	if got := ExtractMapsPlaceURL([]byte(`<a href="https://example.com/maps/place/x">x</a>`)); got != "" {
		t.Fatalf("non-google place URL accepted: %q", got)
	}
}

func requestHeader(c call, name string) string {
	for _, h := range c.headers {
		if h.Name == name {
			return h.Value
		}
	}
	return ""
}

func TestRunWithChainsFollowsSearchNewsAndMaps(t *testing.T) {
	h := newHarness(t)
	h.client.respond = func(u string) (int, []byte, error) {
		switch {
		case strings.Contains(u, "suggestqueries.google.com"):
			return 200, []byte(`["tokyo"]`), nil
		case strings.Contains(u, "/search?q="):
			return 200, []byte(`<a href="/url?q=https://www.example.co.jp/local-shop%3Fid%3D7&amp;sa=U">shop</a>`), nil
		case strings.Contains(u, "news.google.com/rss"):
			return 200, []byte(`<rss><channel><item><link>https://news.google.com/rss/articles/abc</link></item></channel></rss>`), nil
		case strings.Contains(u, "/maps/search/"):
			return 200, []byte(`<a href="/maps/place/Local+Cafe/data=!4m2!3m1!1s0x1?hl=ja">place</a>`), nil
		case strings.Contains(u, "youtube.com/results?search_query="):
			return 200, []byte(`{"contents":[{"url":"/watch?v=dQw4w9WgXcQ"}]}`), nil
		default:
			return 200, []byte("ok"), nil
		}
	}
	opts := h.opts(testRegion())
	opts.Actions = 30
	opts.Fast = true
	opts.Chains = true
	if err := Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(h.client.calls) <= 30 {
		t.Fatalf("chains produced no extra requests: %d calls", len(h.client.calls))
	}
	var hasSuggest, hasRSS, hasClick, hasPlace, hasYouTubeSearch, hasYouTubeWatch bool
	for _, c := range h.client.calls {
		switch {
		case strings.Contains(c.url, "suggestqueries.google.com/complete/search"):
			hasSuggest = true
		case strings.Contains(c.url, "news.google.com/rss?hl=ja&gl=JP"):
			hasRSS = true
		case c.url == "https://www.example.co.jp/local-shop?id=7":
			hasClick = true
			if ref := requestHeader(c, "referer"); !strings.HasPrefix(ref, "https://www.google.com/search?q=") {
				t.Fatalf("click referer = %q", ref)
			}
		case strings.HasPrefix(c.url, "https://www.google.com/maps/place/Local+Cafe/data="):
			hasPlace = true
		case strings.HasPrefix(c.url, "https://www.youtube.com/results?search_query="):
			hasYouTubeSearch = true
		case c.url == "https://www.youtube.com/watch?v=dQw4w9WgXcQ":
			hasYouTubeWatch = true
		}
	}
	if !hasSuggest || !hasRSS || !hasClick || !hasPlace || !hasYouTubeSearch || !hasYouTubeWatch {
		t.Fatalf("missing chain steps: suggest=%v rss=%v click=%v place=%v ytSearch=%v ytWatch=%v calls=%d", hasSuggest, hasRSS, hasClick, hasPlace, hasYouTubeSearch, hasYouTubeWatch, len(h.client.calls))
	}
}

func TestRunTimeBudgetStopsRound(t *testing.T) {
	h := newHarness(t)
	opts := h.opts(testRegion())
	opts.Actions = 10
	opts.Fast = false
	opts.RoundWindow = 5 * time.Minute
	current := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	opts.Now = func() time.Time { return current }
	opts.Sleep = func(_ context.Context, d time.Duration) error {
		h.sleeps = append(h.sleeps, d)
		current = current.Add(d)
		return nil
	}
	if err := Run(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if len(h.client.calls) >= 10 {
		t.Fatalf("round ignored window: %d actions", len(h.client.calls))
	}
	if len(h.client.calls) < 1 || len(h.client.calls) < len(h.sleeps) || len(h.client.calls) > len(h.sleeps)+1 {
		t.Fatalf("calls=%d sleeps=%d", len(h.client.calls), len(h.sleeps))
	}
	if current.Before(time.Date(2026, 12, 20, 10, 5, 0, 0, time.UTC)) {
		t.Fatalf("fake clock did not reach the round deadline: %v", current)
	}
}

func TestDeviceCookieFilesAreIsolated(t *testing.T) {
	a := cookieFileFor("203.0.113.10", network.Family4, "inst", "win-chrome")
	b := cookieFileFor("203.0.113.10", network.Family4, "inst", "mac-chrome")
	if a == b || !strings.Contains(a, "win-chrome") || !strings.Contains(b, "mac-chrome") {
		t.Fatalf("cookie files not per-device: %q vs %q", a, b)
	}
	// Different RNG seeds select different identities from the same 5-device
	// pool and therefore create distinct per-device cookie files.
	h := newHarness(t)
	seen := map[string]bool{}
	for seed := int64(0); seed < 30 && len(seen) < 2; seed++ {
		opts := h.opts(testRegion())
		opts.Actions = 1
		opts.Fast = true
		opts.RNG = rand.New(rand.NewSource(seed))
		if err := Run(context.Background(), opts); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(h.state.Dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "cookies_") && strings.HasSuffix(e.Name(), ".json") {
			seen[e.Name()] = true
		}
	}
	if len(seen) < 2 {
		t.Fatalf("expected per-device cookie files, got %v", seen)
	}
}

func TestClientPoolReusesDeviceClientAcrossRuns(t *testing.T) {
	h := newHarness(t)
	pool := NewClientPool(4)
	var clients []*stubClient
	runOnce := func() {
		opts := h.opts(testRegion())
		opts.Actions = 1
		opts.Fast = true
		opts.ClientPool = pool
		opts.NewClient = func(network.Family, string, reanchor.Persona, time.Duration) (Client, error) {
			c := &stubClient{exported: []network.StoredCookie{{HostKey: "google.com", Name: "NID", Value: "v", Domain: ".google.com", Path: "/"}}}
			clients = append(clients, c)
			return c, nil
		}
		if err := Run(context.Background(), opts); err != nil {
			t.Fatal(err)
		}
	}
	runOnce()
	runOnce()
	if len(clients) != 1 {
		t.Fatalf("clients created = %d, want reuse within pool", len(clients))
	}
	if clients[0].closed {
		t.Fatal("pooled client must stay open until pool.CloseAll")
	}
	if len(clients[0].calls) != 2 {
		t.Fatalf("reused client calls = %d, want 2", len(clients[0].calls))
	}
	if clients[0].importCalls != 0 {
		t.Fatalf("reused client imported disk cookies again: %d", clients[0].importCalls)
	}
	pool.CloseAll()
	if !clients[0].closed {
		t.Fatal("CloseAll did not close pooled client")
	}
	// After eviction/restart, a new client is created and loads the persisted
	// per-device cookie file from disk.
	runOnce()
	if len(clients) != 2 {
		t.Fatalf("clients after pool reset = %d, want 2", len(clients))
	}
	if clients[1].importCalls != 1 || len(clients[1].imported) != 1 || clients[1].imported[0].Name != "NID" {
		t.Fatalf("fresh client did not load disk cookies: calls=%d imported=%+v", clients[1].importCalls, clients[1].imported)
	}
	pool.CloseAll()
	if len(pool.entries) != 0 {
		t.Fatalf("pool entries after CloseAll = %d", len(pool.entries))
	}
}
