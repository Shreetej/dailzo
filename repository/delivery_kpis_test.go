package repository

import (
	"context"
	"testing"
)

// Accepted is the requests a rider took of those they took or skipped: a
// new rider reads 100%, and taking one that isn't delivered yet doesn't
// count against them.
func TestRiderAcceptedRate(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	repo := NewDeliveryAnalyticsRepository(pool)
	rider := GetIdToRecord("KPUSR")
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM rider_request_log WHERE rider_id = $1`, rider)
	})
	rate := func() float64 {
		t.Helper()
		k, err := repo.Kpis(ctx, rider)
		if err != nil {
			t.Fatal(err)
		}
		return k.AcceptanceRatePct
	}
	if r := rate(); r != 100 {
		t.Errorf("new rider: %v%%, want 100%%", r)
	}
	logs := []struct{ order, action string }{
		{"ORDKP1", "claimed"}, {"ORDKP2", "claimed"}, {"ORDKP3", "claimed"}, {"ORDKP4", "skipped"},
	}
	for _, l := range logs {
		if _, err := pool.Exec(ctx, `INSERT INTO rider_request_log (rider_id, order_id, action) VALUES ($1, $2, $3)`,
			rider, l.order, l.action); err != nil {
			t.Fatal(err)
		}
	}
	if r := rate(); r != 75 {
		t.Errorf("took 3, skipped 1: %v%%, want 75%%", r)
	}
}
