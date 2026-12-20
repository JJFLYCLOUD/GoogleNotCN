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
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"googlenotcn/internal/network"
	"googlenotcn/internal/state"
)

const (
	DefaultAPIBase     = "https://api.github.com"
	DefaultArchiveBase = "https://codeload.github.com"
	DefaultRepo        = "JJFLYCLOUD/GoogleNotCN"

	SyncInterval      = 24 * time.Hour
	maxArchiveBytes   = 32 << 20
	maxExtractedBytes = 128 << 20
	maxArchiveEntries = 20000
)

var shaPattern = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// SyncState is persisted in the state directory, never inside the data root.
type SyncState struct {
	LastCheck   string `json:"last_check,omitempty"`
	LastSuccess string `json:"last_success,omitempty"`
	UpstreamSHA string `json:"upstream_sha,omitempty"`
}

// SyncResult describes one upstream synchronization attempt.
type SyncResult struct {
	Changed     bool
	Unchanged   bool
	UpstreamSHA string
	Files       int
}

// Syncer mirrors the data/ directory of this project's repository into Root.
// The full data tree is fetched as one tarball and swapped atomically.
type Syncer struct {
	Root        string
	StateDir    string
	Doer        network.Doer
	APIBase     string
	ArchiveBase string
	Repo        string
	Now         func() time.Time
	Logger      *slog.Logger
}

func NewSyncer(root, stateDir string, doer network.Doer, logger *slog.Logger) *Syncer {
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Syncer{
		Root:        root,
		StateDir:    stateDir,
		Doer:        doer,
		APIBase:     DefaultAPIBase,
		ArchiveBase: DefaultArchiveBase,
		Repo:        DefaultRepo,
		Now:         time.Now,
		Logger:      logger,
	}
}

func (s *Syncer) statePath() string { return filepath.Join(s.StateDir, "sync_state.json") }

func (s *Syncer) ReadState() SyncState {
	st, ok, err := state.ReadJSON[SyncState](s.statePath())
	if err != nil || !ok {
		return SyncState{}
	}
	return st
}

func (s *Syncer) writeState(st SyncState) error {
	if err := os.MkdirAll(s.StateDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return state.WriteFileAtomic(s.statePath(), append(data, '\n'), 0o600)
}

// SyncDue reports whether a full upstream check is due.
func (s *Syncer) SyncDue(now time.Time) bool {
	st := s.ReadState()
	if st.LastCheck == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339, st.LastCheck)
	if err != nil {
		return true
	}
	return !now.Before(t.Add(SyncInterval))
}

func (s *Syncer) fetch(ctx context.Context, rawurl, accept string, limit int64) ([]byte, error) {
	if s.Doer == nil {
		return nil, errors.New("no HTTP client configured for sync")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "GoogleNotCN")
	req.Header.Set("Accept", accept)
	resp, err := s.Doer.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("response from %s exceeds %d bytes", rawurl, limit)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", rawurl, resp.StatusCode)
	}
	return body, nil
}

func (s *Syncer) latestSHA(ctx context.Context) (string, error) {
	url := strings.TrimRight(s.APIBase, "/") + "/repos/" + s.Repo + "/commits/main"
	body, err := s.fetch(ctx, url, "application/vnd.github+json", 8<<20)
	if err != nil {
		return "", fmt.Errorf("check upstream version: %w", err)
	}
	var payload struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("parse upstream version: %w", err)
	}
	sha := strings.ToLower(strings.TrimSpace(payload.SHA))
	if !shaPattern.MatchString(sha) {
		return "", fmt.Errorf("upstream returned invalid commit sha %q", payload.SHA)
	}
	return sha, nil
}

