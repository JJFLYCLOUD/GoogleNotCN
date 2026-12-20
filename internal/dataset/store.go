package dataset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"googlenotcn/internal/network"
	"googlenotcn/internal/state"
)

const (
	// DefaultRoot is the fixed runtime data directory.
	DefaultRoot = "/opt/GoogleNotCN"
	// DefaultRawBase points at the data directory of this project's mirror.
	DefaultRawBase = "https://raw.githubusercontent.com/JJFLYCLOUD/GoogleNotCN/main/data"

	maxResourceBytes = 8 << 20
)

// Store reads region data from Root and transparently fetches missing files
// from RawBase. Nothing is ever embedded in the binary.
type Store struct {
	Root    string
	RawBase string
	Doer    network.Doer
	Online  bool
	Logger  *slog.Logger
}

func NewStore(root string, doer network.Doer, logger *slog.Logger) *Store {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Store{
		Root:    root,
		RawBase: DefaultRawBase,
		Doer:    doer,
		Online:  true,
		Logger:  logger,
	}
}

type rawMap struct {
	UpdatedAt  string      `json:"updated_at"`
	Version    string      `json:"version"`
	Continents []continent `json:"continents"`
}

type continent struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Countries []country `json:"countries"`
}

type country struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	KeywordFile string   `json:"keyword_file"`
	States      []stateT `json:"states"`
}

type stateT struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Cities []city `json:"cities"`
}

type city struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type cityEntry struct {
	Continent   string
	Country     string
	CountryName string
	State       string
	StateName   string
	City        string
	CityName    string
	KeywordFile string
}

// RegionRef is a browsable region listed by the regions command.
type RegionRef struct {
	Ref         string `json:"ref"`
	Continent   string `json:"continent"`
	Country     string `json:"country"`
	CountryName string `json:"country_name"`
	State       string `json:"state"`
	StateName   string `json:"state_name"`
	City        string `json:"city"`
	CityName    string `json:"city_name"`
	KeywordFile string `json:"keyword_file"`
}

// Name returns a printable country/city label.
func (r RegionRef) Name() string {
	if r.CityName == "" {
		return r.CountryName
	}
	if r.CountryName == "" {
		return r.CityName
	}
	return r.CountryName + " - " + r.CityName
}

// Region is a resolved target with coordinates and Google locale parameters.
type Region struct {
	Ref            string  `json:"ref"`
	Country        string  `json:"country"`
	State          string  `json:"state,omitempty"`
	City           string  `json:"city,omitempty"`
	Name           string  `json:"name,omitempty"`
	Lat            float64 `json:"lat"`
	Lon            float64 `json:"lon"`
	HL             string  `json:"hl"`
	GL             string  `json:"gl"`
	KeywordFile    string  `json:"keyword_file,omitempty"`
	ValidURLSuffix string  `json:"valid_url_suffix,omitempty"`
	Auto           bool    `json:"auto,omitempty"`
}

type cityJSON struct {
	RegionName   string `json:"region_name"`
	GoogleModule struct {
		BaseLat        float64 `json:"base_lat"`
		BaseLon        float64 `json:"base_lon"`
		LangParams     string  `json:"lang_params"`
		ValidURLSuffix string  `json:"valid_url_suffix"`
	} `json:"google_module"`
}

func safeJoin(root, rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) || strings.ContainsRune(rel, 0) {
		return "", fmt.Errorf("unsafe relative path %q", rel)
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("unsafe relative path %q", rel)
	}
	dest := filepath.Join(root, clean)
	relCheck, err := filepath.Rel(root, dest)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("unsafe relative path %q", rel)
	}
	return dest, nil
}

func (s *Store) rawURL(rel string) string {
	parts := strings.Split(rel, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.TrimRight(s.RawBase, "/") + "/" + strings.Join(parts, "/")
}

func (s *Store) fetchRaw(ctx context.Context, rel string) ([]byte, error) {
	if !s.Online {
		return nil, fmt.Errorf("online data fetch disabled for %s", rel)
	}
	if s.Doer == nil {
		return nil, errors.New("no HTTP client configured for online data fetch")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.rawURL(rel), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "GoogleNotCN")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	resp, err := s.Doer.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch upstream %s: %w", rel, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResourceBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read upstream %s: %w", rel, err)
	}
	if len(body) > maxResourceBytes {
		return nil, fmt.Errorf("upstream %s is too large", rel)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch upstream %s: HTTP %d", rel, resp.StatusCode)
	}
	return body, nil
}

func (s *Store) writeLocal(rel string, data []byte) {
	dest, err := safeJoin(s.Root, rel)
	if err != nil {
		s.Logger.Warn("refuse to persist fetched data", "path", rel, "err", err)
		return
	}
	if err := state.WriteFileAtomic(dest, data, 0o644); err != nil {
		s.Logger.Warn("cannot persist fetched data; using in-memory copy", "path", dest, "err", err)
	}
}

