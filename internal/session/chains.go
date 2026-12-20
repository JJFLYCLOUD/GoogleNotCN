package session

import (
	"context"
	"encoding/xml"
	"errors"
	"html"
	"log/slog"
	mrand "math/rand"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"googlenotcn/internal/dataset"
	"googlenotcn/internal/reanchor"
)

var (
	hrefPattern         = regexp.MustCompile(`href="([^"]+)"`)
	bareURLPattern      = regexp.MustCompile(`https?://[^\s"'<>\\]+`)
	mapsPlacePattern    = regexp.MustCompile(`https://[a-z0-9.-]*google\.[a-z.]+/maps/place/[^"'\\<> ]+`)
	mapsPlaceRelPattern = regexp.MustCompile(`href="/maps/place/[^"]+"`)
	youTubeWatchPattern = regexp.MustCompile(`watch\?v=([A-Za-z0-9_-]{6,})`)
	youTubeVideoPattern = regexp.MustCompile(`"videoId":"([A-Za-z0-9_-]{6,})"`)
	errChainBudgetStop  = errors.New("round budget reached")
)

type chainEnv struct {
	ctx      context.Context
	client   Client
	persona  reanchor.Persona
	region   *dataset.Region
	rng      *mrand.Rand
	logger   *slog.Logger
	sleep    func(ctx context.Context, d time.Duration) error
	fast     bool
	now      func() time.Time
	deadline time.Time
}

func (e *chainEnv) canContinue() bool {
	return e.ctx.Err() == nil && e.now().Before(e.deadline)
}

// dwell waits inside a chain. It returns errChainBudgetStop when the round
// window is exhausted, and the context error when cancelled.
func (e *chainEnv) dwell(minSeconds, maxSeconds int) error {
	if !e.canContinue() {
		return errChainBudgetStop
	}
	var d time.Duration
	if e.fast {
		d = time.Duration(120+e.rng.Intn(250)) * time.Millisecond
	} else {
		d = time.Duration(minSeconds+e.rng.Intn(maxSeconds-minSeconds+1)) * time.Second
	}
	if err := e.sleep(e.ctx, d); err != nil {
		return err
	}
	if !e.canContinue() {
		return errChainBudgetStop
	}
	return nil
}

func (e *chainEnv) fetchStep(step, target, referer string) (int, []byte, error) {
	if !e.canContinue() {
		return 0, nil, errChainBudgetStop
	}
	headers := reanchor.BuildNavigationHeaders(e.persona, e.region, target, referer)
	start := e.now()
	status, body, err := e.client.Fetch(e.ctx, target, headers)
	elapsed := e.now().Sub(start)
	if err != nil {
		e.logger.Warn("chain step failed", "step", step, "err", err, "elapsed_ms", elapsed.Milliseconds())
		return status, body, err
	}
	e.logger.Info("chain step executed", "step", step, "status", status, "elapsed_ms", elapsed.Milliseconds())
	return status, body, nil
}

// pre runs lightweight preparation steps before the primary navigation.
func (e *chainEnv) pre(kind reanchor.Kind, keyword string, lat, lon float64) {
	if !e.canContinue() {
		return
	}
	switch kind {
	case reanchor.KindSearch:
		target := reanchor.SearchSuggestURL(e.region, keyword)
		if status, _, err := e.fetchStep("search_suggest", target, ""); err != nil || status < 200 || status >= 400 {
			return
		}
		_ = e.dwell(1, 3)
	case reanchor.KindMaps:
		target := reanchor.MapsViewportURL(e.region, lat, lon)
		if status, _, err := e.fetchStep("maps_viewport", target, ""); err != nil || status < 200 || status >= 400 {
			return
		}
		_ = e.dwell(2, 5)
	}
}

// post runs a short click-through chain after a successful primary response.
func (e *chainEnv) post(kind reanchor.Kind, keyword string, lat, lon float64, primaryURL string, primaryBody []byte) {
	if !e.canContinue() {
		return
	}
	switch kind {
	case reanchor.KindSearch:
		candidates := ExtractSearchResultURLs(primaryBody)
		if len(candidates) == 0 {
			return
		}
		if len(candidates) > 4 {
			candidates = candidates[:4]
		}
		click := candidates[e.rng.Intn(len(candidates))]
		if err := e.dwell(3, 9); err != nil {
			return
		}
		if status, _, err := e.fetchStep("search_click", click, primaryURL); err == nil && status >= 200 && status < 400 {
			_ = e.dwell(4, 12)
		}
	case reanchor.KindNews:
		rssURL := reanchor.NewsRSSURL(e.region)
		status, body, err := e.fetchStep("news_rss", rssURL, "")
		if err != nil || status < 200 || status >= 300 {
			return
		}
		article := ExtractNewsArticleURL(body)
		if article == "" || e.dwell(2, 6) != nil {
			return
		}
		if status, _, err := e.fetchStep("news_article", article, primaryURL); err == nil && status >= 200 && status < 400 {
			_ = e.dwell(4, 12)
		}
	case reanchor.KindMaps:
		place := ExtractMapsPlaceURL(primaryBody)
		if place == "" || e.dwell(3, 8) != nil {
			return
		}
		if status, _, err := e.fetchStep("maps_place", place, primaryURL); err == nil && status >= 200 && status < 400 {
			_ = e.dwell(4, 12)
		}
	case reanchor.KindYouTube:
		searchURL := reanchor.YouTubeSearchURL(e.region, keyword)
		status, body, err := e.fetchStep("youtube_search", searchURL, primaryURL)
		if err != nil || status < 200 || status >= 400 {
			return
		}
		watch := ExtractYouTubeWatchURL(body)
		if watch == "" || e.dwell(2, 6) != nil {
			return
		}
		if status, _, err := e.fetchStep("youtube_watch", watch, searchURL); err == nil && status >= 200 && status < 400 {
			_ = e.dwell(4, 12)
		}
	}
}

