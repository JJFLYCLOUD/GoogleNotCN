package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand"
	"strings"
	"testing"
	"time"

	"googlenotcn/internal/dataset"
	"googlenotcn/internal/network"
	"googlenotcn/internal/reanchor"
	"googlenotcn/internal/state"
	"googlenotcn/internal/target"
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestNextIntervalSlot(t *testing.T) {
	anchor := time.Date(2026, 12, 20, 10, 23, 0, 0, time.UTC)
	cases := []struct {
		now, want time.Time
	}{
		{anchor, time.Date(2026, 12, 20, 11, 23, 0, 0, time.UTC)},
		{anchor.Add(time.Second), time.Date(2026, 12, 20, 11, 23, 0, 0, time.UTC)},
		{time.Date(2026, 12, 20, 11, 22, 59, 0, time.UTC), time.Date(2026, 12, 20, 11, 23, 0, 0, time.UTC)},
		{time.Date(2026, 12, 20, 11, 23, 0, 0, time.UTC), time.Date(2026, 12, 20, 12, 23, 0, 0, time.UTC)},
		// Slots missed by a long round are skipped, never caught up.
		{time.Date(2026, 12, 20, 12, 40, 0, 0, time.UTC), time.Date(2026, 12, 20, 13, 23, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		if got := NextIntervalSlot(anchor, c.now); !got.Equal(c.want) {
			t.Fatalf("NextIntervalSlot(%v, %v) = %v, want %v", anchor, c.now, got, c.want)
		}
	}
	// Slot instants are preserved regardless of the anchor's time zone.
	ist := time.FixedZone("IST", 5*3600+1800)
	anchorIST := time.Date(2026, 12, 20, 15, 53, 0, 0, ist) // 10:23 UTC
	got := NextIntervalSlot(anchorIST, time.Date(2026, 12, 20, 10, 30, 0, 0, time.UTC))
	if want := time.Date(2026, 12, 20, 11, 23, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("NextIntervalSlot(IST) = %v, want %v", got, want)
	}
}

func TestRunForeverRunsStartupRoundThenIntervalSlotsWithJitter(t *testing.T) {
	st, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Pick a seed whose first jitter draw is non-zero so three sleeps occur.
	seed := int64(1)
	for seed < 100 && rand.New(rand.NewSource(seed)).Intn(MaxJitterSeconds-MinJitterSeconds+1) == 0 {
		seed++
	}
	wantJitter := time.Duration(rand.New(rand.NewSource(seed)).Intn(181)) * time.Second

	fakeNow := time.Date(2026, 12, 20, 10, 23, 0, 0, time.UTC)
	var slept []time.Duration
	var rounds []network.Family
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	phase := 0
	cfg := Config{
		RegionRef: "JP/Osaka",
		Families:  []network.Family{network.Family4, network.Family6},
		State:     st,
		Logger:    quiet(),
		RNG:       rand.New(rand.NewSource(seed)),
		Now:       func() time.Time { return fakeNow },
		Reachable: func(context.Context, network.Family, string, time.Duration) error { return nil },
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			switch phase {
			case 0:
				phase = 1
				if len(rounds) != 2 {
					t.Errorf("startup round must run before first sleep; rounds = %v", rounds)
				}
				if d != time.Hour {
					t.Errorf("first interval wait = %v, want 1h", d)
				}
				fakeNow = fakeNow.Add(d)
				return nil
			case 1:
				phase = 2
				if d != wantJitter {
					t.Errorf("jitter wait = %v, want %v", d, wantJitter)
				}
				fakeNow = fakeNow.Add(d)
				return nil
			default:
				// After the scheduled round, wait for the next 1-hour slot.
				if len(rounds) != 4 {
					t.Errorf("rounds before next wait = %v", rounds)
				}
				if want := time.Hour - wantJitter; d != want {
					t.Errorf("next interval wait = %v, want %v", d, want)
				}
				cancel()
				return context.Canceled
			}
		},
		roundOverride: func(_ context.Context, f network.Family) error {
			rounds = append(rounds, f)
			return nil
		},
	}
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RunForever(ctx); err != nil {
		t.Fatalf("RunForever returned %v", err)
	}
	if len(rounds) != 4 || rounds[0] != network.Family4 || rounds[1] != network.Family6 ||
		rounds[2] != network.Family4 || rounds[3] != network.Family6 {
		t.Fatalf("rounds = %v", rounds)
	}
	if len(slept) != 3 {
		t.Fatalf("sleeps = %v", slept)
	}
	// Service lock must be released on exit.
	lock, err := state.AcquireLock(st.Path("service.lock"))
	if err != nil {
		t.Fatalf("service lock was not released: %v", err)
	}
	lock.Release()
}

func TestRunForeverRejectsSecondServiceInstance(t *testing.T) {
	st, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lock, err := state.AcquireLock(st.Path("service.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	svc, err := New(Config{RegionRef: "JP/Osaka", Families: []network.Family{network.Family4}, State: st, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RunForever(context.Background()); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunOnceRunsAllFamiliesAndJoinsErrors(t *testing.T) {
	st, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.New("v6 failed")
	var rounds []network.Family
	svc, err := New(Config{
		RegionRef: "JP/Osaka",
		Families:  []network.Family{network.Family4, network.Family6},
		State:     st,
		Logger:    quiet(),
		Reachable: func(context.Context, network.Family, string, time.Duration) error { return nil },
		roundOverride: func(_ context.Context, f network.Family) error {
			rounds = append(rounds, f)
			if f == network.Family6 {
				return sentinel
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	err = svc.RunOnce(context.Background())
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want sentinel", err)
	}
	if len(rounds) != 2 {
		t.Fatalf("v4 failure must not prevent v6: %v", rounds)
	}
}

func TestRunOnceSkipsUnreachableFamilyInBothMode(t *testing.T) {
	st, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var rounds []network.Family
	svc, err := New(Config{
		RegionRef: "JP/Osaka",
		Families:  []network.Family{network.Family4, network.Family6},
		State:     st,
		Logger:    quiet(),
		Reachable: func(_ context.Context, f network.Family, _ string, _ time.Duration) error {
			if f == network.Family6 {
				return errors.New("no IPv6 route")
			}
			return nil
		},
		roundOverride: func(_ context.Context, f network.Family) error {
			rounds = append(rounds, f)
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RunOnce(context.Background()); err != nil {
		t.Fatalf("unreachable IPv6 must not fail the round when IPv4 works: %v", err)
	}
	if len(rounds) != 1 || rounds[0] != network.Family4 {
		t.Fatalf("rounds = %v, want only ipv4", rounds)
	}
}

func TestRunOnceSingleFamilyFailureIsNotSkipped(t *testing.T) {
	st, _ := state.New(t.TempDir())
	called := 0
	svc, err := New(Config{
		RegionRef: "JP/Osaka",
		Families:  []network.Family{network.Family6},
		State:     st,
		Logger:    quiet(),
		Reachable: func(context.Context, network.Family, string, time.Duration) error {
			return errors.New("should not be called for a single explicit family")
		},
		roundOverride: func(_ context.Context, f network.Family) error {
			called++
			return errors.New("ipv6 failed")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RunOnce(context.Background()); err == nil {
		t.Fatal("explicit ipv6 failure must fail the run")
	}
	if called != 1 {
		t.Fatalf("called = %d", called)
	}
}

func TestNewValidatesConfig(t *testing.T) {
	st, _ := state.New(t.TempDir())
	// RegionRef is optional now: an empty value is valid and means automatic
	// public-IPv4 location.
	if _, err := New(Config{State: st, Families: []network.Family{network.Family4}}); err != nil {
		t.Fatalf("auto config without explicit region should be accepted: %v", err)
	}
	if _, err := New(Config{RegionRef: "JP/Osaka", State: st}); err == nil {
		t.Fatal("missing families should fail")
	}
	if _, err := New(Config{RegionRef: "JP/Osaka", Families: []network.Family{network.Family4}}); err == nil {
		t.Fatal("missing state should fail")
	}
}

type fakeTargetResolver struct {
	calls int
	plan  target.Result
	err   error
}

func (f *fakeTargetResolver) Resolve(context.Context) (target.Result, error) {
	f.calls++
	if f.err != nil {
		return target.Result{}, f.err
	}
	return f.plan, nil
}

func TestKnownEgressOnlySharedWithIPv4(t *testing.T) {
	plan := target.Result{EgressIP: "203.0.113.44", Auto: true}
	if got := knownEgressForFamily(network.Family4, plan); got != "203.0.113.44" {
		t.Fatalf("ipv4 known egress = %q", got)
	}
	if got := knownEgressForFamily(network.Family6, plan); got != "" {
		t.Fatalf("ipv6 must detect its own egress, got %q", got)
	}
}

func TestRunOnceAutoUsesOneIPv4TargetForBothFamilies(t *testing.T) {
	st, err := state.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolver := &fakeTargetResolver{plan: target.Result{
		Region:   &dataset.Region{Ref: "KR/Seoul", Country: "KR", City: "Seoul", Name: "South Korea - Seoul", Lat: 37.566, Lon: 126.978, HL: "ko", GL: "KR", KeywordFile: "kw_KR.txt"},
		EgressIP: "203.0.113.44",
		Auto:     true,
		Mode:     "library",
	}}
	type seen struct {
		family network.Family
		plan   target.Result
	}
	var calls []seen
	svc, err := New(Config{
		RegionRef: "", // automatic mode
		Families:  []network.Family{network.Family4, network.Family6},
		State:     st,
		Logger:    quiet(),
		Reachable: func(context.Context, network.Family, string, time.Duration) error { return nil },
		Resolver:  resolver,
		roundWithPlanOverride: func(_ context.Context, f network.Family, plan target.Result) error {
			calls = append(calls, seen{family: f, plan: plan})
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if resolver.calls != 1 {
		t.Fatalf("resolver calls = %d, want exactly one shared target", resolver.calls)
	}
	if len(calls) != 2 || calls[0].family != network.Family4 || calls[1].family != network.Family6 {
		t.Fatalf("calls = %+v", calls)
	}
	for _, c := range calls {
		if c.plan.Region.Ref != "KR/Seoul" || c.plan.EgressIP != "203.0.113.44" || !c.plan.Auto {
			t.Fatalf("family %s did not receive the IPv4-derived target: %+v", c.family, c.plan)
		}
	}
}

func TestRunOnceAutoTargetResolutionFailureStopsAllFamilies(t *testing.T) {
	st, _ := state.New(t.TempDir())
	resolver := &fakeTargetResolver{err: errors.New("no public IPv4")}
	rounds := 0
	svc, err := New(Config{
		Families:  []network.Family{network.Family4, network.Family6},
		State:     st,
		Logger:    quiet(),
		Reachable: func(context.Context, network.Family, string, time.Duration) error { return nil },
		Resolver:  resolver,
		roundWithPlanOverride: func(context.Context, network.Family, target.Result) error {
			rounds++
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RunOnce(context.Background()); err == nil || !strings.Contains(err.Error(), "no public IPv4") {
		t.Fatalf("err = %v", err)
	}
	if rounds != 0 {
		t.Fatalf("rounds = %d, want no family to run without a target", rounds)
	}
}

func TestDeviceCountDefaultsAndValidation(t *testing.T) {
	st, _ := state.New(t.TempDir())
	svc, err := New(Config{State: st, Families: []network.Family{network.Family4}, Logger: quiet()})
	if err != nil {
		t.Fatal(err)
	}
	if svc.cfg.Devices != 5 {
		t.Fatalf("default devices = %d, want 5", svc.cfg.Devices)
	}
	if _, err := New(Config{State: st, Families: []network.Family{network.Family4}, Devices: 1}); err != nil {
		t.Fatalf("devices=1 should be valid: %v", err)
	}
	if _, err := New(Config{State: st, Families: []network.Family{network.Family4}, Devices: len(reanchor.Personas)}); err != nil {
		t.Fatalf("devices=max should be valid: %v", err)
	}
	if _, err := New(Config{State: st, Families: []network.Family{network.Family4}, Devices: len(reanchor.Personas) + 1}); err == nil {
		t.Fatal("too many devices should fail")
	}
}

func TestRunOnceAutoIPv6RequiresResolver(t *testing.T) {
	st, _ := state.New(t.TempDir())
	// Auto mode resolves the target even when only IPv6 correction is enabled.
	// Without a store the resolver must fail rather than run IPv6 blindly.
	svc, err := New(Config{
		Families: []network.Family{network.Family6},
		State:    st,
		Logger:   quiet(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RunOnce(context.Background()); err == nil {
		t.Fatal("auto ipv6-only run without a resolver should fail")
	}
}
