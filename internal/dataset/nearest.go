package dataset

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
)

// CountryNotInLibraryError means the upstream IP-Sentinel data has no city
// for the country. Callers may build a location-derived target instead.
type CountryNotInLibraryError struct {
	Country string
}

func (e *CountryNotInLibraryError) Error() string {
	return fmt.Sprintf("country %s is not in the IP-Sentinel location library", e.Country)
}

func libraryCountryEntries(m *rawMap, countryCode string) []cityEntry {
	code := strings.ToUpper(strings.TrimSpace(countryCode))
	if code == "UK" {
		code = "GB"
	}
	local := code
	if local == "GB" {
		// IP-Sentinel stores the United Kingdom under UK while Google uses GB.
		local = "UK"
	}
	var out []cityEntry
	for _, e := range m.entries() {
		if strings.EqualFold(e.Country, local) {
			out = append(out, e)
		}
	}
	return out
}

// FindNearestRegion returns the library city in countryCode closest to the
// given coordinates. When the country has no entry in the library it returns
// a *CountryNotInLibraryError.
func (s *Store) FindNearestRegion(ctx context.Context, countryCode string, lat, lon float64) (*Region, error) {
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return nil, fmt.Errorf("invalid coordinates %v,%v", lat, lon)
	}
	code := strings.ToUpper(strings.TrimSpace(countryCode))
	if code == "UK" {
		code = "GB"
	}
	if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
		return nil, fmt.Errorf("invalid country code %q", countryCode)
	}
	m, err := s.loadMap(ctx, false)
	if err != nil {
		return nil, err
	}
	candidates := libraryCountryEntries(m, code)
	if len(candidates) == 0 && s.Online {
		// The local map may predate a newly added country.
		if fresh, ferr := s.loadMap(ctx, true); ferr == nil {
			m = fresh
			candidates = libraryCountryEntries(m, code)
		} else {
			s.Logger.Warn("online map refresh failed while selecting nearest region", "country", code, "err", ferr)
		}
	}
	if len(candidates) == 0 {
		return nil, &CountryNotInLibraryError{Country: code}
	}
	var best *Region
	bestDist := math.MaxFloat64
	var errs []error
	for _, e := range candidates {
		reg, err := s.regionFromEntry(ctx, e)
		if err != nil {
			s.Logger.Warn("skip city while selecting nearest region", "country", code, "city", e.City, "err", err)
			errs = append(errs, fmt.Errorf("%s/%s: %w", e.Country, e.City, err))
			continue
		}
		d := haversineKM(lat, lon, reg.Lat, reg.Lon)
		if d < bestDist {
			bestDist = d
			best = reg
		}
	}
	if best == nil {
		return nil, fmt.Errorf("no usable city configuration for country %s: %w", code, errors.Join(errs...))
	}
	return best, nil
}

func haversineKM(lat1, lon1, lat2, lon2 float64) float64 {
	const earthRadiusKM = 6371.0088
	toRad := func(deg float64) float64 { return deg * math.Pi / 180 }
	dLat := toRad(lat2 - lat1)
	dLon := toRad(lon2 - lon1)
	a := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(toRad(lat1))*math.Cos(toRad(lat2))*math.Sin(dLon/2)*math.Sin(dLon/2)
	return earthRadiusKM * 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))
}
