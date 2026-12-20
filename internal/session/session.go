package session

import (
	"context"
	"crypto/md5"
	crand "crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	mrand "math/rand"
	"net"
	"os"
	"strings"
	"time"

	"googlenotcn/internal/dataset"
	"googlenotcn/internal/keywords"
	"googlenotcn/internal/network"
	"googlenotcn/internal/reanchor"
	"googlenotcn/internal/state"
)

// Client is the subset of *network.BrowserClient used by a session.
type Client interface {
	Fetch(ctx context.Context, rawurl string, headers []network.Header) (int, []byte, error)
	ExportCookies() []network.StoredCookie
	ImportCookies([]network.StoredCookie) error
	Close()
}

// ClientFactory builds a browser client for the selected persona.
type ClientFactory func(family network.Family, iface string, p reanchor.Persona, timeout time.Duration) (Client, error)

// KeywordLoader is implemented by *keywords.Provider.
type KeywordLoader interface {
	Load(ctx context.Context, region *dataset.Region, fetcher keywords.Fetcher, headers []network.Header) ([]string, string, error)
}

// Options configures one correction round for one IP family.
type Options struct {
	Family    network.Family
	Interface string
	Region    *dataset.Region
	// EgressIP, when set and matching Family, skips public IP detection. It is
	// used by automatic mode, which already detected the public IPv4.
	EgressIP    string
	Store       *dataset.Store
	State       *state.Store
	Logger      *slog.Logger
	Actions     int
	Devices     int
	Chains      bool
	ClientPool  *ClientPool
	Fast        bool
	DryRun      bool
	Timeout     time.Duration
	RoundWindow time.Duration
	RNG         *mrand.Rand
	Now         func() time.Time
	Sleep       func(ctx context.Context, d time.Duration) error
	DetectIP    func(ctx context.Context, family network.Family, iface string, timeout time.Duration) (string, error)
	NewClient   ClientFactory
	Keywords    KeywordLoader
}

