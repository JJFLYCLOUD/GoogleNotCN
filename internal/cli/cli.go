package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"googlenotcn/internal/dataset"
	"googlenotcn/internal/network"
	"googlenotcn/internal/reanchor"
	"googlenotcn/internal/service"
	"googlenotcn/internal/state"
)

// Version is set at build time with -ldflags "-X googlenotcn/internal/cli.Version=...".
var Version = "dev"

var fingerprintURL = "https://tls.browserleaks.com/json"

const usageText = `GoogleNotCN - Google IP region correction service

Usage:
  GoogleNotCN run [flags]                        Run foreground hourly service
  GoogleNotCN run --once [flags]                 Execute one round and exit
  GoogleNotCN sync [flags]                       Sync /opt/GoogleNotCN from upstream
  GoogleNotCN regions [flags]                    List available regions
  GoogleNotCN fingerprint [flags]                Check egress IP and TLS fingerprints
  GoogleNotCN version                            Print version

Automatic location:
  If --regions is omitted, the public IPv4 address is located to choose the
  target region; IPv6 follows the IPv4-derived target and does not locate
  itself. With --ip-version=ipv6, IPv4 is still used for location only.

Common flags:
  --ip-version=both|ipv4|ipv6   Egress families (default both)
  --interface=eth0              Bind every socket to this interface; omit to
                                follow the OS default route
  --state-dir=/path             State, cookies, logs (default ~/.google-not-cn)

Run flags:
  --regions=JP/Osaka            Explicit target region (also --region); omit
                                for public-IPv4 automatic location
  --once                        Run one round immediately and exit
  --actions=N                   Actions per round (default by target local hour)
  --devices=N                   Virtual devices per IP (default 5, max 8)
  --fast                        Test-only dwell (requires --once)
  --dry-run                     Print planned actions without sending them

Sync flags:
  --force                       Re-download even when the upstream commit is unchanged

The runtime data directory is fixed at /opt/GoogleNotCN.
`

func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usageText)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usageText)
		return 0
	case "version", "--version", "-version":
		fmt.Fprintf(stdout, "GoogleNotCN %s\n", Version)
		return 0
	case "run":
		return cmdRun(args[1:], stdout, stderr)
	case "sync":
		return cmdSync(args[1:], stdout, stderr)
	case "regions":
		return cmdRegions(args[1:], stdout, stderr)
	case "fingerprint":
		return cmdFingerprint(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usageText)
		return 2
	}
}

func defaultStateDir() string {
	if v := strings.TrimSpace(os.Getenv("GOOGLENOTCN_STATE")); v != "" {
		return v
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".google-not-cn")
	}
	return "/var/lib/GoogleNotCN"
}

func setupLogger(stateDir string, out io.Writer) (*slog.Logger, func(), error) {
	opts := &slog.HandlerOptions{
		Level: slog.LevelInfo,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				if t, ok := a.Value.Any().(time.Time); ok {
					return slog.Time(slog.TimeKey, t.UTC())
				}
			}
			return a
		},
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return slog.New(slog.NewTextHandler(out, opts)), func() {}, err
	}
	f, err := os.OpenFile(filepath.Join(stateDir, "google-not-cn.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return slog.New(slog.NewTextHandler(out, opts)), func() {}, err
	}
	logger := slog.New(slog.NewTextHandler(io.MultiWriter(out, f), opts))
	return logger, func() { _ = f.Close() }, nil
}

func addCommonFlags(fs *flag.FlagSet, ipVersion, iface, stateDir *string) {
	fs.StringVar(ipVersion, "ip-version", "both", "egress IP family: ipv4, ipv6 or both")
	fs.StringVar(iface, "interface", "", "bind all sockets to this interface; empty follows the OS default route")
	fs.StringVar(stateDir, "state-dir", "", "state directory (default ~/.google-not-cn)")
}

