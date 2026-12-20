package reanchor

import (
	"crypto/md5"
	"encoding/hex"
	"math/rand"
	"sort"

	"github.com/bogdanfinn/tls-client/profiles"
)

const DefaultDeviceCount = 5

// Persona is a fixed browser/device profile. The UA always matches the
// impersonated TLS/HTTP2 profile of the same browser family and version.
type Persona struct {
	Name        string
	Weight      int
	Platform    string // windows, macos, android, ios, linux
	Browser     string // chrome, firefox, safari
	ProfileName string
	Profile     profiles.ClientProfile
	UA          string
	ChromeMajor int
}

// Personas is the resident device roster. The first six entries keep the
// original device mix; two additional mobile devices allow selecting more
// than five devices explicitly via --devices.
var Personas = []Persona{
	{
		Name: "win-chrome", Weight: 28, Platform: "windows", Browser: "chrome",
		ProfileName: "chrome_154", Profile: profiles.Chrome_154, ChromeMajor: 154,
		UA: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.0.0 Safari/537.36",
	},
	{
		Name: "mac-chrome", Weight: 17, Platform: "macos", Browser: "chrome",
		ProfileName: "chrome_154", Profile: profiles.Chrome_154, ChromeMajor: 154,
		UA: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.0.0 Safari/537.36",
	},
	{
		Name: "android-chrome", Weight: 15, Platform: "android", Browser: "chrome",
		ProfileName: "chrome_154", Profile: profiles.Chrome_154, ChromeMajor: 154,
		UA: "Mozilla/5.0 (Linux; Android 16; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.0.0 Mobile Safari/537.36",
	},
	{
		Name: "iphone-safari", Weight: 10, Platform: "ios", Browser: "safari",
		ProfileName: "safari_ios_26_0", Profile: profiles.Safari_IOS_26_0,
		UA: "Mozilla/5.0 (iPhone; CPU iPhone OS 26_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Mobile/15E148 Safari/604.1",
	},
	{
		Name: "win-firefox", Weight: 9, Platform: "windows", Browser: "firefox",
		ProfileName: "firefox_148", Profile: profiles.Firefox_148,
		UA: "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:148.0) Gecko/20100101 Firefox/148.0",
	},
	{
		Name: "mac-safari", Weight: 6, Platform: "macos", Browser: "safari",
		ProfileName: "safari_27_2", Profile: profiles.Safari_27_2,
		UA: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/27.2 Safari/605.1.15",
	},
	{
		Name: "samsung-chrome", Weight: 9, Platform: "android", Browser: "chrome",
		ProfileName: "chrome_154", Profile: profiles.Chrome_154, ChromeMajor: 154,
		UA: "Mozilla/5.0 (Linux; Android 16; SM-S938B) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.0.0 Mobile Safari/537.36",
	},
	{
		Name: "ipad-safari", Weight: 6, Platform: "ios", Browser: "safari",
		ProfileName: "safari_ios_26_0", Profile: profiles.Safari_IOS_26_0,
		UA: "Mozilla/5.0 (iPad; CPU OS 26_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/26.0 Mobile/15E148 Safari/604.1",
	},
}

// PoolForIP deterministically selects deviceCount devices for an egress IP.
// When omitted, deviceCount defaults to DefaultDeviceCount (5). Values are
// clamped to [1, len(Personas)].
func PoolForIP(ip string, deviceCount ...int) []Persona {
	count := DefaultDeviceCount
	if len(deviceCount) > 0 {
		count = deviceCount[0]
	}
	if count < 1 {
		count = 1
	}
	if count > len(Personas) {
		count = len(Personas)
	}
	type ranked struct {
		p   Persona
		key string
	}
	all := make([]ranked, 0, len(Personas))
	for _, p := range Personas {
		sum := md5.Sum([]byte(ip + "|" + p.Name))
		all = append(all, ranked{p: p, key: hex.EncodeToString(sum[:])})
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].key != all[j].key {
			return all[i].key < all[j].key
		}
		return all[i].p.Name < all[j].p.Name
	})
	out := make([]Persona, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, all[i].p)
	}
	return out
}

// PickPersona picks one persona from the pool using the original weights.
func PickPersona(rng *rand.Rand, pool []Persona) Persona {
	total := 0
	for _, p := range pool {
		total += p.Weight
	}
	if total <= 0 {
		return pool[0]
	}
	n := rng.Intn(total)
	for _, p := range pool {
		if n < p.Weight {
			return p
		}
		n -= p.Weight
	}
	return pool[len(pool)-1]
}
