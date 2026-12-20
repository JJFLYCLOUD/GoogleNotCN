package geoip

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"googlenotcn/internal/network"
)

const (
	maxResponseBytes = 256 << 10
	defaultTimeout   = 8 * time.Second
)

// Result is a normalised public IP geolocation answer.
type Result struct {
	IP          string
	CountryCode string
	Country     string
	Region      string
	City        string
	Lat         float64
	Lon         float64
	Source      string
}

// Provider describes one HTTPS IP geolocation endpoint.
type Provider struct {
	Name        string
	URLTemplate string // contains {ip}
	Parse       func([]byte) (Result, error)
}

// Locator queries public IP geolocation providers through the selected
// address family and interface.
type Locator struct {
	Providers   []Provider
	Timeout     time.Duration
	DoerFactory func(family network.Family, iface string, timeout time.Duration) network.Doer
}

func NewLocator() *Locator { return &Locator{} }

// DefaultProviders are free, keyless HTTPS endpoints tried in order.
func DefaultProviders() []Provider {
	return []Provider{
		{Name: "ip.sb", URLTemplate: "https://api.ip.sb/geoip/{ip}", Parse: parseIPSB},
		{Name: "ipwho.is", URLTemplate: "https://ipwho.is/{ip}", Parse: parseIPWho},
		{Name: "geojs", URLTemplate: "https://get.geojs.io/v1/ip/geo/{ip}.json", Parse: parseGeoJS},
	}
}

func (l *Locator) Lookup(ctx context.Context, ip string, family network.Family, iface string) (Result, error) {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return Result{}, fmt.Errorf("invalid IP address %q", ip)
	}
	if !family.MatchesIP(parsed) {
		return Result{}, fmt.Errorf("IP %s does not belong to %s", ip, family.Label())
	}
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	var doer network.Doer
	if l.DoerFactory != nil {
		doer = l.DoerFactory(family, iface, timeout)
	} else {
		client := network.NewHTTPClient(family, iface, timeout)
		defer client.CloseIdleConnections()
		doer = client
	}
	if doer == nil {
		return Result{}, errors.New("no HTTP client available for geolocation")
	}
	providers := l.Providers
	if len(providers) == 0 {
		providers = DefaultProviders()
	}
	ip = parsed.String()
	var errs []error
	for _, p := range providers {
		res, err := l.query(ctx, doer, p, ip, timeout)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.Name, err))
			continue
		}
		return res, nil
	}
	return Result{}, fmt.Errorf("geolocate %s: %w", ip, errors.Join(errs...))
}

func (l *Locator) query(ctx context.Context, doer network.Doer, p Provider, ip string, timeout time.Duration) (Result, error) {
	qctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	rawurl := strings.ReplaceAll(p.URLTemplate, "{ip}", ip)
	req, err := http.NewRequestWithContext(qctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("User-Agent", "GoogleNotCN/geoip")
	req.Header.Set("Accept", "application/json")
	resp, err := doer.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return Result{}, err
	}
	if len(body) > maxResponseBytes {
		return Result{}, errors.New("response too large")
	}
	if resp.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	res, err := p.Parse(body)
	if err != nil {
		return Result{}, err
	}
	res.Source = p.Name
	return validate(res, ip)
}

func validate(res Result, queriedIP string) (Result, error) {
	res.CountryCode = strings.ToUpper(strings.TrimSpace(res.CountryCode))
	if res.CountryCode == "UK" {
		res.CountryCode = "GB"
	}
	if len(res.CountryCode) != 2 || res.CountryCode[0] < 'A' || res.CountryCode[0] > 'Z' || res.CountryCode[1] < 'A' || res.CountryCode[1] > 'Z' {
		return Result{}, fmt.Errorf("invalid country code %q", res.CountryCode)
	}
	if res.IP != "" {
		got := net.ParseIP(strings.TrimSpace(res.IP))
		want := net.ParseIP(queriedIP)
		if got == nil || want == nil || !got.Equal(want) {
			return Result{}, fmt.Errorf("provider returned IP %q for queried %s", res.IP, queriedIP)
		}
	}
	res.IP = queriedIP
	if math.IsNaN(res.Lat) || math.IsInf(res.Lat, 0) || math.IsNaN(res.Lon) || math.IsInf(res.Lon, 0) {
		return Result{}, errors.New("invalid coordinates")
	}
	if res.Lat < -90 || res.Lat > 90 || res.Lon < -180 || res.Lon > 180 {
		return Result{}, fmt.Errorf("coordinates out of range: %v,%v", res.Lat, res.Lon)
	}
	if math.Abs(res.Lat) < 1e-9 && math.Abs(res.Lon) < 1e-9 {
		return Result{}, errors.New("provider has no usable coordinates")
	}
	res.Country = strings.TrimSpace(res.Country)
	res.Region = strings.TrimSpace(res.Region)
	res.City = strings.TrimSpace(res.City)
	return res, nil
}

// flexFloat accepts both JSON numbers and numeric strings (geojs uses strings).
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "null" || s == "" {
		*f = 0
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return err
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(str), 64)
		if err != nil {
			return fmt.Errorf("invalid number %q", str)
		}
		*f = flexFloat(v)
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("invalid number %s", s)
	}
	*f = flexFloat(v)
	return nil
}

func parseIPSB(body []byte) (Result, error) {
	var raw struct {
		IP          string  `json:"ip"`
		CountryCode string  `json:"country_code"`
		Country     string  `json:"country"`
		Region      string  `json:"region"`
		City        string  `json:"city"`
		Lat         float64 `json:"latitude"`
		Lon         float64 `json:"longitude"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Result{}, err
	}
	return Result{IP: raw.IP, CountryCode: raw.CountryCode, Country: raw.Country, Region: raw.Region, City: raw.City, Lat: raw.Lat, Lon: raw.Lon}, nil
}

func parseIPWho(body []byte) (Result, error) {
	var raw struct {
		Success     bool    `json:"success"`
		Message     string  `json:"message"`
		IP          string  `json:"ip"`
		CountryCode string  `json:"country_code"`
		Country     string  `json:"country"`
		Region      string  `json:"region"`
		City        string  `json:"city"`
		Lat         float64 `json:"latitude"`
		Lon         float64 `json:"longitude"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Result{}, err
	}
	if !raw.Success {
		if raw.Message == "" {
			raw.Message = "success=false"
		}
		return Result{}, errors.New(raw.Message)
	}
	return Result{IP: raw.IP, CountryCode: raw.CountryCode, Country: raw.Country, Region: raw.Region, City: raw.City, Lat: raw.Lat, Lon: raw.Lon}, nil
}

func parseGeoJS(body []byte) (Result, error) {
	var raw struct {
		IP          string    `json:"ip"`
		CountryCode string    `json:"country_code"`
		Country     string    `json:"country"`
		Region      string    `json:"region"`
		City        string    `json:"city"`
		Lat         flexFloat `json:"latitude"`
		Lon         flexFloat `json:"longitude"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return Result{}, err
	}
	return Result{IP: raw.IP, CountryCode: raw.CountryCode, Country: raw.Country, Region: raw.Region, City: raw.City, Lat: float64(raw.Lat), Lon: float64(raw.Lon)}, nil
}
