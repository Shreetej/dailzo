package repository

import (
	"context"
	"errors"
	"testing"
)

// A complaint without an order, and one a fleet asks Trdin to step in on,
// both wait on the support desk at once and say where they came from.
func TestDeskReachesEveryComplaint(t *testing.T) {
	pool := testDB(t)
	store := NewStorefrontRepository(pool)
	desk := NewSupportDeskRepository(pool)
	fleets := NewDeliveryVendorRepository(pool)
	ctx := context.Background()

	id := GetIdToRecord
	customer, cook, owner, riderUser, admin := id("DRUSR"), id("DRUSR"), id("DRUSR"), id("DRUSR"), id("DRUSR")
	users := []string{customer, cook, owner, riderUser, admin}
	rest, fleet, prof, order := id("DRRST"), id("DRFLT"), id("DRDP"), id("DRORD")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM complaints WHERE user_id = $1`, customer)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = $1`, order)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_profiles WHERE id = $1`, prof)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_vendor_profiles WHERE id = $1`, fleet)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username) VALUES ($1, $1)`, u)
	}
	exec(`UPDATE users SET user_type = 'admin' WHERE id = $1`, admin)
	exec(`INSERT INTO restaurants (id, name, address, created_by) VALUES ($1, 'QA Desk Grill', 'Riyadh', $2)`, rest, cook)
	exec(`INSERT INTO delivery_vendor_profiles (id, user_id, company_name, phone, invite_code) VALUES ($1, $2, 'QA Desk Fleet', '5550401', $3)`,
		fleet, owner, "DR-"+fleet[len(fleet)-6:])
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, vendor_id, is_active) VALUES ($1, $2, 'QA Rider', '1', $3, true)`,
		prof, riderUser, fleet)
	exec(`INSERT INTO orders (id, user_id, restaurant_id, restaurant_name, status, total_amount, order_date, delivery_person_id)
VALUES ($1, $2, $3, 'QA Desk Grill', 'delivered', 50, localtimestamp, $4)`, order, customer, rest, riderUser)

	noOrder, err := store.CreateComplaint(ctx, customer, map[string]any{"complaint_type": "payment_issue", "description": "Charged twice"})
	if err != nil {
		t.Fatal(err)
	}
	rude, err := store.CreateComplaint(ctx, customer, map[string]any{"order_id": order, "complaint_type": "rude_behavior",
		"description": "The rider was rude"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fleets.EscalateComplaint(ctx, owner, rude["id"].(string), "Please step in"); err != nil {
		t.Fatal(err)
	}
	waiting, err := desk.Cases(ctx, DeskWaiting, "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ComplaintCase{}
	for _, c := range waiting {
		got[c.ID] = c
	}
	if c, ok := got[noOrder["id"].(string)]; !ok || c.EscalatedBy != "customer" || c.OrderID != "" || c.Stage != StageWithTrdin {
		t.Errorf("no-order complaint: %+v (waiting: %v)", c, ok)
	}
	if c, ok := got[rude["id"].(string)]; !ok || c.EscalatedBy != "fleet" || c.EscalatedAt == nil || c.RiderName != "QA Rider" {
		t.Errorf("fleet escalation: %+v (waiting: %v)", c, ok)
	}

	// A complaint without an order can be settled, without a refund.
	noID := noOrder["id"].(string)
	if err := desk.Decide(ctx, admin, noID, Decision{Culprit: "trdin", Refund: 10}); !errors.Is(err, ErrBadRefund) {
		t.Errorf("refund without an order: %v", err)
	}
	if err := desk.Decide(ctx, admin, noID, Decision{Culprit: "trdin", Note: "Fee charged once; explained"}); err != nil {
		t.Errorf("settle without an order: %v", err)
	}
}