// ExtractYouTubeWatchURL returns a canonical watch URL from a YouTube search
// response, if any video id is present in the HTML/JSON payload.
func ExtractYouTubeWatchURL(body []byte) string {
	m := youTubeWatchPattern.FindSubmatch(body)
	if len(m) < 2 {
		m = youTubeVideoPattern.FindSubmatch(body)
	}
	if len(m) < 2 {
		return ""
	}
	return "https://www.youtube.com/watch?v=" + string(m[1])
}

func isNonResultHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return true
	}
	h = strings.TrimPrefix(h, "www.")
	if strings.HasPrefix(h, "google.") || strings.Contains(h, ".google.") {
		return true
	}
	for _, suffix := range []string{
		"googleusercontent.com", "googleapis.com", "gstatic.com", "youtube.com", "ytimg.com",
		"ggpht.com", "googlevideo.com", "gvt1.com", "gvt2.com", "doubleclick.net",
		"googleadservices.com", "schema.org",
	} {
		if h == suffix || strings.HasSuffix(h, "."+suffix) {
			return true
		}
	}
	return false
}

var skipExtensions = map[string]bool{
	".js": true, ".css": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true,
	".svg": true, ".ico": true, ".webp": true, ".woff": true, ".woff2": true, ".ttf": true,
	".mp4": true, ".webm": true, ".mp3": true, ".zip": true,
}

func normalizeCandidate(raw string) string {
	raw = html.UnescapeString(strings.TrimSpace(raw))
	raw = strings.Trim(raw, `"'<>`)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "/url?") {
		if u, err := url.Parse("https://www.google.com" + raw); err == nil {
			raw = u.Query().Get("q")
		}
	} else if strings.HasPrefix(raw, "http") {
		if u, err := url.Parse(raw); err == nil && isNonResultHost(u.Hostname()) && strings.HasPrefix(u.Path, "/url") {
			raw = u.Query().Get("q")
		}
	}
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || isNonResultHost(u.Hostname()) {
		return ""
	}
	if skipExtensions[strings.ToLower(path.Ext(u.Path))] {
		return ""
	}
	return u.String()
}

// ExtractSearchResultURLs extracts non-Google result links from a Google
// search HTML page. Encrypted or JS-only pages yield an empty list.
func ExtractSearchResultURLs(body []byte) []string {
	text := string(body)
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		if c := normalizeCandidate(raw); c != "" && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	for _, m := range hrefPattern.FindAllStringSubmatch(text, 80) {
		add(m[1])
	}
	if len(out) == 0 {
		for _, m := range bareURLPattern.FindAllString(text, 40) {
			add(m)
		}
	}
	return out
}

type newsRSS struct {
	Channel struct {
		Items []struct {
			Link string `xml:"link"`
		} `xml:"item"`
	} `xml:"channel"`
}

// ExtractNewsArticleURL returns the first article link from Google News RSS.
func ExtractNewsArticleURL(body []byte) string {
	var feed newsRSS
	if err := xml.Unmarshal(body, &feed); err != nil {
		return ""
	}
	for _, it := range feed.Channel.Items {
		link := strings.TrimSpace(html.UnescapeString(it.Link))
		if strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://") {
			return link
		}
	}
	return ""
}

// ExtractMapsPlaceURL extracts one Google Maps place URL from a Maps search
// response, if the HTML contains a plain or escaped place link.
func ExtractMapsPlaceURL(body []byte) string {
	text := strings.ReplaceAll(string(body), `\u003d`, "=")
	text = strings.ReplaceAll(text, `\u0026`, "&")
	text = strings.ReplaceAll(text, `\/`, "/")
	m := mapsPlacePattern.FindString(text)
	if m == "" {
		if rel := mapsPlaceRelPattern.FindString(text); rel != "" {
			m = strings.TrimSuffix(strings.TrimPrefix(rel, `href="`), `"`)
		}
	}
	if m == "" {
		return ""
	}
	m = html.UnescapeString(strings.TrimRight(m, `),.;`))
	if strings.HasPrefix(m, "/") {
		m = "https://www.google.com" + m
	}
	u, err := url.Parse(m)
	if err != nil || !strings.Contains(strings.ToLower(u.Hostname()), "google.") || !strings.HasPrefix(u.Path, "/maps/place/") {
		return ""
	}
	return u.String()
}
