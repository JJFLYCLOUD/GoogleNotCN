package reanchor

import (
	"math"
	"math/rand"
	"net/url"
	"strings"
	"testing"
	"time"

	"googlenotcn/internal/dataset"
	"googlenotcn/internal/network"
)

func TestPoolForIPIsDeterministicAndDistinct(t *testing.T) {
	a := PoolForIP("203.0.113.10")
	b := PoolForIP("203.0.113.10")
	c := PoolForIP("203.0.113.11")
	if len(a) != 5 || DefaultDeviceCount != 5 {
		t.Fatalf("default pool size = %d (default constant %d), want 5", len(a), DefaultDeviceCount)
	}
	seen := map[string]bool{}
	for i := range a {
		if a[i].Name != b[i].Name {
			t.Fatalf("pool not deterministic: %v vs %v", a, b)
		}
		if seen[a[i].Name] {
			t.Fatalf("duplicate persona in pool: %v", a)
		}
		seen[a[i].Name] = true
	}
	same := true
	for i := range a {
		if a[i].Name != c[i].Name {
			same = false
		}
	}
	if same {
		t.Fatalf("different IPs produced identical pool: %v", a)
	}
	// Device count is caller-selectable and clamped to the roster size.
	if got := PoolForIP("203.0.113.10", 1); len(got) != 1 {
		t.Fatalf("count 1 pool = %v", got)
	}
	if got := PoolForIP("203.0.113.10", 8); len(got) != len(Personas) {
		t.Fatalf("count 8 pool = %d", len(got))
	}
	if got := PoolForIP("203.0.113.10", 99); len(got) != len(Personas) {
		t.Fatalf("count 99 pool = %d", len(got))
	}
	if got := PoolForIP("203.0.113.10", 0); len(got) != 1 {
		t.Fatalf("count 0 pool = %d", len(got))
	}
	// A larger pool extends the smaller deterministic ranking.
	five := PoolForIP("203.0.113.10", 5)
	eight := PoolForIP("203.0.113.10", 8)
	for i := range five {
		if five[i].Name != eight[i].Name {
			t.Fatalf("pool ordering changed with size: %v vs %v", five, eight)
		}
	}
}

