package payments

import (
	"testing"
	"time"
)

func TestReconWindow(t *testing.T) {
	riyadh, err := time.LoadLocation("Asia/Riyadh")
	if err != nil {
		t.Fatalf("load zone: %v", err)
	}
	ist, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatalf("load zone: %v", err)
	}
	// 02:00 on 6 Dec in Riyadh, given as an Indian clock reading (04:30).
	now := time.Date(2026, 12, 6, 4, 30, 0, 0, ist)

	cases := []struct {
		cadence    string
		start, end time.Time
	}{
		{"daily", time.Date(2026, 12, 5, 0, 0, 0, 0, riyadh), time.Date(2026, 12, 6, 0, 0, 0, 0, riyadh)},
		{"weekly", time.Date(2026, 11, 29, 0, 0, 0, 0, riyadh), time.Date(2026, 12, 6, 0, 0, 0, 0, riyadh)},
		{"monthly", time.Date(2026, 11, 6, 0, 0, 0, 0, riyadh), time.Date(2026, 12, 6, 0, 0, 0, 0, riyadh)},
		{"", time.Date(2026, 12, 5, 0, 0, 0, 0, riyadh), time.Date(2026, 12, 6, 0, 0, 0, 0, riyadh)},
	}
	for _, c := range cases {
		start, end := ReconWindow(now, c.cadence, riyadh)
		if !start.Equal(c.start) || !end.Equal(c.end) {
			t.Errorf("%q: got [%v, %v), want [%v, %v)", c.cadence, start, end, c.start, c.end)
		}
	}

	// Two runs on the same market day cover the same window, whatever the
	// hour: nothing is counted twice or skipped.
	a, _ := ReconWindow(time.Date(2026, 12, 6, 0, 1, 0, 0, riyadh), "daily", riyadh)
	b, _ := ReconWindow(time.Date(2026, 12, 6, 23, 59, 0, 0, riyadh), "daily", riyadh)
	if !a.Equal(b) {
		t.Errorf("same day, different windows: %v vs %v", a, b)
	}
}

func TestNextRunInMarketZone(t *testing.T) {
	riyadh, err := time.LoadLocation("Asia/Riyadh")
	if err != nil {
		t.Fatalf("load zone: %v", err)
	}
	// 23:00 on 5 Dec in Riyadh: the next 02:00 run is 6 Dec 02:00 Riyadh.
	from := time.Date(2026, 12, 5, 23, 0, 0, 0, riyadh)
	got := NextRun(from, "daily", 2)
	want := time.Date(2026, 12, 6, 2, 0, 0, 0, riyadh)
	if !got.Equal(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestReconLocation(t *testing.T) {
	if ReconLocation("Asia/Riyadh").String() != "Asia/Riyadh" {
		t.Error("named zone not used")
	}
	if ReconLocation("Not/AZone") == nil || ReconLocation("") == nil {
		t.Error("fallback zone missing")
	}
}
