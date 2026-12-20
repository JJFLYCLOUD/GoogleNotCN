package network

import (
	"fmt"
	"net"
	"strings"
)

// Family is an IP family used for egress selection.
type Family string

const (
	Family4 Family = "ipv4"
	Family6 Family = "ipv6"
)

// ParseFamilies parses ipv4, ipv6 or both (also 4, 6).
func ParseFamilies(s string) ([]Family, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "both":
		return []Family{Family4, Family6}, nil
	case "ipv4", "4", "v4":
		return []Family{Family4}, nil
	case "ipv6", "6", "v6":
		return []Family{Family6}, nil
	default:
		return nil, fmt.Errorf("invalid ip version %q (want ipv4, ipv6 or both)", s)
	}
}

func (f Family) Network() string {
	if f == Family6 {
		return "tcp6"
	}
	return "tcp4"
}

func (f Family) IPVersion() string {
	if f == Family6 {
		return "6"
	}
	return "4"
}

func (f Family) Label() string {
	if f == Family6 {
		return "IPv6"
	}
	return "IPv4"
}

func (f Family) MatchesIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if f == Family6 {
		return ip.To4() == nil && ip.To16() != nil
	}
	return ip.To4() != nil
}

func ParseFamily(s string) (Family, error) {
	fs, err := ParseFamilies(s)
	if err != nil {
		return "", err
	}
	if len(fs) != 1 {
		return "", fmt.Errorf("expected exactly one IP family, got %q", s)
	}
	return fs[0], nil
}
