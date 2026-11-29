package repository

import "testing"

func TestPopularParams(t *testing.T) {
	cases := []struct {
		days, limit, wantDays, wantLimit int
	}{
		{30, 10, 30, 10},
		{0, 0, 30, 10},
		{-5, 100, 30, 10},
		{7, 5, 7, 5},
		{91, 31, 30, 10},
		{90, 30, 90, 30},
	}
	for _, c := range cases {
		d, l := PopularParams(c.days, c.limit)
		if d != c.wantDays || l != c.wantLimit {
			t.Errorf("PopularParams(%d, %d) = (%d, %d), want (%d, %d)",
				c.days, c.limit, d, l, c.wantDays, c.wantLimit)
		}
	}
}
