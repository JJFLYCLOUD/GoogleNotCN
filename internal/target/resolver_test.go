package target

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"googlenotcn/internal/dataset"
	"googlenotcn/internal/geoip"
	"googlenotcn/internal/network"
	"googlenotcn/internal/state"
)

type fakeStore struct {
	explicit      *dataset.Region
	nearest       *dataset.Region
	nearestErr    error
	resolveCalls  int
	nearestCalls  int
	lastCountry   string
	lastLat       float64
	lastLon       float64
	explicitCalls int
}

func (f *fakeStore) ResolveRegion(_ context.Context, ref string) (*dataset.Region, error) {
	f.resolveCalls++
	if f.explicit == nil {
		return nil, errors.New("unexpected explicit resolve " + ref)
	}
	r := *f.explicit
	return &r, nil
}

func (f *fakeStore) FindNearestRegion(_ context.Context, country string, lat, lon float64) (*dataset.Region, error) {
	f.nearestCalls++
	f.lastCountry, f.lastLat, f.lastLon = country, lat, lon
	if f.nearestErr != nil {
		return nil, f.nearestErr
	}
	if f.nearest == nil {
		return nil, &dataset.CountryNotInLibraryError{Country: country}
	}
	r := *f.nearest
	return &r, nil
}

type fakeLocator struct {
	result geoip.Result
	err    error
	calls  int
	lastIP string
	family network.Family
	iface  string
}

