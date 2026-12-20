package dataset

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"googlenotcn/internal/state"
)

func testRepoData(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", "data"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "map.json")); err != nil {
		t.Fatalf("repo data fixture missing: %v", err)
	}
	return root
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestDefaultDataSourcesUseProjectMirror(t *testing.T) {
	const wantRepo = "JJFLYCLOUD/GoogleNotCN"
	if DefaultRepo != wantRepo {
		t.Fatalf("DefaultRepo = %q, want %q", DefaultRepo, wantRepo)
	}
	const wantRaw = "https://raw.githubusercontent.com/JJFLYCLOUD/GoogleNotCN/main/data"
	if DefaultRawBase != wantRaw {
		t.Fatalf("DefaultRawBase = %q, want %q", DefaultRawBase, wantRaw)
	}
}

func TestParseRef(t *testing.T) {
	good := map[string][]string{
		"JP/Osaka":        {"JP", "Osaka"},
		" jp/osaka ":      {"jp", "osaka"},
		"JP/Osaka/":       {"JP", "Osaka"},
		"US/CA/Fremont":   {"US", "CA", "Fremont"},
		"JP-Osaka":        {"JP", "Osaka"},
		"MY/Kuala_Lumpur": {"MY", "Kuala_Lumpur"},
	}
	for in, want := range good {
		got, err := ParseRef(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if strings.Join(got, "/") != strings.Join(want, "/") {
			t.Fatalf("%q: got %v want %v", in, got, want)
		}
	}
	for _, in := range []string{"", "/", "JP", "JP/", "/Osaka", "JP//Osaka", "JP/../x", "JP/Osaka/Default/x"} {
		if _, err := ParseRef(in); err == nil {
			t.Fatalf("%q: expected error", in)
		}
	}
}

func TestResolveRegionFromLocalRepoData(t *testing.T) {
	root := testRepoData(t)
	s := NewStore(root, nil, quietLogger())
	s.Online = false
	ctx := context.Background()

	r, err := s.ResolveRegion(ctx, "JP/Osaka")
	if err != nil {
		t.Fatal(err)
	}
	if r.Lat != 34.6937 || r.Lon != 135.5023 || r.HL != "ja" || r.GL != "JP" {
		t.Fatalf("unexpected region: %+v", r)
	}
	if r.KeywordFile != "kw_JP.txt" || r.Name == "" {
		t.Fatalf("unexpected region metadata: %+v", r)
	}
	// Legacy and case-insensitive refs resolve to the same region.
	for _, ref := range []string{"JP-Osaka", "jp/osaka"} {
		r2, err := s.ResolveRegion(ctx, ref)
		if err != nil || r2.Ref != "JP/Osaka" {
			t.Fatalf("%q: r=%+v err=%v", ref, r2, err)
		}
	}
	// UK is the data country key while Google's gl stays GB.
	uk, err := s.ResolveRegion(ctx, "UK/London")
	if err != nil {
		t.Fatal(err)
	}
	if uk.Country != "UK" || uk.GL != "GB" || uk.KeywordFile != "kw_UK.txt" {
		t.Fatalf("uk = %+v", uk)
	}
	// Three-part refs work for multi-state countries.
	us, err := s.ResolveRegion(ctx, "US/CA/Fremont")
	if err != nil || us.City != "Fremont" || us.GL != "US" {
		t.Fatalf("us = %+v err=%v", us, err)
	}
	if _, err := s.ResolveRegion(ctx, "NOPE/Nowhere"); err == nil {
		t.Fatal("expected unknown region error")
	}

	words, err := s.LoadSeedKeywords(ctx, "kw_JP.txt")
	if err != nil || len(words) < 5 {
		t.Fatalf("words=%d err=%v", len(words), err)
	}
	refs, err := s.ListRegions(ctx)
	if err != nil || len(refs) == 0 {
		t.Fatalf("refs=%d err=%v", len(refs), err)
	}
	found := false
	for _, ref := range refs {
		if ref.Ref == "JP/Osaka" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("JP/Osaka not listed")
	}
}

func minimalMapJSON(country, city string) string {
	return fmt.Sprintf(`{
  "updated_at":"2026-01-01",
  "version":"test",
  "continents":[{"id":"ASIA","name":"Asia","countries":[
    {"id":%q,"name":"Testland","keyword_file":"kw_%s.txt","states":[
      {"id":"Default","name":"Default State","cities":[{"id":%q,"name":"Test City"}]}
    ]}
  ]}]
}`, country, country, city)
}

func cityJSONBody(lat, lon float64) string {
	return fmt.Sprintf(`{"region_name":"Test Region","google_module":{"base_lat":%v,"base_lon":%v,"lang_params":"hl=xx-XX&gl=ZZ","valid_url_suffix":"zz"}}`, lat, lon)
}

func TestResolveRegionFetchesOnlyNeededFilesOnline(t *testing.T) {
	root := filepath.Join(t.TempDir(), "GoogleNotCN")
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.URL.Path)
		switch r.URL.Path {
		case "/map.json":
			_, _ = io.WriteString(w, minimalMapJSON("ZZ", "Test"))
		case "/regions/ZZ/Default/Test.json":
			_, _ = io.WriteString(w, cityJSONBody(12.25, -45.5))
		case "/keywords/kw_ZZ.txt":
			_, _ = io.WriteString(w, "# comment\nterm one\n\nterm two\nterm one\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := NewStore(root, srv.Client(), quietLogger())
	s.RawBase = srv.URL
	ctx := context.Background()

	r, err := s.ResolveRegion(ctx, "ZZ/Test")
	if err != nil {
		t.Fatal(err)
	}
	if r.Lat != 12.25 || r.Lon != -45.5 || r.HL != "xx-XX" || r.GL != "ZZ" {
		t.Fatalf("region = %+v", r)
	}
	// Only map.json and the requested city file are downloaded, not the whole mirror.
	if len(hits) != 2 {
		t.Fatalf("hits = %v, want map + city only", hits)
	}
	// Both files are persisted under the data root.
	for _, rel := range []string{"map.json", "regions/ZZ/Default/Test.json"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing persisted %s: %v", rel, err)
		}
	}
	words, err := s.LoadSeedKeywords(ctx, "kw_ZZ.txt")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(words, ",") != "term one,term two,term one" {
		t.Fatalf("words = %v", words)
	}
	if _, err := os.Stat(filepath.Join(root, "keywords", "kw_ZZ.txt")); err != nil {
		t.Fatal(err)
	}
	// Second resolve uses local files only.
	before := len(hits)
	if _, err := s.ResolveRegion(ctx, "ZZ/Test"); err != nil {
		t.Fatal(err)
	}
	if len(hits) != before {
		t.Fatalf("local resolve caused requests: %v", hits[before:])
	}
}

func TestResolveRegionRefreshesStaleMapOnline(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "map.json"), []byte(minimalMapJSON("AA", "Old")), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/map.json":
			_, _ = io.WriteString(w, minimalMapJSON("ZZ", "New"))
		case "/regions/ZZ/Default/New.json":
			_, _ = io.WriteString(w, cityJSONBody(1, 2))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s := NewStore(root, srv.Client(), quietLogger())
	s.RawBase = srv.URL
	r, err := s.ResolveRegion(context.Background(), "ZZ/New")
	if err != nil {
		t.Fatal(err)
	}
	if r.City != "New" {
		t.Fatalf("r = %+v", r)
	}
}

