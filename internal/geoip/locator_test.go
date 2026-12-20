package geoip

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"googlenotcn/internal/network"
)

func TestLocaleFor(t *testing.T) {
	cases := map[string]string{
		"PL": "pl",
		"pl": "pl",
		"BR": "pt-BR",
		"CH": "de-CH",
		"CA": "en-CA",
		"GB": "en-GB",
		"UK": "en-GB",
		"US": "en-US",
		"JP": "ja",
		"CN": "zh-CN",
		"XK": "sq",
		"ZZ": "en",
		"":   "en",
	}
	for in, want := range cases {
		if got := LocaleFor(in); got != want {
			t.Errorf("LocaleFor(%q) = %q, want %q", in, got, want)
		}
	}
	for code, hl := range countryLocales {
		if len(code) != 2 || hl == "" {
			t.Errorf("invalid locale entry %q=%q", code, hl)
		}
	}
}

func testLocator(srv *httptest.Server) *Locator {
	return &Locator{
		Timeout: 2 * time.Second,
		DoerFactory: func(network.Family, string, time.Duration) network.Doer {
			return srv.Client()
		},
	}
}

func TestLookupFirstProvider(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/geoip/203.0.113.7" {
			t.Errorf("path = %q", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"ip":"203.0.113.7","country_code":"pl","country":"Poland","region":"Mazovia","city":"Warsaw","latitude":52.23,"longitude":21.01}`)
	}))
	defer srv.Close()
	l := testLocator(srv)
	l.Providers = []Provider{{Name: "test", URLTemplate: srv.URL + "/geoip/{ip}", Parse: parseIPSB}}
	res, err := l.Lookup(context.Background(), "203.0.113.7", network.Family4, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.CountryCode != "PL" || res.City != "Warsaw" || res.Lat != 52.23 || res.Source != "test" || res.IP != "203.0.113.7" {
		t.Fatalf("res = %+v", res)
	}
}

func TestLookupFallbackAndValidation(t *testing.T) {
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.Path)
		switch r.URL.Path {
		case "/bad-ip":
			_, _ = io.WriteString(w, `{"ip":"198.51.100.1","country_code":"DE","latitude":50,"longitude":10}`)
		case "/status":
			http.Error(w, "rate limited", http.StatusTooManyRequests)
		case "/who/203.0.113.7":
			_, _ = io.WriteString(w, `{"success":true,"ip":"203.0.113.7","country_code":"DE","country":"Germany","region":"Hesse","city":"Frankfurt","latitude":50.11,"longitude":8.68}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	l := testLocator(srv)
	l.Providers = []Provider{
		{Name: "bad-ip", URLTemplate: srv.URL + "/bad-ip", Parse: parseIPSB},
		{Name: "status", URLTemplate: srv.URL + "/status", Parse: parseIPSB},
		{Name: "who", URLTemplate: srv.URL + "/who/{ip}", Parse: parseIPWho},
	}
	res, err := l.Lookup(context.Background(), "203.0.113.7", network.Family4, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Source != "who" || res.CountryCode != "DE" || res.City != "Frankfurt" {
		t.Fatalf("res = %+v", res)
	}
	if len(hits) != 3 {
		t.Fatalf("hits = %v", hits)
	}

	// success=false must fall through and eventually error.
	l2 := testLocator(srv)
	l2.Providers = []Provider{{Name: "who-fail", URLTemplate: srv.URL + "/who-fail", Parse: parseIPWho}}
	// endpoint 404 is enough to produce an error.
	if _, err := l2.Lookup(context.Background(), "203.0.113.7", network.Family4, ""); err == nil {
		t.Fatal("expected error")
	}
}

func TestLookupWrongFamilyAndMissingCoords(t *testing.T) {
	var called bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		_, _ = io.WriteString(w, `{"ip":"203.0.113.7","country_code":"US","latitude":0,"longitude":0}`)
	}))
	defer srv.Close()
	l := testLocator(srv)
	l.Providers = []Provider{{Name: "zero", URLTemplate: srv.URL + "/ip/{ip}", Parse: parseIPSB}}
	// IPv4 address with Family6 must be rejected before any request.
	if _, err := l.Lookup(context.Background(), "203.0.113.7", network.Family6, ""); err == nil || called {
		t.Fatalf("wrong family: err=%v called=%v", err, called)
	}
	if _, err := l.Lookup(context.Background(), "not-an-ip", network.Family4, ""); err == nil {
		t.Fatal("invalid ip should fail")
	}
	if _, err := l.Lookup(context.Background(), "203.0.113.7", network.Family4, ""); err == nil || !strings.Contains(err.Error(), "coordinates") {
		t.Fatalf("zero coords err = %v", err)
	}
}

func TestGeoJSParsesStringCoordinates(t *testing.T) {
	body := `{"ip":"2001:db8::1","country_code":"NL","country":"Netherlands","region":"North Holland","city":"Amsterdam","latitude":"52.374","longitude":"4.8897"}`
	res, err := parseGeoJS([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if res.Lat != 52.374 || res.Lon != 4.8897 {
		t.Fatalf("res = %+v", res)
	}
	norm, err := validate(res, "2001:db8::1")
	if err != nil || norm.CountryCode != "NL" {
		t.Fatalf("norm=%+v err=%v", norm, err)
	}
}

func TestParseIPWhoFailure(t *testing.T) {
	if _, err := parseIPWho([]byte(`{"success":false,"message":"reserved range"}`)); err == nil {
		t.Fatal("expected error")
	}
}

func TestLocatorDefaultProvidersNotEmpty(t *testing.T) {
	ps := DefaultProviders()
	if len(ps) < 3 {
		t.Fatalf("providers = %v", ps)
	}
}
