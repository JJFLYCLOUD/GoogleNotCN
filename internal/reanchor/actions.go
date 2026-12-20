package reanchor

import (
	"fmt"
	"math"
	"math/rand"
	"net/url"
	"strings"
	"time"

	"googlenotcn/internal/dataset"
)

// Kind is one maintenance action.
type Kind string

const (
	KindSearch   Kind = "search"
	KindNews     Kind = "news"
	KindMaps     Kind = "maps"
	KindYouTube  Kind = "youtube"
	KindEco      Kind = "eco"
	KindNetprobe Kind = "netprobe"
)

var platformProbes = map[string]string{
	"android": "https://connectivitycheck.gstatic.com/generate_204",
	"ios":     "https://captive.apple.com/hotspot-detect.html",
	"macos":   "https://captive.apple.com/hotspot-detect.html",
	"windows": "https://www.msftconnecttest.com/connecttest.txt",
	"linux":   "https://connectivitycheck.gstatic.com/generate_204",
}

var ecoURLs = []string{
	"https://about.google/",
	"https://safety.google/",
	"https://support.google.com/?hl={hl}",
}

var mapLocalTerms = map[string][]string{
	"en": {"coffee near me", "pharmacy near me", "gas station near me", "grocery store near me", "restaurants near me", "parking near me", "post office near me", "bakery near me", "gym near me", "hardware store near me"},
	"ja": {"近くのコンビニ", "近くのカフェ", "近くの薬局", "近くのガソリンスタンド", "近くのスーパー", "近くの駐車場", "近くの郵便局", "近くのパン屋"},
	"de": {"Tankstelle in der Nähe", "Apotheke in der Nähe", "Supermarkt in der Nähe", "Café in der Nähe", "Parkplatz in der Nähe", "Post in der Nähe", "Bäckerei in der Nähe"},
	"fr": {"pharmacie à proximité", "café à proximité", "station-service à proximité", "supermarché à proximité", "parking à proximité", "boulangerie à proximité"},
	"es": {"farmacia cerca de mí", "cafetería cerca de mí", "gasolinera cerca de mí", "supermercado cerca de mí", "aparcamiento cerca de mí", "panadería cerca de mí"},
	"ko": {"근처 편의점", "근처 카페", "근처 약국", "근처 주유소", "근처 마트", "근처 주차장", "근처 우체국"},
	"zh": {"附近的便利店", "附近的咖啡店", "附近的药店", "附近的加油站", "附近的超市", "附近的停车场", "附近的邮局", "附近的面包店"},
}

// PickKind selects an action according to the persona platform mix.
func PickKind(rng *rand.Rand, platform string) Kind {
	dice := rng.Intn(100)
	type cut struct {
		until int
		kind  Kind
	}
	var cuts []cut
	switch platform {
	case "android", "ios", "macos":
		cuts = []cut{{22, KindSearch}, {47, KindNews}, {72, KindMaps}, {90, KindYouTube}, {100, KindNetprobe}}
	default:
		cuts = []cut{{22, KindSearch}, {50, KindNews}, {65, KindYouTube}, {82, KindMaps}, {100, KindEco}}
	}
	for _, c := range cuts {
		if dice < c.until {
			return c.kind
		}
	}
	return cuts[len(cuts)-1].kind
}

func localMapTerms(hl string) ([]string, bool) {
	base := strings.ToLower(strings.SplitN(hl, "-", 2)[0])
	terms, ok := mapLocalTerms[base]
	return terms, ok
}

// MapLocalTerm returns a local facility search term, falling back to English
// for callers that explicitly need a Maps term. PickKeyword does not call it
// for unsupported languages.
func MapLocalTerm(rng *rand.Rand, hl string) string {
	terms, ok := localMapTerms(hl)
	if !ok {
		terms = mapLocalTerms["en"]
	}
	return terms[rng.Intn(len(terms))]
}

// PickKeyword picks a keyword; Maps actions mostly use local facility terms
// when a template exists for the language, otherwise they use Trends/seed
// keywords in the target language.
func PickKeyword(rng *rand.Rand, kind Kind, hl string, keywords []string) string {
	if kind == KindMaps && rng.Float64() < 0.75 {
		if terms, ok := localMapTerms(hl); ok {
			return terms[rng.Intn(len(terms))]
		}
	}
	return keywords[rng.Intn(len(keywords))]
}

// AcceptLanguage mirrors the original formatting.
func AcceptLanguage(region *dataset.Region) string {
	hl := region.HL
	base, _, hasRegion := strings.Cut(hl, "-")
	if hasRegion {
		return fmt.Sprintf("%s,%s;q=0.9,en-US;q=0.6,en;q=0.5", hl, base)
	}
	return fmt.Sprintf("%s-%s,%s;q=0.9,en-US;q=0.6,en;q=0.5", hl, region.GL, hl)
}