// Sync checks upstream and, when the commit changed or force is true,
// downloads and atomically replaces Root. LastCheck is updated for both
// successful and failed attempts so callers retry at most once per interval.
func (s *Syncer) Sync(ctx context.Context, force bool) (result SyncResult, err error) {
	if s.Root == "" || s.StateDir == "" {
		return result, errors.New("sync root and state dir are required")
	}
	if s.APIBase == "" {
		s.APIBase = DefaultAPIBase
	}
	if s.ArchiveBase == "" {
		s.ArchiveBase = DefaultArchiveBase
	}
	if s.Repo == "" {
		s.Repo = DefaultRepo
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Logger == nil {
		s.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if err := os.MkdirAll(s.StateDir, 0o755); err != nil {
		return result, err
	}
	lock, err := state.AcquireLock(filepath.Join(s.StateDir, "sync.lock"))
	if err != nil {
		if errors.Is(err, state.ErrLocked) {
			return result, fmt.Errorf("another sync is already running: %w", err)
		}
		return result, err
	}
	defer lock.Release()

	old := s.ReadState()
	var sha string
	now := s.Now().UTC().Format(time.RFC3339)
	defer func() {
		st := old
		st.LastCheck = now
		if err == nil {
			st.LastSuccess = now
			if sha != "" {
				st.UpstreamSHA = sha
			}
		}
		if werr := s.writeState(st); werr != nil {
			s.Logger.Warn("failed to persist sync state", "err", werr)
			if err == nil {
				err = fmt.Errorf("persist sync state: %w", werr)
			}
		}
	}()

	sha, err = s.latestSHA(ctx)
	if err != nil {
		return result, err
	}
	result.UpstreamSHA = sha
	if sha == old.UpstreamSHA && !force && dataRootLooksValid(s.Root) {
		result.Unchanged = true
		s.Logger.Info("upstream data unchanged", "sha", sha)
		return result, nil
	}

	archiveURL := strings.TrimRight(s.ArchiveBase, "/") + "/" + s.Repo + "/tar.gz/" + sha
	archive, err := s.fetch(ctx, archiveURL, "application/gzip, application/octet-stream", maxArchiveBytes)
	if err != nil {
		return result, fmt.Errorf("download upstream archive: %w", err)
	}
	parent := filepath.Dir(filepath.Clean(s.Root))
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return result, fmt.Errorf("create data parent %s: %w", parent, err)
	}
	staging, err := os.MkdirTemp(parent, "."+filepath.Base(s.Root)+"-sync-*")
	if err != nil {
		return result, fmt.Errorf("create staging directory in %s: %w", parent, err)
	}
	defer os.RemoveAll(staging)
	if err := os.Chmod(staging, 0o755); err != nil {
		return result, fmt.Errorf("set staging permissions: %w", err)
	}

	files, err := extractDataArchive(archive, staging)
	if err != nil {
		return result, fmt.Errorf("extract upstream archive: %w", err)
	}
	if err := validateExtractedData(staging); err != nil {
		return result, fmt.Errorf("validate upstream archive: %w", err)
	}
	if err := replaceDir(staging, s.Root); err != nil {
		return result, fmt.Errorf("replace data directory %s: %w", s.Root, err)
	}
	result.Changed = true
	result.Files = files
	s.Logger.Info("upstream data synced", "sha", sha, "files", files, "root", s.Root)
	return result, nil
}

func dataRootLooksValid(root string) bool {
	if _, err := os.Stat(filepath.Join(root, "map.json")); err != nil {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(root, "regions"))
	return err == nil && len(entries) > 0
}

// extractDataArchive extracts only the data/ subtree from a GitHub repository
// tarball into dest. Paths outside data/ are ignored; unsafe entries inside
// data/ abort extraction.
func extractDataArchive(archive []byte, dest string) (int, error) {
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return 0, fmt.Errorf("gzip: %w", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	var total int64
	files := 0
	entries := 0
	foundData := false
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, fmt.Errorf("tar: %w", err)
		}
		entries++
		if entries > maxArchiveEntries {
			return 0, fmt.Errorf("archive has too many entries (>%d)", maxArchiveEntries)
		}
		name := hdr.Name
		if name == "" {
			continue
		}
		if strings.HasPrefix(name, "/") || strings.ContainsRune(name, 0) {
			return 0, fmt.Errorf("unsafe archive entry %q", name)
		}
		for _, seg := range strings.Split(name, "/") {
			if seg == ".." {
				return 0, fmt.Errorf("unsafe archive entry %q", name)
			}
		}
		clean := path.Clean(name)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
			return 0, fmt.Errorf("unsafe archive entry %q", name)
		}
		parts := strings.Split(clean, "/")
		// GitHub tarballs use a single top-level directory, then data/.
		if len(parts) < 2 || parts[1] != "data" {
			continue
		}
		foundData = true
		if len(parts) == 2 {
			continue
		}
		rel := path.Join(parts[2:]...)
		if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
			return 0, fmt.Errorf("unsafe archive entry %q", name)
		}
		target, err := safeJoin(dest, filepath.FromSlash(rel))
		if err != nil {
			return 0, fmt.Errorf("unsafe archive entry %q: %w", name, err)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return 0, err
			}
		case tar.TypeReg, tar.TypeRegA:
			if hdr.Size < 0 {
				return 0, fmt.Errorf("negative size for %q", name)
			}
			total += hdr.Size
			if total > maxExtractedBytes {
				return 0, fmt.Errorf("archive expands beyond %d bytes", maxExtractedBytes)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return 0, err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
			if err != nil {
				return 0, err
			}
			_, copyErr := io.CopyN(f, tr, hdr.Size)
			closeErr := f.Close()
			if copyErr != nil {
				return 0, fmt.Errorf("extract %q: %w", name, copyErr)
			}
			if closeErr != nil {
				return 0, closeErr
			}
			files++
		case tar.TypeSymlink, tar.TypeLink:
			return 0, fmt.Errorf("link entry %q is not allowed in data/", name)
		case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			continue
		default:
			return 0, fmt.Errorf("unsupported archive entry type %d for %q", hdr.Typeflag, name)
		}
	}
	if !foundData {
		return 0, errors.New("archive contains no top-level data/ directory")
	}
	if files == 0 {
		return 0, errors.New("archive data/ directory contains no regular files")
	}
	return files, nil
}

func validateExtractedData(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, "map.json"))
	if err != nil {
		return fmt.Errorf("map.json: %w", err)
	}
	var m rawMap
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("map.json: %w", err)
	}
	if len(m.Continents) == 0 {
		return errors.New("map.json has no continents")
	}
	entries, err := os.ReadDir(filepath.Join(dir, "regions"))
	if err != nil {
		return fmt.Errorf("regions/: %w", err)
	}
	if len(entries) == 0 {
		return errors.New("regions/ is empty")
	}
	kw, err := os.ReadDir(filepath.Join(dir, "keywords"))
	if err != nil {
		return fmt.Errorf("keywords/: %w", err)
	}
	if len(kw) == 0 {
		return errors.New("keywords/ is empty")
	}
	return nil
}
