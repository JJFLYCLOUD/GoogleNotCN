package network

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseFamilies(t *testing.T) {
	cases := map[string][]Family{
		"":     {Family4, Family6},
		"both": {Family4, Family6},
		"ipv4": {Family4},
		"4":    {Family4},
		"IPv6": {Family6},
		" 6 ":  {Family6},
	}
	for in, want := range cases {
		got, err := ParseFamilies(in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if len(got) != len(want) {
			t.Fatalf("%q: got %v want %v", in, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%q: got %v want %v", in, got, want)
			}
		}
	}
	if _, err := ParseFamilies("ipv5"); err == nil {
		t.Fatal("expected error")
	}
}

func TestFamilyMatchesIP(t *testing.T) {
	if !Family4.MatchesIP([]byte{1, 2, 3, 4}) {
		t.Fatal("v4 should match Family4")
	}
	if Family6.MatchesIP([]byte{1, 2, 3, 4}) {
		t.Fatal("v4 must not match Family6")
	}
	if !Family6.MatchesIP([]byte{0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1}) {
		t.Fatal("v6 should match Family6")
	}
}

func TestFallbackDoerFallsThrough(t *testing.T) {
	var hits []string
	s1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, "s1")
		_, _ = io.WriteString(w, "one")
	}))
	defer s1.Close()
	s2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, "s2")
		_, _ = io.WriteString(w, "two")
	}))
	defer s2.Close()

	bad := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unreachable")
	})}
	good := s2.Client()
	d := &FallbackDoer{Clients: []*http.Client{bad, good}}
	if _, err := d.Do(mustRequest(t, s2.URL)); err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0] != "s2" {
		t.Fatalf("hits = %v", hits)
	}
	// Both fail: original error chain retained.
	d2 := &FallbackDoer{Clients: []*http.Client{bad, bad}}
	if _, err := d2.Do(mustRequest(t, s2.URL)); err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("err = %v", err)
	}
	_ = s1
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mustRequest(t *testing.T, u string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestAvailableFamiliesWithoutInterface(t *testing.T) {
	avail, unavail, err := AvailableFamilies("", []Family{Family4, Family6})
	if err != nil {
		t.Fatal(err)
	}
	if len(avail) != 2 || len(unavail) != 0 {
		t.Fatalf("avail=%v unavail=%v", avail, unavail)
	}
	if _, _, err := AvailableFamilies("definitely-not-an-iface", []Family{Family4}); err == nil {
		t.Fatal("expected error for missing interface")
	}
}

func TestDetectPublicIP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, " 203.0.113.9\n")
	}))
	defer srv.Close()
	old := PublicIPEndpoints
	PublicIPEndpoints = []string{srv.URL}
	defer func() { PublicIPEndpoints = old }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ip, err := DetectPublicIP(ctx, Family4, "", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if ip != "203.0.113.9" {
		t.Fatalf("ip = %q", ip)
	}
	// The v4-only mock is rejected when asking for IPv6.
	if ip, err := DetectPublicIP(ctx, Family6, "", 5*time.Second); err == nil {
		t.Fatalf("expected family mismatch, got %q", ip)
	}
}

func TestDialContextBindsInterface(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("SO_BINDTODEVICE test is Linux-only")
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			_ = c.Close()
		}
		accepted <- err
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// Binding to loopback must still allow the local TCP connection.
	dial := dialContextFor(Family4, "lo", 3*time.Second)
	conn, err := dial(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial with SO_BINDTODEVICE lo: %v", err)
	}
	_ = conn.Close()
	if err := <-accepted; err != nil {
		t.Fatalf("accept: %v", err)
	}
	// A nonexistent interface must fail instead of silently using the default route.
	badDial := dialContextFor(Family4, "no-such-iface-xyz", 3*time.Second)
	_, err = badDial(ctx, "tcp", ln.Addr().String())
	if err == nil {
		t.Fatal("dial with nonexistent interface unexpectedly succeeded")
	}
	if !strings.Contains(err.Error(), "SO_BINDTODEVICE") {
		t.Fatalf("error does not identify interface binding: %v", err)
	}
}

func TestFamilyReachable(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	old := ReachabilityTarget
	ReachabilityTarget = ln.Addr().String()
	defer func() {
		ReachabilityTarget = old
		_ = ln.Close()
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := FamilyReachable(ctx, Family4, "", 2*time.Second); err != nil {
		t.Fatalf("IPv4 local listener should be reachable: %v", err)
	}
	// The same IPv4-only listener cannot be reached over tcp6.
	if err := FamilyReachable(ctx, Family6, "", time.Second); err == nil {
		t.Fatal("IPv4 listener unexpectedly reachable via IPv6")
	}
}

func TestCookieFileRoundTrip(t *testing.T) {
	in := []StoredCookie{{HostKey: "google.com", Name: "NID", Value: "abc", Domain: ".google.com", Path: "/", Secure: true, HttpOnly: true}}
	data, err := EncodeCookieFile(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeCookieFile(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0].Name != "NID" || out[0].Value != "abc" || out[0].Domain != ".google.com" {
		t.Fatalf("out = %+v", out)
	}
	if _, err := DecodeCookieFile([]byte(`{"version":99}`)); err == nil {
		t.Fatal("expected unsupported version error")
	}
}