func TestResolveRegionOfflineMissingFails(t *testing.T) {
	root := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	s := NewStore(root, srv.Client(), quietLogger())
	s.RawBase = srv.URL
	s.Online = false
	if _, err := s.ResolveRegion(context.Background(), "ZZ/Test"); err == nil {
		t.Fatal("expected error when data is missing offline")
	}
}

func TestResolveReadOnlyRootStillUsesFetchedData(t *testing.T) {
	root := filepath.Join(t.TempDir(), "readonly")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/map.json":
			_, _ = io.WriteString(w, minimalMapJSON("ZZ", "Test"))
		case "/regions/ZZ/Default/Test.json":
			_, _ = io.WriteString(w, cityJSONBody(3, 4))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	// A file where the root directory should be makes persistence fail.
	if err := os.WriteFile(root, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewStore(root, srv.Client(), quietLogger())
	s.RawBase = srv.URL
	r, err := s.ResolveRegion(context.Background(), "ZZ/Test")
	if err != nil {
		t.Fatalf("resolve should succeed using in-memory data: %v", err)
	}
	if r.City != "Test" {
		t.Fatalf("r = %+v", r)
	}
}

func TestParseKeywordLines(t *testing.T) {
	got := ParseKeywordLines([]byte("\ufefffirst\r\n # not comment? \n\nsecond\n#comment\n  \n"))
	// Leading space before # is trimmed first, so it is a comment.
	if strings.Join(got, "|") != "first|second" {
		t.Fatalf("got %q", got)
	}
}

// ---- sync tests ----

type archiveEntry struct {
	name     string
	body     string
	typeflag byte
}

func makeArchive(t *testing.T, entries []archiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		hdr := &tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.body)), Typeflag: tf}
		if tf == tar.TypeSymlink {
			hdr.Linkname = "/etc/passwd"
			hdr.Size = 0
		}
		if tf == tar.TypeDir {
			hdr.Mode = 0o755
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if tf == tar.TypeReg || tf == tar.TypeRegA {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func goodArchiveEntries(t *testing.T) []archiveEntry {
	m, _ := json.Marshal(rawMap{
		Continents: []continent{{
			ID: "ASIA", Name: "Asia",
			Countries: []country{{
				ID: "ZZ", Name: "Testland", KeywordFile: "kw_ZZ.txt",
				States: []stateT{{ID: "Default", Name: "Default", Cities: []city{{ID: "Test", Name: "Test City"}}}},
			}},
		}},
	})
	cityBytes := []byte(cityJSONBody(7.5, 8.5))
	return []archiveEntry{
		{name: "IP-Sentinel-test/README.md", body: "ignored"},
		{name: "IP-Sentinel-test/data/map.json", body: string(m)},
		{name: "IP-Sentinel-test/data/regions/ZZ/Default/Test.json", body: string(cityBytes)},
		{name: "IP-Sentinel-test/data/keywords/kw_ZZ.txt", body: "alpha\nbeta\n"},
	}
}

const testSHA = "0123456789abcdef0123456789abcdef01234567"

func newSyncTest(t *testing.T, archiveFn func() (int, []byte)) (root, stateDir string, syncer *Syncer, archiveHits *int32, apiHits *int32) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "GoogleNotCN")
	stateDir = t.TempDir()
	var aHits, pHits int32
	archiveHits, apiHits = &aHits, &pHits
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/"+DefaultRepo+"/commits/main":
			atomic.AddInt32(apiHits, 1)
			_, _ = fmt.Fprintf(w, `{"sha":%q}`, testSHA)
		case strings.HasPrefix(r.URL.Path, "/"+DefaultRepo+"/tar.gz/"):
			atomic.AddInt32(archiveHits, 1)
			status, body := archiveFn()
			w.WriteHeader(status)
			_, _ = w.Write(body)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	syncer = NewSyncer(root, stateDir, srv.Client(), quietLogger())
	syncer.APIBase = srv.URL
	syncer.ArchiveBase = srv.URL
	syncer.Now = func() time.Time { return now }
	return
}

