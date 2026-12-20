package target

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sort"
	"strings"
	"time"

	"googlenotcn/internal/dataset"
	"googlenotcn/internal/geoip"
	"googlenotcn/internal/network"
	"googlenotcn/internal/state"
)

const (
	// AutoCacheTTL keeps a successful IPv4-derived target stable for a day.
	AutoCacheTTL        = 24 * time.Hour
	autoCacheRetention  = 30 * 24 * time.Hour
	maxAutoCacheEntries = 64
	autoCacheFile       = "auto_targets.json"
)

// Store is the subset of *dataset.Store used to resolve targets.
type Store interface {
	ResolveRegion(ctx context.Context, ref string) (*dataset.Region, error)
	FindNearestRegion(ctx context.Context, countryCode string, lat, lon float64) (*dataset.Region, error)
}

// GeoLocator is implemented by *geoip.Locator.
type GeoLocator interface {
	Lookup(ctx context.Context, ip string, family network.Family, iface string) (geoip.Result, error)
}

// Result is the target for one correction round. EgressIP is set only in
// automatic mode and always contains the locator's public IPv4.
type Result struct {
	Region   *dataset.Region
	EgressIP string
	Auto     bool
	Cached   bool
	Source   string
	Mode     string // explicit, library, dynamic, cache
}

// Config configures a Resolver. Empty ExplicitRef enables automatic mode.
type Config struct {
	Store       Store
	State       *state.Store
	ExplicitRef string
	Interface   string
	Logger      *slog.Logger
	Now         func() time.Time
	DetectIP    func(ctx context.Context, family network.Family, iface string, timeout time.Duration) (string, error)
	Locator     GeoLocator
}

// Resolver resolves an explicit region or an automatic target derived from
// the public IPv4 address. IPv6 never participates in automatic location.
type Resolver struct {
	store       Store
	state       *state.Store
	explicitRef string
	iface       string
	logger      *slog.Logger
	now         func() time.Time
	detectIP    func(ctx context.Context, family network.Family, iface string, timeout time.Duration) (string, error)
	locator     GeoLocator
}

func NewResolver(cfg Config) *Resolver {
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	detect := cfg.DetectIP
	if detect == nil {
		detect = network.DetectPublicIP
	}
	locator := cfg.Locator
	if locator == nil {
		locator = geoip.NewLocator()
	}
	return &Resolver{
		store:       cfg.Store,
		state:       cfg.State,
		explicitRef: strings.TrimSpace(cfg.ExplicitRef),
		iface:       cfg.Interface,
		logger:      logger,
		now:         now,
		detectIP:    detect,
		locator:     locator,
	}
}

type cacheEntry struct {
	EgressIP    string         `json:"egress_ip"`
	Region      dataset.Region `json:"region"`
	Source      string         `json:"source,omitempty"`
	CountryCode string         `json:"country_code,omitempty"`
	GeoCity     string         `json:"geo_city,omitempty"`
	CheckedAt   time.Time      `json:"checked_at"`
}

type cacheFile struct {
	Version int                   `json:"version"`
	Targets map[string]cacheEntry `json:"targets"`
}

// Resolve returns the round target. Explicit mode never calls the IPv4
// locator; automatic mode always locates the public IPv4, even when only
// IPv6 correction is enabled.
func (r *Resolver) Resolve(ctx context.Context) (Result, error) {
	if r.store == nil {
		return Result{}, errors.New("target resolver has no dataset store")
	}
	if r.explicitRef != "" {
		region, err := r.store.ResolveRegion(ctx, r.explicitRef)
		if err != nil {
			return Result{}, fmt.Errorf("resolve region: %w", err)
		}
		return Result{Region: region, Mode: "explicit"}, nil
	}
	return r.resolveAuto(ctx)
}

