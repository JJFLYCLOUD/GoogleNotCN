package network

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// ErrFamilyUnavailable means the interface has no usable address for the
// requested IP family.
var ErrFamilyUnavailable = errors.New("IP family unavailable on interface")

// InterfaceFamilies reports which families an interface currently has a
// routable (non-loopback, non-link-local) address for.
type InterfaceFamilies struct {
	IPv4 bool
	IPv6 bool
}

func InspectInterface(iface string) (InterfaceFamilies, error) {
	var out InterfaceFamilies
	if iface == "" {
		return out, errors.New("interface name is empty")
	}
	info, err := net.InterfaceByName(iface)
	if err != nil {
		return out, fmt.Errorf("interface %q: %w", iface, err)
	}
	addrs, err := info.Addrs()
	if err != nil {
		return out, fmt.Errorf("list addresses of %q: %w", iface, err)
	}
	for _, a := range addrs {
		ip, _, err := net.ParseCIDR(a.String())
		if err != nil {
			ip = net.ParseIP(a.String())
		}
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			continue
		}
		if ip.To4() != nil {
			out.IPv4 = true
		} else if ip.IsGlobalUnicast() {
			out.IPv6 = true
		}
	}
	return out, nil
}

// AvailableFamilies filters desired families by interface address presence.
// With no interface, every desired family is returned as available.
func AvailableFamilies(iface string, desired []Family) (available, unavailable []Family, err error) {
	if iface == "" {
		return append([]Family(nil), desired...), nil, nil
	}
	info, err := InspectInterface(iface)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range desired {
		ok := (f == Family4 && info.IPv4) || (f == Family6 && info.IPv6)
		if ok {
			available = append(available, f)
		} else {
			unavailable = append(unavailable, f)
		}
	}
	return available, unavailable, nil
}

func dialContextFor(family Family, iface string, timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, _, addr string) (net.Conn, error) {
		d := &net.Dialer{
			Timeout:   timeout,
			KeepAlive: 30 * time.Second,
		}
		if iface != "" {
			if !InterfaceBindSupported() {
				return nil, fmt.Errorf("bind to interface %q: %w", iface, ErrFamilyUnavailable)
			}
			d.Control = bindControl(iface)
		}
		conn, err := d.DialContext(ctx, family.Network(), addr)
		if err != nil && iface != "" && (errors.Is(err, os.ErrPermission) || errors.Is(err, unix.EPERM)) {
			return nil, fmt.Errorf("bind to interface %q: %w (root or CAP_NET_RAW is required for SO_BINDTODEVICE)", iface, err)
		}
		return conn, err
	}
}

// NewHTTPClient returns a plain net/http client whose TCP connections are
// restricted to the family and optionally bound to an interface.
func NewHTTPClient(family Family, iface string, timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	tr := &http.Transport{
		Proxy:                 nil, // never let an environment proxy bypass the selected interface
		DialContext:           dialContextFor(family, iface, 15*time.Second),
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: timeout,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConns:          10,
		MaxIdleConnsPerHost:   4,
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}

// Doer is the subset of *http.Client needed by the dataset code.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// FallbackDoer tries each configured family client in order for GET requests.
// A transport error on IPv4 falls through to IPv6 and vice versa.
type FallbackDoer struct {
	Clients []*http.Client
}

func (f *FallbackDoer) Do(req *http.Request) (*http.Response, error) {
	var errs []error
	for i, c := range f.Clients {
		r := req
		if i > 0 {
			r = req.Clone(req.Context())
		}
		resp, err := c.Do(r)
		if err == nil {
			return resp, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

func (f *FallbackDoer) CloseIdleConnections() {
	for _, c := range f.Clients {
		if tr, ok := c.Transport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
	}
}

// NewControlDoer builds a fallback doer for data sync and on-demand fetches.
// Families unavailable on iface are skipped; with no interface every desired
// family becomes a fallback candidate, IPv4 first.
func NewControlDoer(families []Family, iface string, timeout time.Duration) (*FallbackDoer, error) {
	available, _, err := AvailableFamilies(iface, families)
	if err != nil {
		return nil, err
	}
	if len(available) == 0 {
		return nil, fmt.Errorf("%w: interface %q", ErrFamilyUnavailable, iface)
	}
	ordered := make([]Family, 0, len(available))
	for _, want := range []Family{Family4, Family6} {
		for _, f := range available {
			if f == want {
				ordered = append(ordered, f)
			}
		}
	}
	doer := &FallbackDoer{}
	for _, f := range ordered {
		doer.Clients = append(doer.Clients, NewHTTPClient(f, iface, timeout))
	}
	return doer, nil
}

// PublicIPEndpoints are tried in order. Responses are plain text IPs.
var PublicIPEndpoints = []string{
	"https://api.ip.sb/ip",
	"https://api64.ipify.org",
	"https://ifconfig.me/ip",
}

// ReachabilityTarget is the TCP endpoint used to decide whether a family is
// usable for a "both" round. It is only a connectivity check, not HTTP.
var ReachabilityTarget = "www.google.com:443"

// FamilyReachable attempts a TCP connection through the selected family and
// interface. It is used to skip an unavailable family in "both" mode.
func FamilyReachable(ctx context.Context, family Family, iface string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := dialContextFor(family, iface, timeout)(cctx, "tcp", ReachabilityTarget)
	if err != nil {
		return fmt.Errorf("%s egress unreachable: %w", family.Label(), err)
	}
	_ = conn.Close()
	return nil
}

// DetectPublicIP discovers the egress IP for one family, using only the
// family and interface selected.
func DetectPublicIP(ctx context.Context, family Family, iface string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	client := NewHTTPClient(family, iface, timeout)
	var errs []error
	for _, endpoint := range PublicIPEndpoints {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		req.Header.Set("User-Agent", "curl/8.0")
		req.Header.Set("Accept", "text/plain")
		resp, err := client.Do(req)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", endpoint, err))
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 256))
		_ = resp.Body.Close()
		if readErr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", endpoint, readErr))
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			errs = append(errs, fmt.Errorf("%s: HTTP %d", endpoint, resp.StatusCode))
			continue
		}
		ip := net.ParseIP(strings.TrimSpace(string(body)))
		if ip == nil || !family.MatchesIP(ip) {
			errs = append(errs, fmt.Errorf("%s: unexpected address %q for %s", endpoint, strings.TrimSpace(string(body)), family))
			continue
		}
		return ip.String(), nil
	}
	return "", fmt.Errorf("detect %s egress IP: %w", family.Label(), errors.Join(errs...))
}
