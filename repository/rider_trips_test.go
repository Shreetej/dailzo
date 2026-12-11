package repository

import (
	"context"
	"testing"
)

// A skipped request stops showing for that rider (not for others); a rider's
// trips list the one still on the way first, then delivered and cancelled
// orders, with the per-trip fee only on delivered ones.
func TestRiderSkipAndTrips(t *testing.T) {
	pool := testDB(t)
	repo := NewDeliveryRepository(pool)
	ctx := context.Background()

	rider, other, customer := GetIdToRecord("RTUSR"), GetIdToRecord("RTUSR"), GetIdToRecord("RTUSR")
	ready, late, early, gone := GetIdToRecord("ORRT"), GetIdToRecord("ORRT"), GetIdToRecord("ORRT"), GetIdToRecord("ORRT")
	carrying := GetIdToRecord("ORRT")
	users := []string{rider, other, customer}
	orders := []string{ready, late, early, gone, carrying}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM rider_request_log WHERE rider_id = ANY($1)`, users)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username) VALUES ($1, $1)`, u)
	}
	exec(`INSERT INTO orders (id, status, total_amount, user_id, restaurant_name, delivery_address, tip, delivery_person_id,
	        estimated_delivery_time, actual_delivery_time) VALUES
	      ($1, 'ready', 50, $6, 'Shop', 'Home', 0, NULL, NULL, NULL),
	      ($2, 'delivered', 80, $6, 'Shop', 'Home', 5, $5, localtimestamp - interval '2 hour', localtimestamp - interval '100 min'),
	      ($3, 'delivered', 60, $6, 'Shop', 'Home', 0, $5, localtimestamp - interval '1 hour', localtimestamp - interval '70 min'),
	      ($4, 'cancelled', 40, $6, 'Shop', 'Home', 3, $5, NULL, NULL),
	      ($7, 'picked_up', 70, $6, 'Shop', 'Home', 2, $5, localtimestamp + interval '20 min', NULL)`,
		ready, late, early, gone, rider, customer, carrying)

	has := func(who string) bool {
		tasks, err := repo.GetAvailableOrders(ctx, who)
		if err != nil {
			t.Fatal(err)
		}
		for _, task := range tasks {
			if task.OrderID == ready {
				return true
			}
		}
		return false
	}
	if !has(rider) {
		t.Fatal("ready order not offered")
	}
	if err := repo.LogRequest(ctx, rider, ready, "skipped"); err != nil {
		t.Fatal(err)
	}
	if has(rider) {
		t.Error("skipped order still offered to the rider who skipped it")
	}
	if !has(other) {
		t.Error("skipped order hidden from another rider")
	}

	trips, err := repo.RiderTrips(ctx, rider, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(trips) != 4 {
		t.Fatalf("trips = %d, want 4", len(trips))
	}
	if trips[0].OrderID != carrying || trips[0].Earning != 0 || trips[0].Tip != 2 {
		t.Errorf("first trip = %+v, want the one on the way, not yet earned", trips[0])
	}
	byID := map[string]RiderTrip{}
	for _, tr := range trips {
		byID[tr.OrderID] = tr
	}
	if tr := byID[late]; tr.OnTime == nil || *tr.OnTime || tr.Earning != deliveryFeePerTrip || tr.Tip != 5 {
		t.Errorf("late trip = %+v", tr)
	}
	if tr := byID[early]; tr.OnTime == nil || !*tr.OnTime {
		t.Errorf("on-time trip = %+v", tr)
	}
	if tr := byID[gone]; tr.Earning != 0 || tr.Tip != 0 || tr.OnTime != nil {
		t.Errorf("cancelled trip = %+v", tr)
	}
}
