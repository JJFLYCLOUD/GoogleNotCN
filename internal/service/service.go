package service

import (
	"context"
	crand "crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"os"
	"time"

	"googlenotcn/internal/dataset"
	"googlenotcn/internal/network"
	"googlenotcn/internal/reanchor"
	"googlenotcn/internal/session"
	"googlenotcn/internal/state"
	"googlenotcn/internal/target"
)

const (
	MinJitterSeconds = 0
	MaxJitterSeconds = 180
)

// TargetResolver resolves the target for one round. The default resolver
// handles explicit regions and automatic public-IPv4 location.
type TargetResolver interface {
	Resolve(ctx context.Context) (target.Result, error)
}

// Config configures the foreground resident service.
type Config struct {
	// RegionRef is optional. Empty enables automatic location from public IPv4.
	RegionRef string
	Families  []network.Family
	Interface string
	Actions   int
	Devices   int
	Fast      bool
	DryRun    bool

	Store    *dataset.Store
	State    *state.Store
	Syncer   *dataset.Syncer
	Logger   *slog.Logger
	RNG      *rand.Rand
	Now      func() time.Time
	Sleep    func(ctx context.Context, d time.Duration) error
	Resolver TargetResolver

	// Reachable overrides the per-family TCP reachability check in "both"
	// mode. When nil, network.FamilyReachable is used.
	Reachable func(ctx context.Context, family network.Family, iface string, timeout time.Duration) error

	// roundOverride and roundWithPlanOverride are used by tests to avoid real
	// network sessions.
	roundOverride         func(ctx context.Context, family network.Family) error
	roundWithPlanOverride func(ctx context.Context, family network.Family, plan target.Result) error
}

// Service owns the hourly foreground loop.
type Service struct {
	cfg      Config
	logger   *slog.Logger
	rng      *rand.Rand
	now      func() time.Time
	sleep    func(ctx context.Context, d time.Duration) error
	resolver TargetResolver
	clients  *session.ClientPool
}