func TestSyncDownloadsExtractsAndSkipsUnchanged(t *testing.T) {
	archive := makeArchive(t, goodArchiveEntries(t))
	root, stateDir, syncer, archiveHits, _ := newSyncTest(t, func() (int, []byte) { return 200, archive })
	// Existing marker must disappear after replacement.
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "stale.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	res, err := syncer.Sync(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed || res.Files != 3 || res.UpstreamSHA != testSHA {
		t.Fatalf("res = %+v", res)
	}
	for _, rel := range []string{"map.json", "regions/ZZ/Default/Test.json", "keywords/kw_ZZ.txt"} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing %s: %v", rel, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "stale.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale file still present: %v", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		t.Fatalf("stat synced root: %v", err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("synced root mode = %v, want 0755", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(root, "README.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("non-data file was extracted: %v", err)
	}
	st := syncer.ReadState()
	if st.UpstreamSHA != testSHA || st.LastSuccess == "" || st.LastCheck == "" {
		t.Fatalf("state = %+v", st)
	}
	if got := atomic.LoadInt32(archiveHits); got != 1 {
		t.Fatalf("archive hits = %d", got)
	}
	// Same upstream SHA -> no archive download.
	res, err = syncer.Sync(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Unchanged || res.Changed {
		t.Fatalf("res = %+v", res)
	}
	if got := atomic.LoadInt32(archiveHits); got != 1 {
		t.Fatalf("unchanged sync downloaded archive; hits = %d", got)
	}
	// Force re-downloads.
	res, err = syncer.Sync(ctx, true)
	if err != nil || !res.Changed {
		t.Fatalf("force res=%+v err=%v", res, err)
	}
	if got := atomic.LoadInt32(archiveHits); got != 2 {
		t.Fatalf("force archive hits = %d", got)
	}
	// Data usable through the normal store after sync.
	s := NewStore(root, nil, quietLogger())
	s.Online = false
	r, err := s.ResolveRegion(ctx, "ZZ/Test")
	if err != nil || r.Lat != 7.5 || r.Lon != 8.5 {
		t.Fatalf("resolved after sync: %+v err=%v", r, err)
	}
	_ = stateDir
}