func defaultClientFactory(family network.Family, iface string, p reanchor.Persona, timeout time.Duration) (Client, error) {
	return network.NewBrowserClient(family, iface, p.ProfileName, p.Profile, timeout)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func randInt63() int64 {
	var b [8]byte
	if _, err := crand.Read(b[:]); err == nil {
		var v int64
		for _, x := range b {
			v = v<<8 | int64(x)
		}
		if v < 0 {
			v = -v
		}
		return v
	}
	return time.Now().UnixNano()
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := crand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

type installIDFile struct {
	ID string `json:"id"`
}

func installSeed(st *state.Store, logger *slog.Logger) string {
	if st == nil {
		return "ephemeral-" + randomHex(8)
	}
	if f, ok, err := state.ReadJSON[installIDFile](st.Path("install_id.json")); err == nil && ok && f.ID != "" {
		return f.ID
	}
	id := randomHex(16)
	if err := st.WriteJSON("install_id.json", installIDFile{ID: id}); err != nil {
		logger.Warn("cannot persist install id; using ephemeral id", "err", err)
	}
	return id
}

func cookieFileFor(ip string, family network.Family, installID, device string) string {
	if net.ParseIP(ip) != nil {
		sum := md5.Sum([]byte(ip))
		return fmt.Sprintf("cookies_%s_%s.json", hex.EncodeToString(sum[:5]), device)
	}
	return fmt.Sprintf("cookies_unknown_%s_%s_%s.json", family.IPVersion(), installID[:min(8, len(installID))], device)
}

// Run performs one round for one IP family. It never panics on individual
// request errors; it logs them and fails the round only when every action fails
// or the context is cancelled.
func Run(ctx context.Context, opts Options) error {
	if opts.Region == nil {
		return errors.New("session: region is required")
	}
	if opts.Family != network.Family4 && opts.Family != network.Family6 {
		return fmt.Errorf("session: unsupported family %q", opts.Family)
	}
	if opts.Actions < 0 {
		return errors.New("session: actions must be >= 0")
	}
	deviceCount := opts.Devices
	if deviceCount <= 0 {
		deviceCount = reanchor.DefaultDeviceCount
	}
	if deviceCount > len(reanchor.Personas) {
		return fmt.Errorf("session: devices=%d exceeds available device profiles (%d)", deviceCount, len(reanchor.Personas))
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	logger = logger.With("family", string(opts.Family), "region", opts.Region.Ref)
	rng := opts.RNG
	if rng == nil {
		rng = mrand.New(mrand.NewSource(randInt63()))
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = sleepCtx
	}
	detectIP := opts.DetectIP
	if detectIP == nil {
		detectIP = network.DetectPublicIP
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	factory := opts.NewClient
	if factory == nil {
		factory = defaultClientFactory
	}
	loader := opts.Keywords
	if loader == nil {
		loader = keywords.NewProvider(opts.Store, opts.State, logger)
	}

	installID := installSeed(opts.State, logger)

	var ip string
	knownIP := net.ParseIP(strings.TrimSpace(opts.EgressIP))
	if knownIP != nil && opts.Family.MatchesIP(knownIP) {
		ip = knownIP.String()
	} else {
		if strings.TrimSpace(opts.EgressIP) != "" {
			logger.Warn("preselected egress IP does not match this family; detecting again", "preselected", opts.EgressIP)
		}
		var ipErr error
		ip, ipErr = detectIP(ctx, opts.Family, opts.Interface, 10*time.Second)
		if ipErr != nil {
			logger.Warn("egress IP detection failed; using persistent install identity", "err", ipErr)
			ip = ""
		}
	}
	identity := ip
	if identity == "" {
		identity = installID
	}
	pool := reanchor.PoolForIP(identity, deviceCount)
	persona := reanchor.PickPersona(rng, pool)
	logger.Info("selected persona", "interface", opts.Interface, "egress_ip", printableIP(ip), "persona", persona.Name, "profile", persona.ProfileName, "pool_size", len(pool))

	var client Client
	created := true
	usePool := opts.ClientPool != nil && !opts.DryRun
	var err error
	if usePool {
		key := fmt.Sprintf("%s|%s|%s|%s", identity, opts.Family, opts.Interface, persona.Name)
		client, created, err = opts.ClientPool.get(key, func() (Client, error) {
			return factory(opts.Family, opts.Interface, persona, timeout)
		})
	} else {
		client, err = factory(opts.Family, opts.Interface, persona, timeout)
	}
	if err != nil {
		return fmt.Errorf("create transport: %w", err)
	}
	if !usePool {
		defer client.Close()
	}
	if created {
		logger.Info("device client ready", "device", persona.Name, "reused", false)
	} else {
		logger.Info("device client ready", "device", persona.Name, "reused", true)
	}

	cookieFile := cookieFileFor(ip, opts.Family, installID, persona.Name)
	if created && opts.State != nil && !opts.DryRun {
		if data, err := os.ReadFile(opts.State.Path(cookieFile)); err == nil {
			cookies, derr := network.DecodeCookieFile(data)
			if derr != nil {
				logger.Warn("cookie file is invalid; starting with empty jar", "file", cookieFile, "err", derr)
			} else if ierr := client.ImportCookies(cookies); ierr != nil {
				logger.Warn("cannot import cookies", "file", cookieFile, "err", ierr)
			} else if len(cookies) > 0 {
				logger.Info("cookie jar loaded", "file", cookieFile, "cookies", len(cookies))
			}
		}
	}
	saveCookies := func() {
		if opts.State == nil || opts.DryRun {
			return
		}
		data, err := network.EncodeCookieFile(client.ExportCookies())
		if err != nil {
			logger.Warn("encode cookies", "err", err)
			return
		}
		if err := state.WriteFileAtomic(opts.State.Path(cookieFile), data, 0o600); err != nil {
			logger.Warn("save cookies", "file", cookieFile, "err", err)
		}
	}
	defer saveCookies()

	trendsURL := keywords.DefaultTrendsURL + "?geo=" + regionGeo(opts.Region)
	kwHeaders := reanchor.BuildNavigationHeaders(persona, opts.Region, trendsURL, "")
	words, keywordSource, err := loader.Load(ctx, opts.Region, client, kwHeaders)
	if err != nil {
		return fmt.Errorf("load keywords: %w", err)
	}
	if len(words) == 0 {
		return errors.New("load keywords: empty keyword list")
	}
	logger.Info("keywords ready", "count", len(words), "source", keywordSource)

	homeLat, homeLon := reanchor.HomeForIP(identity, opts.Region.Ref, opts.Region.Lat, opts.Region.Lon)
	logger.Info("virtual home fixed", "lat", homeLat, "lon", homeLon, "anchor_lat", opts.Region.Lat, "anchor_lon", opts.Region.Lon)

	roundStart := now()
	localHour := reanchor.TargetLocalHour(opts.Region.Lon, roundStart)
	total := opts.Actions
	window := 50 * time.Minute
	if total == 0 {
		total, window = reanchor.PickActionBudget(localHour, rng)
	}
	if opts.RoundWindow > 0 {
		window = opts.RoundWindow
	}
	deadline := roundStart.Add(window)
	logger.Info("round plan", "local_hour", localHour, "planned_actions", total, "window", window.String(), "device", persona.Name, "chains", opts.Chains)

	referers := make(map[reanchor.Kind]string)
	successes := 0
	attempted := 0
	for i := 1; i <= total; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !now().Before(deadline) {
			logger.Info("round time budget reached", "completed", attempted, "planned", total)
			break
		}
		kind := reanchor.PickKind(rng, persona.Platform)
		keyword := reanchor.PickKeyword(rng, kind, opts.Region.HL, words)
		lat := reanchor.JitterCoord(homeLat, rng)
		lon := reanchor.JitterCoord(homeLon, rng)
		target := reanchor.BuildURL(rng, kind, persona, opts.Region, keyword, lat, lon)
		referer := ""
		if prev := referers[kind]; prev != "" && rng.Float64() < 0.70 {
			referer = prev
		}
		headers := reanchor.BuildNavigationHeaders(persona, opts.Region, target, referer)

		if opts.DryRun {
			logger.Info("DRY action", "index", i, "total", total, "kind", string(kind), "url", target, "referer", referer != "", "keyword", truncateRunes(keyword, 24), "lat", lat, "lon", lon)
			attempted++
			continue
		}
		var chain *chainEnv
		if opts.Chains {
			chain = &chainEnv{
				ctx:      ctx,
				client:   client,
				persona:  persona,
				region:   opts.Region,
				rng:      rng,
				logger:   logger,
				sleep:    sleep,
				fast:     opts.Fast,
				now:      now,
				deadline: deadline,
			}
			chain.pre(kind, keyword, lat, lon)
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		start := now()
		status, body, fetchErr := client.Fetch(ctx, target, headers)
		elapsed := now().Sub(start)
		if fetchErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			attempted++
			logger.Warn("action failed", "index", i, "total", total, "kind", string(kind), "err", fetchErr, "elapsed_ms", elapsed.Milliseconds())
			saveCookies()
			continue
		}
		attempted++
		ok := status >= 200 && status < 400
		if ok {
			successes++
			referers[kind] = target
		}
		logger.Info("action executed", "index", i, "total", total, "kind", string(kind), "status", status, "elapsed_ms", elapsed.Milliseconds(), "keyword", truncateRunes(keyword, 24), "lat", lat, "lon", lon, "referer", referer != "")
		saveCookies()
		if ok && chain != nil {
			chain.post(kind, keyword, lat, lon, target, body)
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if i < total {
			if !now().Before(deadline) {
				logger.Info("round time budget reached", "completed", attempted, "planned", total)
				break
			}
			d := reanchor.PickDelay(rng, opts.Fast)
			logger.Info("dwell", "seconds", int(d.Seconds()))
			if err := sleep(ctx, d); err != nil {
				return err
			}
		}
	}
	logger.Info("round finished", "planned_actions", total, "actions", attempted, "successes", successes, "cookies", len(client.ExportCookies()))
	if opts.DryRun {
		return nil
	}
	if successes == 0 {
		return fmt.Errorf("all %d actions failed", attempted)
	}
	return nil
}

func regionGeo(region *dataset.Region) string {
	if strings.EqualFold(region.GL, "UK") {
		return "GB"
	}
	return region.GL
}

func printableIP(ip string) string {
	if ip == "" {
		return "unknown"
	}
	return ip
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
