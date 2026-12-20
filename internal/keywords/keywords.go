package keywords

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"googlenotcn/internal/dataset"
	"googlenotcn/internal/network"
	"googlenotcn/internal/state"
)

const (
	DefaultTrendsURL = "https://trends.google.com/trending/rss"
	trendsTTL        = 24 * time.Hour
	maxKeywords      = 100
)

// Fetcher is implemented by *network.BrowserClient.
type Fetcher interface {
	Fetch(ctx context.Context, rawurl string, headers []network.Header) (int, []byte, error)
}

// Provider merges Google Trends words with the upstream seed keyword file and
// caches the live list for 24 hours in the state directory.
type Provider struct {
	Store     *dataset.Store
	State     *state.Store
	Logger    *slog.Logger
	Now       func() time.Time
	TrendsURL string
}

type trendsCache struct {
	FetchedAt time.Time `json:"fetched_at"`
	Geo       string    `json:"geo"`
	Words     []string  `json:"words"`
}

func NewProvider(store *dataset.Store, st *state.Store, logger *slog.Logger) *Provider {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Provider{
		Store:     store,
		State:     st,
		Logger:    logger,
		Now:       time.Now,
		TrendsURL: DefaultTrendsURL,
	}
}

// Load returns keywords ordered as live/cached Trends first, then seed words,
// deduplicated and truncated to 100.
func (p *Provider) Load(ctx context.Context, region *dataset.Region, fetcher Fetcher, headers []network.Header) ([]string, string, error) {
	if p.Now == nil {
		p.Now = time.Now
	}
	if p.TrendsURL == "" {
		p.TrendsURL = DefaultTrendsURL
	}
	geo := region.GL
	if geo == "UK" {
		geo = "GB"
	}

	var seed []string
	var seedErr error
	if p.Store != nil && strings.TrimSpace(region.KeywordFile) != "" {
		seed, seedErr = p.Store.LoadSeedKeywords(ctx, region.KeywordFile)
		if seedErr != nil {
			p.Logger.Warn("seed keyword file unavailable", "file", region.KeywordFile, "err", seedErr)
		}
	}

	var trending []string
	var trendSource string
	var trendErr error
	cacheFile := "keyword_trends_" + geo + ".json"
	if p.State != nil {
		if cache, ok, err := state.ReadJSON[trendsCache](p.State.Path(cacheFile)); err == nil && ok && len(cache.Words) > 0 {
			age := p.Now().Sub(cache.FetchedAt)
			if age >= 0 && age < trendsTTL {
				trending = cache.Words
				trendSource = "cache"
			}
		} else if err != nil {
			p.Logger.Warn("trending keyword cache is invalid; refreshing", "err", err)
		}
	}
	if len(trending) == 0 && fetcher != nil {
		words, err := p.fetchTrending(ctx, geo, fetcher, headers)
		if err != nil {
			trendErr = err
			if len(seed) > 0 {
				p.Logger.Warn("Google Trends fetch failed; using seed keywords only", "geo", geo, "err", err)
			} else {
				p.Logger.Warn("Google Trends fetch failed and no seed keywords exist for this region", "geo", geo, "err", err)
			}
		} else if len(words) > 0 {
			trending = words
			trendSource = "trends"
			if p.State != nil {
				if err := p.State.WriteJSON(cacheFile, trendsCache{FetchedAt: p.Now().UTC(), Geo: geo, Words: words}); err != nil {
					p.Logger.Warn("cannot cache trending keywords", "err", err)
				}
			}
		}
	}

	merged := mergeKeywords(trending, seed, maxKeywords)
	if len(merged) == 0 {
		return nil, "none", errors.Join(
			fmt.Errorf("no keywords available for %s (seed error: %v)", region.Ref, seedErr),
			trendErr,
		)
	}
	parts := make([]string, 0, 3)
	if len(trending) > 0 {
		parts = append(parts, "trends="+trendSource)
	} else {
		parts = append(parts, "trends=unavailable")
	}
	if len(seed) > 0 {
		parts = append(parts, "seed")
	}
	return merged, strings.Join(parts, "+"), nil
}

func (p *Provider) fetchTrending(ctx context.Context, geo string, fetcher Fetcher, headers []network.Header) ([]string, error) {
	u := p.TrendsURL
	if !strings.Contains(u, "?") {
		u += "?geo=" + geo
	}
	if len(headers) == 0 {
		headers = []network.Header{
			{Name: "user-agent", Value: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/150.0.0.0 Safari/537.36"},
			{Name: "accept", Value: "application/rss+xml,application/xml;q=0.9,*/*;q=0.8"},
			{Name: "accept-language", Value: "en-US,en;q=0.9"},
		}
	}
	status, body, err := fetcher.Fetch(ctx, u, headers)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("trends RSS HTTP %d", status)
	}
	return parseTrendsRSS(body)
}

type rssFeed struct {
	Channel struct {
		Items []struct {
			Title string `xml:"title"`
		} `xml:"item"`
	} `xml:"channel"`
}

func parseTrendsRSS(data []byte) ([]string, error) {
	var feed rssFeed
	if err := xml.Unmarshal(data, &feed); err != nil {
		return nil, fmt.Errorf("parse trends RSS: %w", err)
	}
	out := make([]string, 0, len(feed.Channel.Items))
	for _, it := range feed.Channel.Items {
		t := strings.TrimSpace(it.Title)
		if t != "" {
			out = append(out, t)
		}
	}
	return out, nil
}

func mergeKeywords(trending, seed []string, limit int) []string {
	seen := make(map[string]bool, len(trending)+len(seed))
	out := make([]string, 0, len(trending)+len(seed))
	add := func(list []string) {
		for _, w := range list {
			w = strings.TrimSpace(w)
			if w == "" || seen[w] {
				continue
			}
			seen[w] = true
			out = append(out, w)
			if len(out) >= limit {
				return
			}
		}
	}
	add(trending)
	if len(out) < limit {
		add(seed)
	}
	return out
}
