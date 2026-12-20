package reanchor

import (
	"crypto/md5"
	"encoding/binary"
	"math"
	"math/rand"
)

// HomeForIP fixes a virtual home within +/-0.012 degrees (about +/-1.3 km) of
// the region anchor, using the egress IP or a persisted install seed. The
// home stays identical across rounds.
func HomeForIP(seed, regionRef string, lat, lon float64) (float64, float64) {
	sum := md5.Sum([]byte("home|" + seed + "|" + regionRef))
	offLat := float64(int(binary.BigEndian.Uint16(sum[0:2]))%241-120) / 10000.0
	offLon := float64(int(binary.BigEndian.Uint16(sum[2:4]))%241-120) / 10000.0
	return round6(lat + offLat), round6(lon + offLon)
}

// JitterCoord adds a GPS-like drift of at most 0.0001 degrees (about 11 m).
func JitterCoord(base float64, rng *rand.Rand) float64 {
	return round6(base + float64(rng.Intn(3)-1)/10000.0)
}

// JitterSeconds returns the 0-180 second hourly spread window.
func JitterSeconds(rng *rand.Rand) int {
	return rng.Intn(181)
}

func round6(v float64) float64 {
	return math.Round(v*1e6) / 1e6
}
