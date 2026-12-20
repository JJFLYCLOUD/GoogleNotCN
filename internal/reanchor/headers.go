package reanchor

import (
	"fmt"
	"net/url"
	"strings"

	"googlenotcn/internal/dataset"
	"googlenotcn/internal/network"
)

const navigationAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"
const firefoxAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
const safariAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
const acceptEncoding = "gzip, deflate, br, zstd"

func h(name, value string) network.Header {
	return network.Header{Name: name, Value: value}
}

func fetchSite(targetURL, referer string) string {
	if referer == "" {
		return "none"
	}
	t, err1 := url.Parse(targetURL)
	r, err2 := url.Parse(referer)
	if err1 != nil || err2 != nil || t.Hostname() == "" || r.Hostname() == "" {
		return "cross-site"
	}
	th, rh := t.Hostname(), r.Hostname()
	if th == rh {
		return "same-origin"
	}
	if registrableTail(th) == registrableTail(rh) {
		return "same-site"
	}
	return "cross-site"
}

func registrableTail(host string) string {
	parts := strings.Split(host, ".")
	if len(parts) <= 2 {
		return host
	}
	return strings.Join(parts[len(parts)-2:], ".")
}

func chromePlatform(p Persona) (platform, mobile string) {
	switch p.Platform {
	case "windows":
		return "Windows", "?0"
	case "macos":
		return "macOS", "?0"
	case "android":
		return "Android", "?1"
	default:
		return "Linux", "?0"
	}
}

// BuildNavigationHeaders builds coherent, ordered browser headers for a
// top-level navigation request.
func BuildNavigationHeaders(p Persona, region *dataset.Region, targetURL, referer string) []network.Header {
	site := fetchSite(targetURL, referer)
	lang := AcceptLanguage(region)
	chromeUA := fmt.Sprintf(`"Chromium";v="%d", "Google Chrome";v="%d", "Not?A_Brand";v="24"`, p.ChromeMajor, p.ChromeMajor)
	switch p.Browser {
	case "chrome":
		platform, mobile := chromePlatform(p)
		headers := []network.Header{
			h("sec-ch-ua", chromeUA),
			h("sec-ch-ua-mobile", mobile),
			h("sec-ch-ua-platform", `"`+platform+`"`),
			h("upgrade-insecure-requests", "1"),
			h("user-agent", p.UA),
			h("accept", navigationAccept),
			h("sec-fetch-site", site),
			h("sec-fetch-mode", "navigate"),
			h("sec-fetch-user", "?1"),
			h("sec-fetch-dest", "document"),
		}
		if referer != "" {
			headers = append(headers, h("referer", referer))
		}
		return append(headers,
			h("accept-encoding", acceptEncoding),
			h("accept-language", lang),
			h("priority", "u=0, i"),
		)
	case "firefox":
		headers := []network.Header{
			h("user-agent", p.UA),
			h("accept", firefoxAccept),
			h("accept-language", lang),
			h("accept-encoding", acceptEncoding),
		}
		if referer != "" {
			headers = append(headers, h("referer", referer))
		}
		return append(headers,
			h("sec-fetch-dest", "document"),
			h("sec-fetch-mode", "navigate"),
			h("sec-fetch-site", site),
			h("sec-fetch-user", "?1"),
			h("priority", "u=0, i"),
		)
	case "safari":
		headers := []network.Header{
			h("accept", safariAccept),
			h("sec-fetch-site", site),
			h("user-agent", p.UA),
			h("accept-language", lang),
			h("accept-encoding", acceptEncoding),
		}
		if referer != "" {
			headers = append(headers, h("referer", referer))
		}
		return append(headers,
			h("sec-fetch-dest", "document"),
			h("sec-fetch-mode", "navigate"),
			h("sec-fetch-user", "?1"),
		)
	default:
		return []network.Header{
			h("user-agent", p.UA),
			h("accept", navigationAccept),
			h("accept-language", lang),
			h("accept-encoding", acceptEncoding),
		}
	}
}