// loadResource returns local bytes if present, otherwise fetches online.
func (s *Store) loadResource(ctx context.Context, rel string) ([]byte, error) {
	dest, err := safeJoin(s.Root, rel)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(dest)
	if err == nil {
		return data, nil
	}
	if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		return nil, fmt.Errorf("read %s: %w", dest, err)
	}
	fetched, ferr := s.fetchRaw(ctx, rel)
	if ferr != nil {
		return nil, fmt.Errorf("data file %s is missing locally and %w", rel, ferr)
	}
	s.writeLocal(rel, fetched)
	return fetched, nil
}

// loadResourceFresh reads local first, then retries online if local parsing
// fails or refresh is requested.
func (s *Store) loadJSONResource(ctx context.Context, rel string, v any, refresh bool) error {
	dest, err := safeJoin(s.Root, rel)
	if err != nil {
		return err
	}
	var localErr error
	if !refresh {
		data, err := os.ReadFile(dest)
		if err == nil {
			if jerr := json.Unmarshal(data, v); jerr == nil {
				return nil
			} else {
				localErr = fmt.Errorf("parse local %s: %w", rel, jerr)
				s.Logger.Warn("local data file is invalid; trying upstream", "path", rel, "err", jerr)
			}
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return fmt.Errorf("read %s: %w", dest, err)
		}
	}
	if !s.Online {
		if localErr != nil {
			return localErr
		}
		return fmt.Errorf("data file %s is missing locally and online fetch is disabled", rel)
	}
	fetched, err := s.fetchRaw(ctx, rel)
	if err != nil {
		if localErr != nil {
			return errors.Join(localErr, err)
		}
		return err
	}
	if err := json.Unmarshal(fetched, v); err != nil {
		return fmt.Errorf("parse upstream %s: %w", rel, err)
	}
	s.writeLocal(rel, fetched)
	return nil
}

func (s *Store) loadMap(ctx context.Context, refresh bool) (*rawMap, error) {
	var m rawMap
	if err := s.loadJSONResource(ctx, "map.json", &m, refresh); err != nil {
		return nil, err
	}
	if len(m.Continents) == 0 {
		return nil, errors.New("map.json has no continents")
	}
	return &m, nil
}

func (m *rawMap) entries() []cityEntry {
	var out []cityEntry
	for _, co := range m.Continents {
		for _, ct := range co.Countries {
			for _, st := range ct.States {
				for _, ci := range st.Cities {
					out = append(out, cityEntry{
						Continent:   co.ID,
						Country:     ct.ID,
						CountryName: ct.Name,
						State:       st.ID,
						StateName:   st.Name,
						City:        ci.ID,
						CityName:    ci.Name,
						KeywordFile: ct.KeywordFile,
					})
				}
			}
		}
	}
	return out
}

// ParseRef normalises JP/Osaka, Country/State/City and the legacy JP-Osaka form.
func ParseRef(ref string) ([]string, error) {
	ref = strings.TrimSpace(ref)
	ref = strings.Trim(ref, "/")
	if ref == "" {
		return nil, errors.New("region reference is empty")
	}
	if !strings.Contains(ref, "/") {
		// Legacy form from the Python project: JP-Osaka.
		if len(ref) > 3 && ref[2] == '-' {
			ref = ref[:2] + "/" + ref[3:]
		}
	}
	raw := strings.Split(ref, "/")
	parts := make([]string, 0, len(raw))
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p == "" || p == "." || p == ".." || strings.ContainsAny(p, "\\\x00") {
			return nil, fmt.Errorf("invalid region reference %q", ref)
		}
		parts = append(parts, p)
	}
	if len(parts) < 2 || len(parts) > 3 {
		return nil, fmt.Errorf("invalid region reference %q: use Country/City or Country/State/City", ref)
	}
	return parts, nil
}

func findEntries(entries []cityEntry, parts []string) []cityEntry {
	var matches []cityEntry
	for _, e := range entries {
		if len(parts) == 2 {
			if strings.EqualFold(e.Country, parts[0]) && strings.EqualFold(e.City, parts[1]) {
				matches = append(matches, e)
			}
		} else {
			if strings.EqualFold(e.Country, parts[0]) && strings.EqualFold(e.State, parts[1]) && strings.EqualFold(e.City, parts[2]) {
				matches = append(matches, e)
			}
		}
	}
	return matches
}

