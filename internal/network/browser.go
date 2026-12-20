package network

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
)

const maxResponseBytes = 8 << 20

// Header is an ordered request header.
type Header struct {
	Name  string
	Value string
}

// StoredCookie is a JSON-serialisable cookie jar entry.
type StoredCookie struct {
	HostKey  string    `json:"host_key,omitempty"`
	Name     string    `json:"name"`
	Value    string    `json:"value"`
	Path     string    `json:"path,omitempty"`
	Domain   string    `json:"domain,omitempty"`
	Expires  time.Time `json:"expires,omitempty"`
	MaxAge   int       `json:"max_age,omitempty"`
	Secure   bool      `json:"secure,omitempty"`
	HttpOnly bool      `json:"http_only,omitempty"`
	SameSite int       `json:"same_site,omitempty"`
}

// BrowserClient wraps tls-client with an ordered-header API, a cookie jar and
// JSON cookie persistence.
type BrowserClient struct {
	client      tls_client.HttpClient
	jar         tls_client.CookieJar
	profileName string
}

// NewBrowserClient creates a browser-impersonating client. All TCP dials are
// forced through family and, when set, the given interface.
func NewBrowserClient(family Family, iface, profileName string, profile profiles.ClientProfile, timeout time.Duration) (*BrowserClient, error) {
	if timeout <= 0 {
		timeout = 25 * time.Second
	}
	jar := tls_client.NewCookieJar()
	opts := []tls_client.HttpClientOption{
		tls_client.WithClientProfile(profile),
		tls_client.WithCookieJar(jar),
		tls_client.WithTimeoutMilliseconds(int(timeout / time.Millisecond)),
		tls_client.WithDisableHttp3(),
		tls_client.WithDialContext(dialContextFor(family, iface, 15*time.Second)),
	}
	if family == Family4 {
		opts = append(opts, tls_client.WithDisableIPV6())
	} else {
		opts = append(opts, tls_client.WithDisableIPV4())
	}
	client, err := tls_client.NewHttpClient(tls_client.NewNoopLogger(), opts...)
	if err != nil {
		return nil, fmt.Errorf("create %s client (%s): %w", profileName, family.Label(), err)
	}
	return &BrowserClient{client: client, jar: jar, profileName: profileName}, nil
}

func (c *BrowserClient) ProfileName() string { return c.profileName }

// Fetch sends an ordered-header GET request and reads the (decompressed) body.
func (c *BrowserClient) Fetch(ctx context.Context, rawurl string, headers []Header) (int, []byte, error) {
	req, err := fhttp.NewRequestWithContext(ctx, http.MethodGet, rawurl, nil)
	if err != nil {
		return 0, nil, err
	}
	order := make([]string, 0, len(headers))
	for _, h := range headers {
		if h.Name == "" {
			continue
		}
		req.Header.Set(h.Name, h.Value)
		order = append(order, strings.ToLower(h.Name))
	}
	req.Header[fhttp.HeaderOrderKey] = order
	req.Header[fhttp.PHeaderOrderKey] = []string{":method", ":authority", ":scheme", ":path"}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if readErr != nil {
		return resp.StatusCode, body, readErr
	}
	return resp.StatusCode, body, nil
}

func (c *BrowserClient) Close() {
	if c != nil && c.client != nil {
		c.client.CloseIdleConnections()
	}
}

// ExportCookies returns all cookies currently in the jar.
func (c *BrowserClient) ExportCookies() []StoredCookie {
	all := c.jar.GetAllCookies()
	hosts := make([]string, 0, len(all))
	for host := range all {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)
	now := time.Now()
	var out []StoredCookie
	for _, host := range hosts {
		cookies := all[host]
		for _, ck := range cookies {
			if ck == nil || ck.Name == "" {
				continue
			}
			if ck.MaxAge < 0 || (!ck.Expires.IsZero() && ck.Expires.Before(now)) {
				continue
			}
			out = append(out, StoredCookie{
				HostKey:  host,
				Name:     ck.Name,
				Value:    ck.Value,
				Path:     ck.Path,
				Domain:   ck.Domain,
				Expires:  ck.Expires,
				MaxAge:   ck.MaxAge,
				Secure:   ck.Secure,
				HttpOnly: ck.HttpOnly,
				SameSite: int(ck.SameSite),
			})
		}
	}
	return out
}

// ImportCookies restores cookies exported by ExportCookies.
func (c *BrowserClient) ImportCookies(cookies []StoredCookie) error {
	for _, sc := range cookies {
		if sc.Name == "" {
			continue
		}
		host := strings.TrimSpace(sc.HostKey)
		if host == "" {
			host = strings.TrimPrefix(strings.TrimSpace(sc.Domain), ".")
		}
		if host == "" {
			return fmt.Errorf("cookie %q has neither domain nor host key", sc.Name)
		}
		u := &url.URL{Scheme: "https", Host: host}
		ck := &fhttp.Cookie{
			Name:     sc.Name,
			Value:    sc.Value,
			Path:     sc.Path,
			Domain:   sc.Domain,
			Expires:  sc.Expires,
			MaxAge:   sc.MaxAge,
			Secure:   sc.Secure,
			HttpOnly: sc.HttpOnly,
			SameSite: fhttp.SameSite(sc.SameSite),
		}
		c.jar.SetCookies(u, []*fhttp.Cookie{ck})
	}
	return nil
}

// CookieFile is the on-disk cookie jar format.
type CookieFile struct {
	Version int            `json:"version"`
	Cookies []StoredCookie `json:"cookies"`
}

func EncodeCookieFile(cookies []StoredCookie) ([]byte, error) {
	data, err := json.MarshalIndent(CookieFile{Version: 1, Cookies: cookies}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func DecodeCookieFile(data []byte) ([]StoredCookie, error) {
	var f CookieFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, err
	}
	if f.Version != 1 {
		return nil, fmt.Errorf("unsupported cookie file version %d", f.Version)
	}
	return f.Cookies, nil
}