func (f *fakeLocator) Lookup(_ context.Context, ip string, family network.Family, iface string) (geoip.Result, error) {
	f.calls++
	f.lastIP = ip
	f.family = family
	f.iface = iface
	if f.err != nil {
		return geoip.Result{}, f.err
	}
	r := f.result
	r.IP = ip
	return r, nil
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func koreaRegion() *dataset.Region {
	return &dataset.Region{Ref: "KR/Seoul", Country: "KR", State: "Default", City: "Seoul", Name: "South Korea - Seoul", Lat: 37.5665, Lon: 126.978, HL: "ko", GL: "KR", KeywordFile: "kw_KR.txt"}
}

func newTestResolver(t *testing.T, store Store, loc *fakeLocator, detect func(context.Context, network.Family, string, time.Duration) (string, error), now *time.Time) (*Resolver, *state.Store) {
	t.Helper()
	st, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return NewResolver(Config{
		Store:     store,
		State:     st,
		Interface: "eth0",
		Logger:    quiet(),
		Now:       func() time.Time { return *now },
		DetectIP:  detect,
		Locator:   loc,
	}), st
}

func fixedIP(ip string, calls *int, families *[]network.Family) func(context.Context, network.Family, string, time.Duration) (string, error) {
	return func(_ context.Context, f network.Family, _ string, _ time.Duration) (string, error) {
		*calls = *calls + 1
		*families = append(*families, f)
		return ip, nil
	}
}

func TestExplicitModeNeverDetectsOrGeolocates(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	store := &fakeStore{explicit: koreaRegion()}
	loc := &fakeLocator{}
	detectCalls := 0
	r, _ := newTestResolver(t, store, loc, func(context.Context, network.Family, string, time.Duration) (string, error) {
		detectCalls++
		return "203.0.113.9", nil
	}, &now)
	r.explicitRef = "JP/Osaka"
	res, err := r.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Region.Ref != "KR/Seoul" || res.Auto || res.EgressIP != "" || res.Mode != "explicit" {
		t.Fatalf("res = %+v", res)
	}
	if detectCalls != 0 || loc.calls != 0 || store.resolveCalls != 1 || store.nearestCalls != 0 {
		t.Fatalf("unexpected calls detect=%d geo=%d explicit=%d nearest=%d", detectCalls, loc.calls, store.resolveCalls, store.nearestCalls)
	}
}

func TestAutoModeUsesPublicIPv4AndCachesPerIP(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	store := &fakeStore{nearest: koreaRegion()}
	loc := &fakeLocator{result: geoip.Result{CountryCode: "KR", Country: "South Korea", Region: "Seoul", City: "Seoul", Lat: 37.566, Lon: 126.978, Source: "ip.sb"}}
	detectCalls := 0
	var detectFamilies []network.Family
	detect := fixedIP("203.0.113.44", &detectCalls, &detectFamilies)
	r, st := newTestResolver(t, store, loc, detect, &now)

	res, err := r.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Auto || res.Cached || res.Region.Ref != "KR/Seoul" || res.EgressIP != "203.0.113.44" || res.Source != "ip.sb" || res.Mode != "library" {
		t.Fatalf("res = %+v", res)
	}
	if detectCalls != 1 || len(detectFamilies) != 1 || detectFamilies[0] != network.Family4 {
		t.Fatalf("detect calls=%d families=%v, auto location must use IPv4 only", detectCalls, detectFamilies)
	}
	if loc.calls != 1 || loc.family != network.Family4 || loc.iface != "eth0" || loc.lastIP != "203.0.113.44" {
		t.Fatalf("locator = %+v", loc)
	}
	if store.lastCountry != "KR" || store.lastLat != 37.566 || store.lastLon != 126.978 {
		t.Fatalf("nearest args = %s %v %v", store.lastCountry, store.lastLat, store.lastLon)
	}
	if _, ok, err := state.ReadJSON[cacheFile](st.Path(autoCacheFile)); err != nil || !ok {
		t.Fatalf("cache not written ok=%v err=%v", ok, err)
	}

	// Inside 24h the same IPv4 reuses the cache without geolocation.
	now = now.Add(23 * time.Hour)
	res2, err := r.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res2.Cached || res2.Mode != "cache" || res2.Region.Ref != "KR/Seoul" || res2.EgressIP != "203.0.113.44" {
		t.Fatalf("res2 = %+v", res2)
	}
	if detectCalls != 2 || loc.calls != 1 || store.nearestCalls != 1 {
		t.Fatalf("cache miss: detect=%d geo=%d nearest=%d", detectCalls, loc.calls, store.nearestCalls)
	}

	// A different IPv4 triggers its own detection and lookup.
	detect = fixedIP("203.0.113.45", &detectCalls, &detectFamilies)
	r.detectIP = detect
	store.nearest = &dataset.Region{Ref: "JP/Tokyo", Country: "JP", City: "Tokyo", Lat: 35.68, Lon: 139.76, HL: "ja", GL: "JP", KeywordFile: "kw_JP.txt"}
	loc.result = geoip.Result{CountryCode: "JP", Country: "Japan", City: "Tokyo", Lat: 35.68, Lon: 139.76, Source: "ipwho.is"}
	res3, err := r.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res3.Region.Ref != "JP/Tokyo" || res3.EgressIP != "203.0.113.45" || loc.calls != 2 {
		t.Fatalf("res3 = %+v geo calls=%d", res3, loc.calls)
	}

	// After 24h the first IP is refreshed.
	now = now.Add(25 * time.Hour)
	loc.result = geoip.Result{CountryCode: "KR", Country: "South Korea", City: "Seoul", Lat: 37.566, Lon: 126.978, Source: "geojs"}
	detect = fixedIP("203.0.113.44", &detectCalls, &detectFamilies)
	r.detectIP = detect
	store.nearest = koreaRegion()
	res4, err := r.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res4.Cached || res4.Source != "geojs" || loc.calls != 3 {
		t.Fatalf("res4 = %+v geo calls=%d", res4, loc.calls)
	}
}

func TestAutoModeUnsupportedCountryUsesDynamicTarget(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	store := &fakeStore{nearestErr: &dataset.CountryNotInLibraryError{Country: "PL"}}
	loc := &fakeLocator{result: geoip.Result{CountryCode: "PL", Country: "Poland", Region: "Mazovia", City: "Warsaw", Lat: 52.23, Lon: 21.01, Source: "ip.sb"}}
	detectCalls := 0
	var fams []network.Family
	r, _ := newTestResolver(t, store, loc, fixedIP("198.51.100.8", &detectCalls, &fams), &now)
	res, err := r.Resolve(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	reg := res.Region
	if res.Mode != "dynamic" || !res.Auto || res.EgressIP != "198.51.100.8" {
		t.Fatalf("res = %+v", res)
	}
	if reg.Ref != "AUTO-PL" || reg.Country != "PL" || reg.GL != "PL" || reg.HL != "pl" || reg.Lat != 52.23 || reg.Lon != 21.01 {
		t.Fatalf("region = %+v", reg)
	}
	if reg.KeywordFile != "" || !reg.Auto || reg.Name != "Poland - Warsaw" {
		t.Fatalf("region metadata = %+v", reg)
	}
}

func TestAutoModeMissingIPv4Fails(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	store := &fakeStore{nearest: koreaRegion()}
	loc := &fakeLocator{}
	r, _ := newTestResolver(t, store, loc, func(context.Context, network.Family, string, time.Duration) (string, error) {
		return "", errors.New("no IPv4 route")
	}, &now)
	_, err := r.Resolve(context.Background())
	if err == nil || !strings.Contains(err.Error(), "public IPv4") {
		t.Fatalf("err = %v", err)
	}
	if loc.calls != 0 {
		t.Fatalf("geolocator should not be called: %d", loc.calls)
	}
}

func TestAutoModeStaleCacheFallbackOnLookupFailure(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	store := &fakeStore{nearest: koreaRegion()}
	loc := &fakeLocator{result: geoip.Result{CountryCode: "KR", Country: "South Korea", City: "Seoul", Lat: 37.566, Lon: 126.978, Source: "ip.sb"}}
	detectCalls := 0
	var fams []network.Family
	r, _ := newTestResolver(t, store, loc, fixedIP("203.0.113.44", &detectCalls, &fams), &now)
	if _, err := r.Resolve(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Expire the cache and fail every geolocation provider.
	now = now.Add(25 * time.Hour)
	loc.err = errors.New("all providers down")
	res, err := r.Resolve(context.Background())
	if err != nil {
		t.Fatalf("stale cache should be used: %v", err)
	}
	if !res.Cached || res.Mode != "cache" || res.Region.Ref != "KR/Seoul" || res.EgressIP != "203.0.113.44" {
		t.Fatalf("res = %+v", res)
	}
	if loc.calls != 2 || store.nearestCalls != 1 {
		t.Fatalf("geo calls=%d nearest=%d", loc.calls, store.nearestCalls)
	}

	// A new IPv4 with failing geolocation has no usable cache and must fail.
	detectCalls2 := 0
	r.detectIP = fixedIP("203.0.113.99", &detectCalls2, &fams)
	if _, err := r.Resolve(context.Background()); err == nil {
		t.Fatal("new IP with failed lookup should fail")
	}
}

func TestAutoCacheFileLocationAndTTLConstants(t *testing.T) {
	if autoCacheFile != "auto_targets.json" {
		t.Fatalf("cache file = %q", autoCacheFile)
	}
	// Cache pruning: old entries are removed when saving.
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	st, _ := state.New(t.TempDir())
	old := cacheFile{Version: 1, Targets: map[string]cacheEntry{
		"old": {EgressIP: "old", Region: dataset.Region{Ref: "OLD/X"}, CheckedAt: now.Add(-40 * 24 * time.Hour)},
	}}
	if err := st.WriteJSON(autoCacheFile, old); err != nil {
		t.Fatal(err)
	}
	store := &fakeStore{nearest: koreaRegion()}
	loc := &fakeLocator{result: geoip.Result{CountryCode: "KR", Country: "South Korea", City: "Seoul", Lat: 37.566, Lon: 126.978, Source: "ip.sb"}}
	detectCalls := 0
	var fams []network.Family
	r := NewResolver(Config{Store: store, State: st, Logger: quiet(), Now: func() time.Time { return now }, DetectIP: fixedIP("203.0.113.44", &detectCalls, &fams), Locator: loc})
	if _, err := r.Resolve(context.Background()); err != nil {
		t.Fatal(err)
	}
	c, ok, err := state.ReadJSON[cacheFile](st.Path(autoCacheFile))
	if err != nil || !ok {
		t.Fatalf("cache read ok=%v err=%v", ok, err)
	}
	if _, exists := c.Targets["old"]; exists {
		t.Fatalf("old cache entry was not pruned: %+v", c.Targets)
	}
	if _, exists := c.Targets["203.0.113.44"]; !exists {
		t.Fatalf("new cache entry missing: %+v", c.Targets)
	}
}