func New(cfg Config) (*Service, error) {
	if len(cfg.Families) == 0 {
		return nil, errors.New("at least one IP family is required")
	}
	if cfg.State == nil {
		return nil, errors.New("state store is required")
	}
	if cfg.Devices == 0 {
		cfg.Devices = reanchor.DefaultDeviceCount
	}
	if cfg.Devices < 1 || cfg.Devices > len(reanchor.Personas) {
		return nil, fmt.Errorf("devices must be between 1 and %d", len(reanchor.Personas))
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.RNG == nil {
		cfg.RNG = rand.New(rand.NewSource(randomSeed()))
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleepCtx
	}
	if cfg.Reachable == nil {
		cfg.Reachable = network.FamilyReachable
	}
	if cfg.Resolver == nil {
		var tstore target.Store
		if cfg.Store != nil {
			tstore = cfg.Store
		}
		cfg.Resolver = target.NewResolver(target.Config{
			Store:       tstore,
			State:       cfg.State,
			ExplicitRef: cfg.RegionRef,
			Interface:   cfg.Interface,
			Logger:      cfg.Logger,
			Now:         cfg.Now,
		})
	}
	return &Service{
		cfg:      cfg,
		logger:   cfg.Logger,
		rng:      cfg.RNG,
		now:      cfg.Now,
		sleep:    cfg.Sleep,
		resolver: cfg.Resolver,
		clients:  session.NewClientPool(24),
	}, nil
}

func randomSeed() int64 {
	var b [8]byte
	if _, err := crand.Read(b[:]); err == nil {
		return int64(binary.LittleEndian.Uint64(b[:]) & 0x7fffffffffffffff)
	}
	return time.Now().UnixNano()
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

// NextIntervalSlot returns the first 1-hour slot strictly after now in the
// sequence anchored at anchor. Missed slots are skipped, never caught up.
func NextIntervalSlot(anchor, now time.Time) time.Time {
	slot := anchor
	if !slot.After(now) {
		steps := now.Sub(slot)/time.Hour + 1
		slot = slot.Add(steps * time.Hour)
	}
	return slot.UTC()
}

func (s *Service) regionLabel() string {
	if s.cfg.RegionRef != "" {
		return s.cfg.RegionRef
	}
	return "auto(public IPv4)"
}

// activeFamilies filters "both" down to the currently reachable families.
// A single explicitly selected family is never skipped here; it proceeds and
// reports its own connection errors.
func (s *Service) activeFamilies(ctx context.Context) []network.Family {
	if len(s.cfg.Families) <= 1 {
		return s.cfg.Families
	}
	out := make([]network.Family, 0, len(s.cfg.Families))
	for _, f := range s.cfg.Families {
		if err := s.cfg.Reachable(ctx, f, s.cfg.Interface, 5*time.Second); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			s.logger.Warn("IP family is not reachable; skipping it for this round", "family", string(f), "err", err)
			continue
		}
		out = append(out, f)
	}
	return out
}

// resolveTarget resolves the shared target once for this round.
func (s *Service) resolveTarget(ctx context.Context) (target.Result, error) {
	plan, err := s.resolver.Resolve(ctx)
	if err != nil {
		return target.Result{}, err
	}
	if plan.Region == nil {
		return target.Result{}, errors.New("target resolver returned no region")
	}
	return plan, nil
}

// RunOnce executes exactly one round immediately (no hourly wait or jitter)
// for each reachable configured family. Automatic mode determines one target
// from public IPv4 and both IPv4 and IPv6 sessions follow it.
func (s *Service) RunOnce(ctx context.Context) error {
	defer s.clients.CloseAll()
	families := s.activeFamilies(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(families) == 0 {
		return errors.New("no IP family is reachable")
	}
	var plan target.Result
	if s.cfg.roundOverride == nil {
		var err error
		plan, err = s.resolveTarget(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.logger.Error("resolve correction target failed", "mode", s.regionLabel(), "err", err)
			return err
		}
	}
	var errs []error
	for _, family := range families {
		if err := ctx.Err(); err != nil {
			errs = append(errs, err)
			break
		}
		if err := s.runFamilyRound(ctx, family, plan); err != nil {
			s.logger.Error("round failed", "family", string(family), "err", err)
			errs = append(errs, fmt.Errorf("%s: %w", family, err))
		}
	}
	return errors.Join(errs...)
}

// knownEgressForFamily returns the locator's IPv4 only to the IPv4 session.
// The automatic target is derived from public IPv4; IPv6 still detects its
// own egress address for its persona, home seed and cookie file.
func knownEgressForFamily(family network.Family, plan target.Result) string {
	if family == network.Family4 {
		return plan.EgressIP
	}
	return ""
}

func (s *Service) runFamilyRound(ctx context.Context, family network.Family, plan target.Result) error {
	if s.cfg.roundOverride != nil {
		return s.cfg.roundOverride(ctx, family)
	}
	if s.cfg.roundWithPlanOverride != nil {
		return s.cfg.roundWithPlanOverride(ctx, family, plan)
	}
	lock, err := state.AcquireLock(s.cfg.State.Path("round_" + family.IPVersion() + ".lock"))
	if err != nil {
		if errors.Is(err, state.ErrLocked) {
			s.logger.Warn("previous round for this family is still running; skipping", "family", string(family))
			return nil
		}
		return err
	}
	defer lock.Release()

	if s.cfg.Store == nil {
		return errors.New("dataset store is not configured")
	}
	region := plan.Region
	if region == nil {
		return errors.New("round target is missing a region")
	}
	knownEgress := knownEgressForFamily(family, plan)
	s.logger.Info("starting correction round",
		"region", region.Ref,
		"name", region.Name,
		"family", string(family),
		"interface", s.cfg.Interface,
		"dry_run", s.cfg.DryRun,
		"auto_region", plan.Auto,
		"target_mode", plan.Mode,
		"locator_ipv4", plan.EgressIP,
		"known_egress_ip", knownEgress,
		"devices", s.cfg.Devices,
	)
	roundRNG := rand.New(rand.NewSource(s.rng.Int63()))
	err = session.Run(ctx, session.Options{
		Family:     family,
		Interface:  s.cfg.Interface,
		Region:     region,
		EgressIP:   knownEgress,
		Store:      s.cfg.Store,
		State:      s.cfg.State,
		Logger:     s.logger,
		Actions:    s.cfg.Actions,
		Devices:    s.cfg.Devices,
		Chains:     true,
		ClientPool: s.clients,
		Fast:       s.cfg.Fast,
		DryRun:     s.cfg.DryRun,
		RNG:        roundRNG,
		Now:        s.now,
		Sleep:      s.cfg.Sleep,
	})
	if err != nil {
		return err
	}
	s.logger.Info("correction round complete", "region", region.Ref, "family", string(family), "target_mode", plan.Mode)
	return nil
}

// runScheduledRound executes one correction round for every reachable family.
func (s *Service) runScheduledRound(ctx context.Context) {
	families := s.activeFamilies(ctx)
	if ctx.Err() != nil {
		return
	}
	if len(families) == 0 {
		s.logger.Error("no IP family is reachable; skipping this round")
		return
	}
	var plan target.Result
	planReady := false
	if s.cfg.roundOverride != nil {
		planReady = true
	} else {
		var planErr error
		plan, planErr = s.resolveTarget(ctx)
		if planErr != nil {
			if ctx.Err() != nil {
				return
			}
			s.logger.Error("resolve correction target failed; skipping all families this round", "mode", s.regionLabel(), "err", planErr)
		} else {
			planReady = true
		}
	}
	if !planReady {
		return
	}
	for _, family := range families {
		if ctx.Err() != nil {
			return
		}
		if err := s.runFamilyRound(ctx, family, plan); err != nil {
			if ctx.Err() != nil {
				return
			}
			s.logger.Error("correction round failed", "family", string(family), "err", err)
		}
	}
}

// RunForever blocks until ctx is cancelled. It starts with an immediate
// correction round (no wait or jitter), then runs again approximately every
// hour from the first round's start time with 0-180 seconds of jitter. Once per
// day (when due) it syncs upstream data.
func (s *Service) RunForever(ctx context.Context) error {
	defer s.clients.CloseAll()
	lock, err := state.AcquireLock(s.cfg.State.Path("service.lock"))
	if err != nil {
		if errors.Is(err, state.ErrLocked) {
			return errors.New("another GoogleNotCN service is already running for this state directory")
		}
		return err
	}
	defer lock.Release()

	s.logger.Info("foreground service started", "region", s.regionLabel(), "families", familiesString(s.cfg.Families), "interface", s.cfg.Interface, "pid", os.Getpid())
	// Daily upstream check is due immediately on first start.
	s.syncIfDue(ctx)
	if ctx.Err() != nil {
		return nil
	}

	// The startup round runs immediately, without waiting for a slot and
	// without jitter.
	startSlot := s.now()
	s.logger.Info("running immediate startup round")
	s.runScheduledRound(ctx)
	if ctx.Err() != nil {
		return nil
	}
	slot := startSlot.Add(time.Hour)

	for {
		now := s.now()
		slot = NextIntervalSlot(slot, now)
		wait := slot.Sub(now)
		s.logger.Info("waiting for next scheduled round", "slot", slot.Format(time.RFC3339), "wait", wait.Round(time.Second).String())
		if err := s.sleep(ctx, wait); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		jitter := s.rng.Intn(MaxJitterSeconds-MinJitterSeconds+1) + MinJitterSeconds
		if jitter > 0 {
			s.logger.Info("scheduled round reached; applying jitter", "slot", slot.Format(time.RFC3339), "jitter_seconds", jitter)
			if err := s.sleep(ctx, time.Duration(jitter)*time.Second); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		s.runScheduledRound(ctx)
		if ctx.Err() != nil {
			return nil
		}
		s.syncIfDue(ctx)
		slot = slot.Add(time.Hour)
	}
}

func (s *Service) syncIfDue(ctx context.Context) {
	if s.cfg.Syncer == nil {
		return
	}
	if !s.cfg.Syncer.SyncDue(s.now()) {
		return
	}
	s.logger.Info("daily upstream sync check started")
	res, err := s.cfg.Syncer.Sync(ctx, false)
	if err != nil {
		if ctx.Err() == nil {
			s.logger.Warn("daily upstream sync failed; keeping current data", "err", err)
		}
		return
	}
	if res.Unchanged {
		s.logger.Info("daily upstream sync check complete; upstream unchanged", "sha", res.UpstreamSHA)
	} else {
		s.logger.Info("daily upstream sync complete", "sha", res.UpstreamSHA, "files", res.Files)
	}
}

func familiesString(fs []network.Family) string {
	out := ""
	for i, f := range fs {
		if i > 0 {
			out += ","
		}
		out += string(f)
	}
	return out
}