// ResolveRegion resolves a region from local data or fetches the needed files
// online when they are missing.
func (s *Store) ResolveRegion(ctx context.Context, ref string) (*Region, error) {
	parts, err := ParseRef(ref)
	if err != nil {
		return nil, err
	}
	m, err := s.loadMap(ctx, false)
	if err != nil {
		return nil, err
	}
	matches := findEntries(m.entries(), parts)
	if len(matches) == 0 && s.Online {
		// The local map may predate the requested region; refresh it once.
		s.Logger.Info("region not in local map; refreshing map.json online", "region", ref)
		if fresh, ferr := s.loadMap(ctx, true); ferr == nil {
			m = fresh
			matches = findEntries(m.entries(), parts)
		} else {
			s.Logger.Warn("online map refresh failed", "err", ferr)
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("unknown region %q (use the regions command to list available refs)", ref)
	}
	if len(matches) > 1 {
		var examples []string
		for _, e := range matches {
			examples = append(examples, e.Country+"/"+e.State+"/"+e.City)
		}
		sort.Strings(examples)
		return nil, fmt.Errorf("region %q is ambiguous; use Country/State/City: %s", ref, strings.Join(examples, ", "))
	}
	e := matches[0]
	region, err := s.regionFromEntry(ctx, e)
	if err != nil {
		return nil, fmt.Errorf("load region data for %s/%s: %w", e.Country, e.City, err)
	}
	return region, nil
}

// regionFromEntry loads one city configuration and builds a Region.
func (s *Store) regionFromEntry(ctx context.Context, e cityEntry) (*Region, error) {
	rel := "regions/" + e.Country + "/" + e.State + "/" + e.City + ".json"
	var cj cityJSON
	if err := s.loadJSONResource(ctx, rel, &cj, false); err != nil {
		return nil, err
	}
	gm := cj.GoogleModule
	if gm.BaseLat < -90 || gm.BaseLat > 90 || gm.BaseLon < -180 || gm.BaseLon > 180 {
		return nil, fmt.Errorf("invalid coordinates (%v, %v)", gm.BaseLat, gm.BaseLon)
	}
	q, err := url.ParseQuery(gm.LangParams)
	if err != nil {
		return nil, fmt.Errorf("invalid lang_params %q: %w", gm.LangParams, err)
	}
	hl := strings.TrimSpace(q.Get("hl"))
	gl := strings.ToUpper(strings.TrimSpace(q.Get("gl")))
	if gl == "UK" {
		gl = "GB"
	}
	if hl == "" || gl == "" {
		return nil, fmt.Errorf("lang_params %q must contain hl and gl", gm.LangParams)
	}
	name := cj.RegionName
	if name == "" {
		name = e.CityName
	}
	return &Region{
		Ref:            e.Country + "/" + e.City,
		Country:        e.Country,
		State:          e.State,
		City:           e.City,
		Name:           name,
		Lat:            gm.BaseLat,
		Lon:            gm.BaseLon,
		HL:             hl,
		GL:             gl,
		KeywordFile:    e.KeywordFile,
		ValidURLSuffix: gm.ValidURLSuffix,
	}, nil
}

// ListRegions lists all regions known to the local map (fetching map.json
// online if needed). It does not download every city file.
func (s *Store) ListRegions(ctx context.Context) ([]RegionRef, error) {
	m, err := s.loadMap(ctx, false)
	if err != nil {
		return nil, err
	}
	all := m.entries()
	counts := make(map[string]int)
	for _, e := range all {
		counts[strings.ToUpper(e.Country+"/"+e.City)]++
	}
	out := make([]RegionRef, 0, len(all))
	for _, e := range all {
		ref := e.Country + "/" + e.City
		if counts[strings.ToUpper(ref)] > 1 {
			ref = e.Country + "/" + e.State + "/" + e.City
		}
		out = append(out, RegionRef{
			Ref:         ref,
			Continent:   e.Continent,
			Country:     e.Country,
			CountryName: e.CountryName,
			State:       e.State,
			StateName:   e.StateName,
			City:        e.City,
			CityName:    e.CityName,
			KeywordFile: e.KeywordFile,
		})
	}
	return out, nil
}

// ParseKeywordLines parses a seed keyword file: one term per line, ignoring
// blanks and comments.
func ParseKeywordLines(data []byte) []string {
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}

// LoadSeedKeywords loads the country seed keyword file from local data or
// fetches it online when missing.
func (s *Store) LoadSeedKeywords(ctx context.Context, keywordFile string) ([]string, error) {
	keywordFile = strings.TrimSpace(keywordFile)
	if keywordFile == "" {
		return nil, errors.New("keyword_file is empty for this region")
	}
	if path.Base(keywordFile) != keywordFile || strings.ContainsAny(keywordFile, `/\`) {
		return nil, fmt.Errorf("invalid keyword file name %q", keywordFile)
	}
	data, err := s.loadResource(ctx, "keywords/"+keywordFile)
	if err != nil {
		return nil, err
	}
	words := ParseKeywordLines(data)
	if len(words) == 0 {
		return nil, fmt.Errorf("keyword file %s is empty", keywordFile)
	}
	return words, nil
}
