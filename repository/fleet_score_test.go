package repository

import (
	"context"
	"testing"
)

// Riders are ranked on trips, on time, requests taken, hours online, rating
// and their-fault complaints; a rider with no trip isn't ranked. Going online
// and skipping a request are recorded for it.
func TestFleetScores(t *testing.T) {
	pool := testDB(t)
	repo := NewFleetScoreRepository(pool)
	cases := NewComplaintCaseRepository(pool)
	ctx := context.Background()

	owner, fast, slow, idle, customer := GetIdToRecord("FSUSR"), GetIdToRecord("FSUSR"), GetIdToRecord("FSUSR"), GetIdToRecord("FSUSR"), GetIdToRecord("FSUSR")
	fleet := GetIdToRecord("FSFLT")
	pFast, pSlow, pIdle := GetIdToRecord("FSDP"), GetIdToRecord("FSDP"), GetIdToRecord("FSDP")
	o1, o2, o3, o4 := GetIdToRecord("ORFS"), GetIdToRecord("ORFS"), GetIdToRecord("ORFS"), GetIdToRecord("ORFS")
	cmp := GetIdToRecord("CMPFS")
	users := []string{owner, fast, slow, idle, customer}
	orders := []string{o1, o2, o3, o4}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM complaints WHERE id = $1`, cmp)
		_, _ = pool.Exec(bg, `DELETE FROM rider_request_log WHERE rider_id = ANY($1)`, users)
		_, _ = pool.Exec(bg, `DELETE FROM rider_online_sessions WHERE rider_id = ANY($1)`, users)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_profiles WHERE id = ANY($1)`, []string{pFast, pSlow, pIdle})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_vendor_profiles WHERE id = $1`, fleet)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username) VALUES ($1, $1)`, u)
	}
	exec(`INSERT INTO delivery_vendor_profiles (id, user_id, company_name, phone, invite_code) VALUES ($1, $2, 'Score Fleet', '1', 'FS-TEST')`, fleet, owner)
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, vendor_id) VALUES
	      ($1, $4, 'Fast Rider', '1', $7), ($2, $5, 'Slow Rider', '2', $7), ($3, $6, 'Idle Rider', '3', $7)`,
		pFast, pSlow, pIdle, fast, slow, idle, fleet)
	// Fast: 3 trips this week, all on time. Slow: 1 trip, 20 minutes late.
	exec(`INSERT INTO orders (id, status, delivery_person_id, total_amount, user_id, estimated_delivery_time, actual_delivery_time) VALUES
	      ($1, 'delivered', $5, 0, $7, localtimestamp - interval '30 min', localtimestamp - interval '40 min'),
	      ($2, 'delivered', $5, 0, $7, localtimestamp - interval '20 min', localtimestamp - interval '25 min'),
	      ($3, 'delivered', $5, 0, $7, localtimestamp - interval '10 min', localtimestamp - interval '15 min'),
	      ($4, 'delivered', $6, 0, $7, localtimestamp - interval '40 min', localtimestamp - interval '20 min')`,
		o1, o2, o3, o4, fast, slow, customer)
	exec(`INSERT INTO complaints (id, order_id, user_id, complaint_type, description, status, culprit)
	      VALUES ($1, $2, $3, 'delivery_delay', 'Late', 'open', 'rider')`, cmp, o4, customer)

	// Going online, then offline, records a stretch; a skip lowers "accepted".
	dr := NewDeliveryRepository(pool)
	da := NewDeliveryAnalyticsRepository(pool)
	if err := da.SetOnline(ctx, slow, true); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE rider_online_sessions SET started_on = localtimestamp - interval '2 hours' WHERE rider_id = $1`, slow)
	if err := da.SetOnline(ctx, slow, false); err != nil {
		t.Fatal(err)
	}
	if err := dr.LogRequest(ctx, slow, o4, "claimed"); err != nil {
		t.Fatal(err)
	}
	if err := dr.LogRequest(ctx, slow, o1, "skipped"); err != nil {
		t.Fatal(err)
	}

	list, err := repo.FleetScores(ctx, owner, "week")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("riders = %d, want 3", len(list))
	}
	f, s, i := list[0], list[1], list[2]
	if f.Name != "Fast Rider" || f.Rank != 1 || f.Trips != 3 || f.OnTimePct == nil || *f.OnTimePct != 100 || f.Score == nil {
		t.Errorf("fast = %+v", f)
	}
	if s.Name != "Slow Rider" || s.Rank != 2 || s.Trips != 1 || s.OnTimePct == nil || *s.OnTimePct != 0 ||
		s.AcceptedPct != 50 || s.HoursOnline != 2 || s.Complaints != 1 || s.Score == nil || *s.Score >= *f.Score {
		t.Errorf("slow = %+v", s)
	}
	if i.Name != "Idle Rider" || i.Rank != 0 || i.Score != nil || i.AcceptedPct != 100 {
		t.Errorf("idle = %+v", i)
	}
	if f.EarningsWeek != 3*deliveryFeePerTrip {
		t.Errorf("fast earnings this week = %v", f.EarningsWeek)
	}

	card, err := repo.RiderScorecard(ctx, owner, pSlow, "week")
	if err != nil || card.Name != "Slow Rider" {
		t.Errorf("scorecard = %+v, %v", card, err)
	}
	if _, err := repo.RiderScorecard(ctx, GetIdToRecord("NOPE"), pSlow, "week"); err == nil {
		t.Error("another fleet read this rider's scorecard")
	}

	// The fleet sees the complaint on its rider's delivery, with the times.
	fc, err := cases.FleetCases(ctx, owner, "")
	if err != nil || len(fc) != 1 || fc[0].ID != cmp || fc[0].RiderName != "Slow Rider" || fc[0].PromisedAt == nil || fc[0].DeliveredAt == nil {
		t.Errorf("fleet cases = %+v, %v", fc, err)
	}
}