func TestPersonaProfilesMatchUAs(t *testing.T) {
	for _, p := range Personas {
		if p.ProfileName == "" || p.UA == "" || p.Weight <= 0 {
			t.Fatalf("incomplete persona %+v", p)
		}
		switch p.Browser {
		case "chrome":
			want := "Chrome/154."
			if !strings.Contains(p.UA, want) || p.ProfileName != "chrome_154" || p.ChromeMajor != 154 {
				t.Fatalf("%s: UA/profile mismatch: %q %q", p.Name, p.UA, p.ProfileName)
			}
		case "firefox":
			if !strings.Contains(p.UA, "Firefox/148.0") || p.ProfileName != "firefox_148" {
				t.Fatalf("%s: %q %q", p.Name, p.UA, p.ProfileName)
			}
		case "safari":
			if !strings.Contains(p.UA, "Safari/") {
				t.Fatalf("%s: %q", p.Name, p.UA)
			}
			if p.Platform == "ios" && (!strings.Contains(p.UA, "Version/26.0") || p.ProfileName != "safari_ios_26_0") {
				t.Fatalf("%s: %q %q", p.Name, p.UA, p.ProfileName)
			}
			if p.Platform == "macos" && (!strings.Contains(p.UA, "Version/27.2") || p.ProfileName != "safari_27_2") {
				t.Fatalf("%s: %q %q", p.Name, p.UA, p.ProfileName)
			}
		default:
			t.Fatalf("unknown browser %q", p.Browser)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestPickPersonaRespectsPool(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	pool := Personas[:3]
	counts := map[string]int{}
	for i := 0; i < 5000; i++ {
		p := PickPersona(rng, pool)
		counts[p.Name]++
	}
	for _, p := range pool {
		if counts[p.Name] == 0 {
			t.Fatalf("persona %s never picked: %v", p.Name, counts)
		}
	}
	if counts["win-chrome"] <= counts["mac-chrome"] {
		t.Fatalf("weights not reflected: %v", counts)
	}
}

func TestHomeAnchorStableAndBounded(t *testing.T) {
	const lat, lon = 35.6812, 139.7671
	lat1, lon1 := HomeForIP("203.0.113.10", "JP/Tokyo", lat, lon)
	lat2, lon2 := HomeForIP("203.0.113.10", "JP/Tokyo", lat, lon)
	if lat1 != lat2 || lon1 != lon2 {
		t.Fatal("home not stable")
	}
	if math.Abs(lat1-lat) > 0.0120001 || math.Abs(lon1-lon) > 0.0120001 {
		t.Fatalf("home outside ±0.012 degrees: %v,%v", lat1, lon1)
	}
	for i := 0; i < 200; i++ {
		ip := "198.51.100." + itoa(i)
		la, lo := HomeForIP(ip, "JP/Tokyo", lat, lon)
		if math.Abs(la-lat) > 0.0120001 || math.Abs(lo-lon) > 0.0120001 {
			t.Fatalf("%s home outside bounds: %v,%v", ip, la, lo)
		}
	}
	otherLat, _ := HomeForIP("203.0.113.11", "JP/Tokyo", lat, lon)
	if otherLat == lat1 {
		t.Fatal("different IPs produced identical home lat")
	}
}

func TestJitterBounds(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for i := 0; i < 1000; i++ {
		got := JitterCoord(10.123456, rng)
		if math.Abs(got-10.123456) > 0.0001001 {
			t.Fatalf("coord jitter out of bounds: %v", got)
		}
		j := JitterSeconds(rng)
		if j < 0 || j > 180 {
			t.Fatalf("jitter seconds = %d", j)
		}
	}
}

func TestTargetLocalHourAndActionBudget(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	if h := TargetLocalHour(139.7671, now); h != 9 {
		t.Fatalf("Tokyo local hour = %d, want 9", h)
	}
	if h := TargetLocalHour(-122.0, now); h != 15 {
		t.Fatalf("UTC-8 local hour = %d, want 15 (previous day)", h)
	}
	type bounds struct {
		minA, maxA int
		window     time.Duration
	}
	checks := map[int]bounds{
		0: {2, 4, 30 * time.Minute}, 5: {2, 4, 30 * time.Minute},
		6: {6, 10, 45 * time.Minute}, 8: {6, 10, 45 * time.Minute},
		9: {10, 16, 50 * time.Minute}, 11: {10, 16, 50 * time.Minute},
		12: {12, 18, 50 * time.Minute}, 17: {12, 18, 50 * time.Minute},
		18: {12, 20, 50 * time.Minute}, 22: {12, 20, 50 * time.Minute},
		23: {5, 8, 40 * time.Minute},
	}
	for hour, b := range checks {
		for seed := int64(0); seed < 50; seed++ {
			rng := rand.New(rand.NewSource(seed))
			a, w := PickActionBudget(hour, rng)
			if a < b.minA || a > b.maxA {
				t.Fatalf("hour %d seed %d: actions=%d outside [%d,%d]", hour, seed, a, b.minA, b.maxA)
			}
			if w != b.window {
				t.Fatalf("hour %d: window=%v want %v", hour, w, b.window)
			}
		}
	}
	// Negative / out-of-range hours wrap safely.
	rng := rand.New(rand.NewSource(1))
	if a, _ := PickActionBudget(-1, rng); a < 5 || a > 8 {
		t.Fatalf("hour -1 actions = %d, want wrapped hour 23 range", a)
	}
}

func TestFlowURLBuilders(t *testing.T) {
	region := &dataset.Region{HL: "ja", GL: "JP"}
	suggest := SearchSuggestURL(region, "東京 天気")
	u, err := url.Parse(suggest)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "suggestqueries.google.com" || u.Path != "/complete/search" || u.Query().Get("client") != "chrome" || u.Query().Get("hl") != "ja" || u.Query().Get("gl") != "JP" || u.Query().Get("q") != "東京 天気" {
		t.Fatalf("suggest URL = %s", suggest)
	}
	rssURL := NewsRSSURL(region)
	u, err = url.Parse(rssURL)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "news.google.com" || u.Path != "/rss" || u.Query().Get("hl") != "ja" || u.Query().Get("gl") != "JP" || u.Query().Get("ceid") != "JP:ja" {
		t.Fatalf("news RSS URL = %s (query %v)", rssURL, u.Query())
	}
	uk := &dataset.Region{HL: "en", GL: "GB"}
	if got := NewsRSSURL(uk); !strings.Contains(got, "gl=GB") || !strings.Contains(got, "ceid=GB%3Aen") {
		t.Fatalf("UK news RSS URL = %s", got)
	}
	viewport := MapsViewportURL(region, 34.6937, 135.5023)
	u, err = url.Parse(viewport)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "www.google.com" || !strings.HasPrefix(u.Path, "/maps/@34.693700,135.502300,15z") || u.Query().Get("hl") != "ja" {
		t.Fatalf("maps viewport URL = %s", viewport)
	}
	yt := YouTubeSearchURL(region, "大阪 ラーメン")
	u, err = url.Parse(yt)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "www.youtube.com" || u.Path != "/results" || u.Query().Get("search_query") != "大阪 ラーメン" || u.Query().Get("hl") != "ja" || u.Query().Get("gl") != "JP" {
		t.Fatalf("youtube search URL = %s", yt)
	}
}

func TestPickKindPlatformMatrix(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	desktopSeen := map[Kind]bool{}
	mobileSeen := map[Kind]bool{}
	for i := 0; i < 2000; i++ {
		desktopSeen[PickKind(rng, "windows")] = true
		mobileSeen[PickKind(rng, "android")] = true
	}
	if !desktopSeen[KindEco] || desktopSeen[KindNetprobe] {
		t.Fatalf("windows kinds = %v", desktopSeen)
	}
	if !mobileSeen[KindNetprobe] || mobileSeen[KindEco] {
		t.Fatalf("android kinds = %v", mobileSeen)
	}
	for _, k := range []Kind{KindSearch, KindNews, KindMaps, KindYouTube} {
		if !desktopSeen[k] || !mobileSeen[k] {
			t.Fatalf("kind %s missing: desktop=%v mobile=%v", k, desktopSeen, mobileSeen)
		}
	}
}

func TestAcceptLanguage(t *testing.T) {
	cases := []struct {
		hl, gl, want string
	}{
		{"ja", "JP", "ja-JP,ja;q=0.9,en-US;q=0.6,en;q=0.5"},
		{"en-US", "US", "en-US,en;q=0.9,en-US;q=0.6,en;q=0.5"},
		{"zh-HK", "MO", "zh-HK,zh;q=0.9,en-US;q=0.6,en;q=0.5"},
	}
	for _, c := range cases {
		got := AcceptLanguage(&dataset.Region{HL: c.hl, GL: c.gl})
		if got != c.want {
			t.Fatalf("%s/%s: got %q want %q", c.hl, c.gl, got, c.want)
		}
	}
}

func TestBuildURLs(t *testing.T) {
	rng := rand.New(rand.NewSource(11))
	region := &dataset.Region{HL: "ja", GL: "JP"}
	p := Personas[2] // android-chrome

	search := BuildURL(rng, KindSearch, p, region, "東京 天気", 0, 0)
	u, err := url.Parse(search)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "www.google.com" || u.Path != "/search" || u.Query().Get("q") != "東京 天気" || u.Query().Get("hl") != "ja" || u.Query().Get("gl") != "JP" {
		t.Fatalf("search URL = %s", search)
	}
	news := BuildURL(rng, KindNews, p, region, "x", 0, 0)
	if news != "https://news.google.com/home?hl=ja&gl=JP" {
		t.Fatalf("news URL = %s", news)
	}
	maps := BuildURL(rng, KindMaps, p, region, "近くのカフェ", 35.681234, 139.767123)
	u, err = url.Parse(maps)
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "www.google.com" || !strings.HasPrefix(u.Path, "/maps/search/") || !strings.HasSuffix(u.Path, "/@35.681234,139.767123,17z") {
		t.Fatalf("maps URL = %s", maps)
	}
	if u.Query().Get("hl") != "ja" || u.Query().Get("gl") != "JP" {
		t.Fatalf("maps query = %v", u.Query())
	}
	if got := BuildURL(rng, KindNetprobe, p, region, "", 0, 0); got != "https://connectivitycheck.gstatic.com/generate_204" {
		t.Fatalf("netprobe = %s", got)
	}
	if got := BuildURL(rng, KindYouTube, p, region, "", 0, 0); got != "https://www.youtube.com/?hl=ja&gl=JP" {
		t.Fatalf("youtube = %s", got)
	}
	eco := BuildURL(rng, KindEco, Personas[0], region, "", 0, 0)
	if !strings.HasPrefix(eco, "https://") || strings.Contains(eco, "{hl}") {
		t.Fatalf("eco = %s", eco)
	}
}

func TestMapLocalTermFallback(t *testing.T) {
	rng := rand.New(rand.NewSource(5))
	if got := MapLocalTerm(rng, "ja"); got == "" {
		t.Fatal("empty ja term")
	}
	// Unknown language falls back to English terms.
	en := map[string]bool{}
	for _, w := range mapLocalTerms["en"] {
		en[w] = true
	}
	for i := 0; i < 20; i++ {
		if got := MapLocalTerm(rng, "xx-YY"); !en[got] {
			t.Fatalf("fallback term %q not English", got)
		}
	}
}

func TestPickKeywordMapsUsesKeywordsWithoutLocalTemplate(t *testing.T) {
	rng := rand.New(rand.NewSource(13))
	keywords := []string{"wiadomość", "pogoda"}
	// Polish has no Maps template: even Maps actions must use Polish Trends keywords.
	for i := 0; i < 500; i++ {
		got := PickKeyword(rng, KindMaps, "pl", keywords)
		if got != "wiadomość" && got != "pogoda" {
			t.Fatalf("pl maps keyword = %q", got)
		}
	}
}

func TestPickKeywordMapsUsesLocalMostly(t *testing.T) {
	rng := rand.New(rand.NewSource(9))
	keywords := []string{"kw-a", "kw-b"}
	for i := 0; i < 200; i++ {
		got := PickKeyword(rng, KindMaps, "ja", keywords)
		if got == "" {
			t.Fatal("empty keyword")
		}
	}
	if got := PickKeyword(rng, KindSearch, "ja", keywords); got != "kw-a" && got != "kw-b" {
		t.Fatalf("search keyword = %q", got)
	}
}

func hasHeader(h []network.Header, name string) bool {
	for _, x := range h {
		if x.Name == name {
			return true
		}
	}
	return false
}

func TestNavigationHeaders(t *testing.T) {
	region := &dataset.Region{HL: "ja", GL: "JP"}
	chrome := Personas[0]
	json := "https://www.google.com/search?q=x&hl=ja&gl=JP"

	direct := BuildNavigationHeaders(chrome, region, json, "")
	if direct[0].Name != "sec-ch-ua" || !hasHeader(direct, "sec-fetch-user") || hasHeader(direct, "referer") {
		t.Fatalf("chrome direct headers = %v", direct)
	}
	for _, h := range direct {
		if h.Name == "sec-fetch-site" && h.Value != "none" {
			t.Fatalf("site = %q", h.Value)
		}
	}
	if got := headerValue(direct, "accept-language"); got != "ja-JP,ja;q=0.9,en-US;q=0.6,en;q=0.5" {
		t.Fatalf("accept-language = %q", got)
	}

	same := BuildNavigationHeaders(chrome, region, "https://www.google.com/maps", "https://www.google.com/search?q=x")
	if !hasHeader(same, "referer") || headerValue(same, "sec-fetch-site") != "same-origin" {
		t.Fatalf("same-origin headers = %v", same)
	}
	sameSite := BuildNavigationHeaders(chrome, region, "https://news.google.com/home", "https://www.google.com/")
	if headerValue(sameSite, "sec-fetch-site") != "same-site" {
		t.Fatalf("same-site headers = %v", sameSite)
	}
	cross := BuildNavigationHeaders(chrome, region, "https://www.google.com/search", "https://example.com/")
	if headerValue(cross, "sec-fetch-site") != "cross-site" {
		t.Fatalf("cross-site headers = %v", cross)
	}

	firefox := BuildNavigationHeaders(Personas[4], region, json, "")
	if firefox[0].Name != "user-agent" || hasHeader(firefox, "sec-ch-ua") {
		t.Fatalf("firefox headers = %v", firefox)
	}
	safari := BuildNavigationHeaders(Personas[3], region, json, "")
	if safari[0].Name != "accept" || hasHeader(safari, "sec-ch-ua") {
		t.Fatalf("safari headers = %v", safari)
	}
	// No duplicate header names.
	for _, hs := range [][]network.Header{direct, same, firefox, safari} {
		seen := map[string]bool{}
		for _, h := range hs {
			if seen[h.Name] {
				t.Fatalf("duplicate header %q in %v", h.Name, hs)
			}
			seen[h.Name] = true
		}
	}
}

func headerValue(hs []network.Header, name string) string {
	for _, h := range hs {
		if h.Name == name {
			return h.Value
		}
	}
	return ""
}