func formatCoord(v float64) string {
	return fmt.Sprintf("%.6f", v)
}

// BuildURL builds the request URL for one action.
func BuildURL(rng *rand.Rand, kind Kind, p Persona, region *dataset.Region, keyword string, lat, lon float64) string {
	hl := url.QueryEscape(region.HL)
	gl := url.QueryEscape(region.GL)
	lang := "hl=" + hl + "&gl=" + gl
	switch kind {
	case KindSearch:
		return "https://www.google.com/search?q=" + url.QueryEscape(keyword) + "&" + lang
	case KindNews:
		return "https://news.google.com/home?" + lang
	case KindMaps:
		return "https://www.google.com/maps/search/" + url.QueryEscape(keyword) + "/@" + formatCoord(lat) + "," + formatCoord(lon) + ",17z?" + lang
	case KindYouTube:
		return "https://www.youtube.com/?hl=" + hl + "&gl=" + gl
	case KindEco:
		u := ecoURLs[rng.Intn(len(ecoURLs))]
		return strings.ReplaceAll(u, "{hl}", hl)
	case KindNetprobe:
		if u, ok := platformProbes[p.Platform]; ok {
			return u
		}
		return platformProbes["linux"]
	default:
		return "https://www.google.com/"
	}
}

// PickActionCount returns 5-8 actions (legacy helper).
func PickActionCount(rng *rand.Rand) int {
	return 5 + rng.Intn(4)
}

// TargetLocalHour approximates the local hour at the target from its
// longitude (1 degree = 4 minutes of solar time). It is used only to shape
// hourly activity intensity.
func TargetLocalHour(lon float64, now time.Time) int {
	offsetMinutes := int(math.Round(lon * 4))
	return now.UTC().Add(time.Duration(offsetMinutes) * time.Minute).Hour()
}

// PickActionBudget returns the number of actions and the maximum round window
// for a target-local hour. The scheduler still runs at most one round per
// hour; only the amount of activity inside that round varies.
func PickActionBudget(localHour int, rng *rand.Rand) (actions int, window time.Duration) {
	localHour = ((localHour % 24) + 24) % 24
	switch {
	case localHour < 6: // late night: light activity
		return 2 + rng.Intn(3), 30 * time.Minute
	case localHour < 9: // early morning
		return 6 + rng.Intn(5), 45 * time.Minute
	case localHour < 12: // morning
		return 10 + rng.Intn(7), 50 * time.Minute
	case localHour < 18: // daytime
		return 12 + rng.Intn(7), 50 * time.Minute
	case localHour < 23: // evening peak
		return 12 + rng.Intn(9), 50 * time.Minute
	default: // 23:00
		return 5 + rng.Intn(4), 40 * time.Minute
	}
}

// SearchSuggestURL builds a lightweight Google autocomplete request.
func SearchSuggestURL(region *dataset.Region, keyword string) string {
	q := "client=chrome&hl=" + url.QueryEscape(region.HL) + "&gl=" + url.QueryEscape(region.GL) + "&q=" + url.QueryEscape(keyword)
	return "https://suggestqueries.google.com/complete/search?" + q
}

// NewsRSSURL builds the localized Google News RSS URL.
func NewsRSSURL(region *dataset.Region) string {
	base := strings.ToLower(strings.SplitN(region.HL, "-", 2)[0])
	if base == "" {
		base = "en"
	}
	geo := region.GL
	if geo == "UK" {
		geo = "GB"
	}
	return "https://news.google.com/rss?hl=" + url.QueryEscape(region.HL) +
		"&gl=" + url.QueryEscape(geo) + "&ceid=" + url.QueryEscape(geo+":"+base)
}

// MapsViewportURL builds a Google Maps viewport URL for the jittered target
// coordinates.
func MapsViewportURL(region *dataset.Region, lat, lon float64) string {
	return "https://www.google.com/maps/@" + formatCoord(lat) + "," + formatCoord(lon) + ",15z?hl=" +
		url.QueryEscape(region.HL) + "&gl=" + url.QueryEscape(region.GL)
}

// YouTubeSearchURL builds a localized YouTube search URL.
func YouTubeSearchURL(region *dataset.Region, keyword string) string {
	return "https://www.youtube.com/results?search_query=" + url.QueryEscape(keyword) +
		"&hl=" + url.QueryEscape(region.HL) + "&gl=" + url.QueryEscape(region.GL)
}

// PickDelay returns the dwell time between actions.
func PickDelay(rng *rand.Rand, fast bool) time.Duration {
	if fast {
		return time.Duration(1+rng.Intn(3)) * time.Second
	}
	return time.Duration(45+rng.Intn(31)) * time.Second
}