func TestSyncRejectsUnsafeArchiveAndKeepsOldData(t *testing.T) {
	cases := map[string][]archiveEntry{
		"symlink": {
			{name: "IP-Sentinel-test/data/map.json", body: "{}"},
			{name: "IP-Sentinel-test/data/link", typeflag: tar.TypeSymlink},
		},
		"traversal": {
			{name: "IP-Sentinel-test/data/../../escape.txt", body: "x"},
		},
		"no-map": {
			{name: "IP-Sentinel-test/data/regions/ZZ/Default/Test.json", body: "{}"},
			{name: "IP-Sentinel-test/data/keywords/kw_ZZ.txt", body: "a"},
		},
		"invalid-map": {
			{name: "IP-Sentinel-test/data/map.json", body: "not json"},
			{name: "IP-Sentinel-test/data/regions/ZZ/Default/Test.json", body: "{}"},
			{name: "IP-Sentinel-test/data/keywords/kw_ZZ.txt", body: "a"},
		},
	}
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			archive := makeArchive(t, entries)
			root, _, syncer, _, _ := newSyncTest(t, func() (int, []byte) { return 200, archive })
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(root, "old.txt")
			if err := os.WriteFile(marker, []byte("keep"), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := syncer.Sync(context.Background(), false); err == nil {
				t.Fatal("expected sync failure")
			}
			got, err := os.ReadFile(marker)
			if err != nil || string(got) != "keep" {
				t.Fatalf("old data was not preserved: %q err=%v", got, err)
			}
			if syncer.ReadState().LastSuccess != "" {
				t.Fatal("failed sync must not be recorded as success")
			}
			if syncer.ReadState().LastCheck == "" {
				t.Fatal("failed attempt should still record last check")
			}
		})
	}
}

func TestSyncHandlesHTTPFailures(t *testing.T) {
	root, _, syncer, _, _ := newSyncTest(t, func() (int, []byte) { return 500, []byte("boom") })
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := syncer.Sync(context.Background(), false); err == nil {
		t.Fatal("expected HTTP 500 error")
	}
	// API failure also recorded as attempted.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403)
	}))
	defer srv.Close()
	syncer.APIBase = srv.URL
	if _, err := syncer.Sync(context.Background(), false); err == nil {
		t.Fatal("expected API failure")
	}
	if syncer.ReadState().LastCheck == "" {
		t.Fatal("last check not recorded")
	}
}

func TestSyncDueAndLocking(t *testing.T) {
	_, stateDir, syncer, _, _ := newSyncTest(t, func() (int, []byte) { return 500, nil })
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	syncer.Now = func() time.Time { return now }
	if !syncer.SyncDue(now) {
		t.Fatal("never-synced should be due")
	}
	// Hold the sync lock ourselves; Sync must fail with a lock error and not touch data.
	lock, err := state.AcquireLock(filepath.Join(stateDir, "sync.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := syncer.Sync(context.Background(), false); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("err = %v", err)
	}
	lock.Release()
	// Successful sync at T -> not due at T+23h, due at T+24h.
	archive := makeArchive(t, goodArchiveEntries(t))
	_, _, syncer2, _, _ := newSyncTest(t, func() (int, []byte) { return 200, archive })
	syncer2.Now = func() time.Time { return now }
	if _, err := syncer2.Sync(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if syncer2.SyncDue(now.Add(23 * time.Hour)) {
		t.Fatal("should not be due before 24h")
	}
	if !syncer2.SyncDue(now.Add(24 * time.Hour)) {
		t.Fatal("should be due at 24h")
	}
}