func resolveFamilies(ipVersion, iface string) (available, unavailable []network.Family, err error) {
	desired, err := network.ParseFamilies(ipVersion)
	if err != nil {
		return nil, nil, err
	}
	avail, unavail, err := network.AvailableFamilies(iface, desired)
	if err != nil {
		return nil, nil, fmt.Errorf("interface %q: %w", iface, err)
	}
	if len(avail) == 0 {
		if iface != "" {
			return nil, nil, fmt.Errorf("interface %q has no usable address for requested IP family %s", iface, ipVersion)
		}
		return nil, nil, fmt.Errorf("no usable IP family for %s", ipVersion)
	}
	return avail, unavail, nil
}

func resolveStateDir(flagValue string) string {
	if strings.TrimSpace(flagValue) != "" {
		return flagValue
	}
	return defaultStateDir()
}

func familyNames(fs []network.Family) string {
	parts := make([]string, len(fs))
	for i, f := range fs {
		parts[i] = string(f)
	}
	return strings.Join(parts, ",")
}

func parseFlags(fs *flag.FlagSet, args []string, stderr io.Writer) (int, bool) {
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, false
		}
		return 2, false
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected argument %q\n", fs.Arg(0))
		return 2, false
	}
	return 0, true
}

func cmdRun(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	var regions, region, ipVersion, iface, stateDir string
	var once, fast, dryRun bool
	var actions, devices int
	addCommonFlags(fs, &ipVersion, &iface, &stateDir)
	fs.StringVar(&regions, "regions", "", "target region, e.g. JP/Osaka; omit for automatic public-IPv4 location")
	fs.StringVar(&region, "region", "", "alias for --regions")
	fs.BoolVar(&once, "once", false, "run one round immediately and exit")
	fs.IntVar(&actions, "actions", 0, "actions per round (0 = automatic budget by target local hour)")
	fs.IntVar(&devices, "devices", reanchor.DefaultDeviceCount, "number of virtual devices for this IP (1-8)")
	fs.BoolVar(&fast, "fast", false, "test-only short dwell (requires --once)")
	fs.BoolVar(&dryRun, "dry-run", false, "print planned actions without sending them")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	ref := strings.TrimSpace(regions)
	if ref == "" {
		ref = strings.TrimSpace(region)
	}
	if regions != "" && region != "" && strings.TrimSpace(regions) != strings.TrimSpace(region) {
		fmt.Fprintln(stderr, "run: --regions and --region disagree")
		return 2
	}
	if ref != "" {
		if strings.Contains(ref, ",") {
			fmt.Fprintln(stderr, "run: only one region per run is supported")
			return 2
		}
		if _, err := dataset.ParseRef(ref); err != nil {
			fmt.Fprintf(stderr, "run: %v\n", err)
			return 2
		}
	}
	if actions < 0 {
		fmt.Fprintln(stderr, "run: --actions must be >= 0")
		return 2
	}
	if devices < 1 || devices > len(reanchor.Personas) {
		fmt.Fprintf(stderr, "run: --devices must be between 1 and %d\n", len(reanchor.Personas))
		return 2
	}
	if fast && !once {
		fmt.Fprintln(stderr, "run: --fast is only allowed with --once")
		return 2
	}
	families, unavailable, err := resolveFamilies(ipVersion, iface)
	if err != nil {
		fmt.Fprintf(stderr, "run: %v\n", err)
		return 2
	}
	// Automatic location always needs a reachable public IPv4, even when only
	// IPv6 correction is selected. With an explicit interface this can be
	// validated before any state or network work.
	if ref == "" && iface != "" {
		info, ierr := network.InspectInterface(iface)
		if ierr != nil {
			fmt.Fprintf(stderr, "run: interface %q: %v\n", iface, ierr)
			return 2
		}
		if !info.IPv4 {
			fmt.Fprintf(stderr, "run: automatic region detection requires an IPv4 address on interface %q; specify --regions or use an interface with IPv4\n", iface)
			return 2
		}
	}
	stateDir = resolveStateDir(stateDir)
	st, err := state.New(stateDir)
	if err != nil {
		fmt.Fprintf(stderr, "run: %v\n", err)
		return 1
	}
	logger, closeLog, logErr := setupLogger(st.Dir, stdout)
	defer closeLog()
	if logErr != nil {
		fmt.Fprintf(stderr, "warning: file logging unavailable: %v\n", logErr)
	}
	for _, f := range unavailable {
		logger.Warn("requested IP family unavailable on interface; skipping", "family", string(f), "interface", iface)
	}

	doer, err := network.NewControlDoer(families, iface, 30*time.Second)
	if err != nil {
		logger.Error("cannot configure data client", "err", err)
		return 1
	}
	defer doer.CloseIdleConnections()
	store := dataset.NewStore(dataset.DefaultRoot, doer, logger)
	syncer := dataset.NewSyncer(dataset.DefaultRoot, st.Dir, doer, logger)

	svc, err := service.New(service.Config{
		RegionRef: ref,
		Families:  families,
		Interface: iface,
		Actions:   actions,
		Devices:   devices,
		Fast:      fast,
		DryRun:    dryRun,
		Store:     store,
		State:     st,
		Syncer:    syncer,
		Logger:    logger,
	})
	if err != nil {
		logger.Error("invalid service configuration", "err", err)
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if once {
		if err := svc.RunOnce(ctx); err != nil {
			logger.Error("one-shot round failed", "err", err)
			return 1
		}
		return 0
	}
	if err := svc.RunForever(ctx); err != nil {
		logger.Error("service stopped with error", "err", err)
		return 1
	}
	logger.Info("service stopped")
	return 0
}

func cmdSync(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	var ipVersion, iface, stateDir string
	var force bool
	addCommonFlags(fs, &ipVersion, &iface, &stateDir)
	fs.BoolVar(&force, "force", false, "re-download even when upstream commit is unchanged")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	families, _, err := resolveFamilies(ipVersion, iface)
	if err != nil {
		fmt.Fprintf(stderr, "sync: %v\n", err)
		return 2
	}
	stateDir = resolveStateDir(stateDir)
	st, err := state.New(stateDir)
	if err != nil {
		fmt.Fprintf(stderr, "sync: %v\n", err)
		return 1
	}
	logger, closeLog, logErr := setupLogger(st.Dir, stdout)
	defer closeLog()
	if logErr != nil {
		fmt.Fprintf(stderr, "warning: file logging unavailable: %v\n", logErr)
	}
	doer, err := network.NewControlDoer(families, iface, 60*time.Second)
	if err != nil {
		fmt.Fprintf(stderr, "sync: %v\n", err)
		return 1
	}
	defer doer.CloseIdleConnections()
	syncer := dataset.NewSyncer(dataset.DefaultRoot, st.Dir, doer, logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res, err := syncer.Sync(ctx, force)
	if err != nil {
		logger.Error("sync failed", "err", err)
		return 1
	}
	if res.Unchanged {
		fmt.Fprintf(stdout, "upstream unchanged (%s)\n", res.UpstreamSHA)
	} else {
		fmt.Fprintf(stdout, "synced %s to %s (%d files)\n", res.UpstreamSHA, dataset.DefaultRoot, res.Files)
	}
	return 0
}

func cmdRegions(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("regions", flag.ContinueOnError)
	var ipVersion, iface, stateDir string
	var asJSON bool
	addCommonFlags(fs, &ipVersion, &iface, &stateDir)
	fs.BoolVar(&asJSON, "json", false, "print JSON")
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	families, _, err := resolveFamilies(ipVersion, iface)
	if err != nil {
		fmt.Fprintf(stderr, "regions: %v\n", err)
		return 2
	}
	doer, err := network.NewControlDoer(families, iface, 30*time.Second)
	if err != nil {
		fmt.Fprintf(stderr, "regions: %v\n", err)
		return 1
	}
	defer doer.CloseIdleConnections()
	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	store := dataset.NewStore(dataset.DefaultRoot, doer, logger)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	refs, err := store.ListRegions(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "regions: %v\n", err)
		return 1
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(refs); err != nil {
			fmt.Fprintf(stderr, "regions: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprintf(stdout, "%-28s %-44s %s\n", "REF", "NAME", "KEYWORDS")
	for _, r := range refs {
		fmt.Fprintf(stdout, "%-28s %-44s %s\n", r.Ref, r.Name(), r.KeywordFile)
	}
	return 0
}

func cmdFingerprint(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fingerprint", flag.ContinueOnError)
	var ipVersion, iface, stateDir string
	addCommonFlags(fs, &ipVersion, &iface, &stateDir)
	if code, ok := parseFlags(fs, args, stderr); !ok {
		return code
	}
	families, unavailable, err := resolveFamilies(ipVersion, iface)
	if err != nil {
		fmt.Fprintf(stderr, "fingerprint: %v\n", err)
		return 2
	}
	stateDir = resolveStateDir(stateDir)
	st, err := state.New(stateDir)
	if err != nil {
		fmt.Fprintf(stderr, "fingerprint: %v\n", err)
		return 1
	}
	logger, closeLog, logErr := setupLogger(st.Dir, stdout)
	defer closeLog()
	if logErr != nil {
		fmt.Fprintf(stderr, "warning: file logging unavailable: %v\n", logErr)
	}
	for _, f := range unavailable {
		logger.Warn("requested IP family unavailable on interface; skipping", "family", string(f), "interface", iface)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	anyOK := false
	probePersonas := []reanchor.Persona{reanchor.Personas[0], reanchor.Personas[4], reanchor.Personas[3]}
	for _, family := range families {
		ip, err := network.DetectPublicIP(ctx, family, iface, 10*time.Second)
		if err != nil {
			fmt.Fprintf(stdout, "[%s] egress IP detection failed: %v\n", family.Label(), err)
			continue
		}
		fmt.Fprintf(stdout, "[%s] egress IP: %s\n", family.Label(), ip)
		for _, p := range probePersonas {
			c, err := network.NewBrowserClient(family, iface, p.ProfileName, p.Profile, 25*time.Second)
			if err != nil {
				fmt.Fprintf(stdout, "  %-14s %-16s error: %v\n", p.Name, p.ProfileName, err)
				continue
			}
			region := &dataset.Region{HL: "en-US", GL: "US"}
			headers := reanchor.BuildNavigationHeaders(p, region, fingerprintURL, "")
			status, body, err := c.Fetch(ctx, fingerprintURL, headers)
			c.Close()
			if err != nil {
				fmt.Fprintf(stdout, "  %-14s %-16s request failed: %v\n", p.Name, p.ProfileName, err)
				continue
			}
			if status != 200 {
				fmt.Fprintf(stdout, "  %-14s %-16s HTTP %d\n", p.Name, p.ProfileName, status)
				continue
			}
			var data map[string]any
			if err := json.Unmarshal(body, &data); err != nil {
				fmt.Fprintf(stdout, "  %-14s %-16s invalid JSON: %v\n", p.Name, p.ProfileName, err)
				continue
			}
			anyOK = true
			ja3 := fmt.Sprint(data["ja3_hash"])
			ja4 := fmt.Sprint(data["ja4"])
			ua := fmt.Sprint(data["user_agent"])
			if len(ua) > 80 {
				ua = ua[:80] + "..."
			}
			fmt.Fprintf(stdout, "  %-14s %-16s JA3=%s JA4=%s UA=%s\n", p.Name, p.ProfileName, ja3, ja4, ua)
		}
	}
	if !anyOK {
		return 1
	}
	return 0
}
