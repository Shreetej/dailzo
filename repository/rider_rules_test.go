package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// Riders take orders only while online, at most MaxRiderOrders, on a booked
// shift when their fleet needs one, and can't go offline holding an order;
// they can ask their fleet to hand orders over.
func TestRiderRules(t *testing.T) {
	pool := testDB(t)
	delivery := NewDeliveryRepository(pool)
	online := NewDeliveryAnalyticsRepository(pool)
	ctx := context.Background()
	pushes := capturePushes(t)

	id := GetIdToRecord
	customer, cook, owner, rider, loner := id("RRUSR"), id("RRUSR"), id("RRUSR"), id("RRUSR"), id("RRUSR")
	users := []string{customer, cook, owner, rider, loner}
	rest, fleet, prof, loneProf, shift := id("RRRST"), id("RRFLT"), id("RRDP"), id("RRDP"), id("RRSH")
	var orders []string
	for i := 0; i < 5; i++ {
		orders = append(orders, id("RRORD"))
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM rider_request_log WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_trace_events WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_shift_bookings WHERE shift_id = $1`, shift)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_shifts WHERE id = $1`, shift)
		_, _ = pool.Exec(bg, `DELETE FROM rider_online_sessions WHERE rider_id = ANY($1)`, []string{rider, loner})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_profiles WHERE id = ANY($1)`, []string{prof, loneProf})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_vendor_profiles WHERE id = $1`, fleet)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username, fcm_token) VALUES ($1, $1, $1)`, u)
	}
	exec(`INSERT INTO restaurants (id, name, address, created_by) VALUES ($1, 'QA Rider Grill', 'Riyadh', $2)`, rest, cook)
	exec(`INSERT INTO delivery_vendor_profiles (id, user_id, company_name, phone, invite_code) VALUES ($1, $2, 'QA Rules Fleet', '5550201', $3)`,
		fleet, owner, "RR-"+fleet[len(fleet)-6:])
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, vendor_id, is_active, is_online) VALUES
  ($1, $2, 'QA Rider', '1', $5, true, false), ($3, $4, 'Lone Rider', '2', NULL, true, false)`, prof, rider, loneProf, loner, fleet)
	for _, o := range orders {
		exec(`INSERT INTO orders (id, user_id, restaurant_id, status, total_amount, order_date, accepted_at)
VALUES ($1, $2, $3, 'ready', 50, localtimestamp, localtimestamp)`, o, customer, rest)
	}
	claim := func(o string) error {
		t.Helper()
		ok, err := delivery.ClaimOrder(ctx, o, rider)
		if err == nil && !ok {
			t.Fatalf("claim %s: taken", o)
		}
		return err
	}

	if err := claim(orders[0]); !errors.Is(err, ErrRiderOffline) {
		t.Errorf("offline claim: %v", err)
	}
	if err := online.SetOnline(ctx, rider, true); err != nil {
		t.Fatal(err)
	}
	if err := claim(orders[0]); err != nil {
		t.Fatal(err)
	}
	if err := claim(orders[1]); err != nil {
		t.Fatal(err)
	}
	if err := claim(orders[2]); !errors.Is(err, ErrRiderFull) {
		t.Errorf("third order: %v", err)
	}
	l, err := delivery.Limits(ctx, rider)
	if err != nil || l.Carrying != 2 || l.CanTake || !l.Online {
		t.Errorf("limits while full: %+v %v", l, err)
	}
	// Both carried orders are listed; the one-at-a-time view gets one of them.
	// The rider reached the first store: that order says so, the other not.
	if _, err := delivery.RecordStoreArrival(ctx, rider, orders[0], nil, nil); err != nil {
		t.Fatalf("arrive: %v", err)
	}
	tasks, err := delivery.GetActiveTasks(ctx, rider)
	if err != nil || len(tasks) != 2 {
		t.Fatalf("active tasks: %+v %v", tasks, err)
	}
	for _, task := range tasks {
		if (task.ArrivedAt != nil) != (task.OrderID == orders[0]) {
			t.Errorf("order %s arrived_at = %v", task.OrderID, task.ArrivedAt)
		}
	}
	carried := map[string]bool{tasks[0].OrderID: true, tasks[1].OrderID: true}
	if !carried[orders[0]] || !carried[orders[1]] || tasks[0].DeliveryPersonID != prof {
		t.Errorf("active tasks: %+v", tasks)
	}
	if one, err := delivery.GetActiveTask(ctx, rider); err != nil || one == nil || one.OrderID != tasks[0].OrderID {
		t.Errorf("active task: %+v %v", one, err)
	}
	if none, err := delivery.GetActiveTasks(ctx, loner); err != nil || len(none) != 0 {
		t.Errorf("rider with nothing: %+v %v", none, err)
	}
	if err := online.SetOnline(ctx, rider, false); !errors.Is(err, ErrHoldingOrders) {
		t.Errorf("offline while holding: %v", err)
	}

	// Asking the fleet to hand over.
	if n, err := delivery.AskHandover(ctx, rider); err != nil || n != 2 {
		t.Errorf("ask hand over: %d %v", n, err)
	}
	if got := pushes.to(owner); len(got) != 1 || !strings.Contains(got[0], "QA Rider asks you to hand 2 order(s)") {
		t.Errorf("fleet told: %v", got)
	}
	if _, err := delivery.AskHandover(ctx, loner); !errors.Is(err, ErrNothingToHand) {
		t.Errorf("nothing to hand: %v", err)
	}

	// Shifts: a fleet Trdin puts on shifts needs a booked shift running now.
	exec(`UPDATE orders SET status = 'delivered' WHERE id = $1`, orders[0])
	exec(`UPDATE delivery_vendor_profiles SET require_shift = true WHERE id = $1`, fleet)
	if err := claim(orders[2]); !errors.Is(err, ErrNotOnShift) {
		t.Errorf("no shift: %v", err)
	}
	exec(`INSERT INTO delivery_shifts (id, name, start_time, end_time, fleet_id, is_active)
VALUES ($1, 'QA now', (localtimestamp - interval '1 hour')::time, (localtimestamp + interval '1 hour')::time, $2, true)`, shift, fleet)
	exec(`INSERT INTO delivery_shift_bookings (id, shift_id, delivery_person_id, date, status, fleet_id)
VALUES ($1, $2, $3, (localtimestamp - interval '1 hour')::date, 'booked', $4)`, id("RRBK"), shift, prof, fleet)
	if err := claim(orders[2]); err != nil {
		t.Errorf("on shift: %v", err)
	}

	// Done with everything: going offline is fine.
	exec(`UPDATE orders SET status = 'delivered' WHERE id = ANY($1)`, orders[:3])
	if err := online.SetOnline(ctx, rider, false); err != nil {
		t.Errorf("offline when done: %v", err)
	}
}