func (r *Resolver) resolveAuto(ctx context.Context) (Result, error) {
	ip, err := r.detectIP(ctx, network.Family4, r.iface, 10*time.Second)
	if err != nil {
		return Result{}, fmt.Errorf("automatic location requires public IPv4: %w", err)
	}
	parsedIP := net.ParseIP(strings.TrimSpace(ip))
	if parsedIP == nil || !network.Family4.MatchesIP(parsedIP) {
		return Result{}, fmt.Errorf("automatic location requires public IPv4, got %q", ip)
	}
	ip = parsedIP.String()
	now := r.now().UTC()
	cache := r.loadCache()
	entry, hasEntry := cache.Targets[ip]
	if hasEntry {
		age := now.Sub(entry.CheckedAt)
		if age >= 0 && age < AutoCacheTTL && entry.Region.Ref != "" {
			region := entry.Region
			r.logger.Info("automatic target loaded from cache", "locator_ipv4", ip, "target", region.Ref, "age", age.Round(time.Minute).String())
			return Result{Region: &region, EgressIP: ip, Auto: true, Cached: true, Source: entry.Source, Mode: "cache"}, nil
		}
	}

	staleFallback := func(reason error) (Result, bool) {
		if hasEntry && entry.Region.Ref != "" {
			region := entry.Region
			r.logger.Warn("automatic location refresh failed; using cached target for this IPv4", "locator_ipv4", ip, "target", region.Ref, "err", reason)
			return Result{Region: &region, EgressIP: ip, Auto: true, Cached: true, Source: entry.Source, Mode: "cache"}, true
		}
		return Result{}, false
	}

	geo, err := r.locator.Lookup(ctx, ip, network.Family4, r.iface)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		if res, ok := staleFallback(err); ok {
			return res, nil
		}
		return Result{}, fmt.Errorf("geolocate public IPv4 %s: %w", ip, err)
	}

	region, mode, err := r.regionForGeo(ctx, geo)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		if res, ok := staleFallback(err); ok {
			return res, nil
		}
		return Result{}, err
	}
	r.logger.Info("automatic target detected",
		"locator_ipv4", ip,
		"target", region.Ref,
		"name", region.Name,
		"hl", region.HL,
		"gl", region.GL,
		"lat", region.Lat,
		"lon", region.Lon,
		"mode", mode,
		"geo_source", geo.Source,
		"geo_country", geo.CountryCode,
		"geo_city", geo.City,
	)
	if r.state != nil {
		cache.Targets[ip] = cacheEntry{
			EgressIP:    ip,
			Region:      *region,
			Source:      geo.Source,
			CountryCode: geo.CountryCode,
			GeoCity:     geo.City,
			CheckedAt:   now,
		}
		r.saveCache(cache, now)
	}
	return Result{Region: region, EgressIP: ip, Auto: true, Source: geo.Source, Mode: mode}, nil
}

func (r *Resolver) regionForGeo(ctx context.Context, geo geoip.Result) (*dataset.Region, string, error) {
	region, err := r.store.FindNearestRegion(ctx, geo.CountryCode, geo.Lat, geo.Lon)
	if err == nil {
		return region, "library", nil
	}
	var notIn *dataset.CountryNotInLibraryError
	if errors.As(err, &notIn) {
		return dynamicRegion(geo), "dynamic", nil
	}
	return nil, "", fmt.Errorf("resolve target region: %w", err)
}

// dynamicRegion builds a target for countries absent from the location
// library: geolocation coordinates, country gl, mapped language hl and no
// seed keyword file (keywords come from Google Trends only).
func dynamicRegion(geo geoip.Result) *dataset.Region {
	cc := strings.ToUpper(strings.TrimSpace(geo.CountryCode))
	if cc == "UK" {
		cc = "GB"
	}
	name := strings.TrimSpace(strings.TrimSpace(geo.Country) + " - " + strings.TrimSpace(geo.City))
	name = strings.Trim(name, " -")
	if name == "" {
		name = "AUTO-" + cc
	}
	return &dataset.Region{
		Ref:     "AUTO-" + cc,
		Country: cc,
		City:    strings.TrimSpace(geo.City),
		Name:    name,
		Lat:     geo.Lat,
		Lon:     geo.Lon,
		HL:      geoip.LocaleFor(cc),
		GL:      cc,
		Auto:    true,
	}
}

func (r *Resolver) loadCache() cacheFile {
	c := cacheFile{Version: 1, Targets: map[string]cacheEntry{}}
	if r.state == nil {
		return c
	}
	got, ok, err := state.ReadJSON[cacheFile](r.state.Path(autoCacheFile))
	if err != nil {
		r.logger.Warn("automatic target cache is invalid; rebuilding", "err", err)
		return c
	}
	if !ok || got.Version != 1 || got.Targets == nil {
		return c
	}
	return got
}

func (r *Resolver) saveCache(c cacheFile, now time.Time) {
	cutoff := now.Add(-autoCacheRetention)
	for ip, e := range c.Targets {
		if e.CheckedAt.Before(cutoff) {
			delete(c.Targets, ip)
		}
	}
	if len(c.Targets) > maxAutoCacheEntries {
		type pair struct {
			ip string
			at time.Time
		}
		all := make([]pair, 0, len(c.Targets))
		for ip, e := range c.Targets {
			all = append(all, pair{ip: ip, at: e.CheckedAt})
		}
		sort.Slice(all, func(i, j int) bool { return all[i].at.After(all[j].at) })
		for _, p := range all[maxAutoCacheEntries:] {
			delete(c.Targets, p.ip)
		}
	}
	c.Version = 1
	if err := r.state.WriteJSON(autoCacheFile, c); err != nil {
		r.logger.Warn("cannot persist automatic target cache", "err", err)
	}
}
