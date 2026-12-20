package dataset

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
)

func TestFindNearestRegionFromRepoData(t *testing.T) {
	root := testRepoData(t)
	s := NewStore(root, nil, quietLogger())
	s.Online = false
	ctx := context.Background()
	cases := []struct {
		name, country string
		lat, lon      float64
		wantRef       string
	}{
		{"Osaka", "JP", 34.6937, 135.5023, "JP/Osaka"},
		{"Tokyo", "JP", 35.6812, 139.7671, "JP/Tokyo"},
		{"Seoul", "KR", 37.5665, 126.978, "KR/Seoul"},
		{"London via GB", "GB", 51.5074, -0.1278, "UK/London"},
		{"Coventry", "GB", 52.4068, -1.5197, "UK/Coventry"},
		{"Fremont", "US", 37.5485, -121.9886, "US/Fremont"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := s.FindNearestRegion(ctx, c.country, c.lat, c.lon)
			if err != nil {
				t.Fatal(err)
			}
			if r.Ref != c.wantRef {
				t.Fatalf("ref = %q, want %q", r.Ref, c.wantRef)
			}
			if r.HL == "" || r.GL == "" || r.KeywordFile == "" || r.Auto {
				t.Fatalf("unexpected region: %+v", r)
			}
		})
	}
}

func TestFindNearestRegionUnsupportedCountry(t *testing.T) {
	root := testRepoData(t)
	s := NewStore(root, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.Online = true
	s.RawBase = "http://127.0.0.1:1" // unused without a Doer; refresh fails and is logged
	_, err := s.FindNearestRegion(context.Background(), "PL", 52.23, 21.01)
	var notIn *CountryNotInLibraryError
	if !errors.As(err, &notIn) || notIn.Country != "PL" {
		t.Fatalf("err = %v, want CountryNotInLibraryError(PL)", err)
	}
	s.Online = false
	if _, err := s.FindNearestRegion(context.Background(), "PL", 52.23, 21.01); !errors.As(err, &notIn) {
		t.Fatalf("offline err = %v", err)
	}
}

func TestFindNearestRegionValidatesInput(t *testing.T) {
	s := NewStore(testRepoData(t), nil, quietLogger())
	s.Online = false
	if _, err := s.FindNearestRegion(context.Background(), "JP", 91, 0); err == nil {
		t.Fatal("lat > 90 should fail")
	}
	if _, err := s.FindNearestRegion(context.Background(), "J", 35, 139); err == nil {
		t.Fatal("short country code should fail")
	}
}

func TestHaversineSanity(t *testing.T) {
	// Tokyo to Osaka is roughly 400 km.
	d := haversineKM(35.6812, 139.7671, 34.6937, 135.5023)
	if d < 380 || d > 420 {
		t.Fatalf("distance = %v km", d)
	}
	if d := haversineKM(1, 2, 1, 2); d != 0 {
		t.Fatalf("same point distance = %v", d)
	}
}
