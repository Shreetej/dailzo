package repository

import (
	"context"
	"testing"
)

// The order carries the store's pin, the customer's pin, and the rider's
// position only while the rider has the order and the position is recent.
func TestGetOrderMapPoints(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()

	customer, riderUser := GetIdToRecord("MPUSR"), GetIdToRecord("MPUSR")
	rest, outlet, rider := GetIdToRecord("MPREST"), GetIdToRecord("MPOUT"), GetIdToRecord("MPDP")
	store, storeOutlet := GetIdToRecord("MPGROC"), GetIdToRecord("MPOUT")
	food, grocery := GetIdToRecord("MPORD"), GetIdToRecord("MPORD")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		for _, q := range []struct {
			sql string
			arg any
		}{
			{`DELETE FROM orders WHERE id = ANY($1)`, []string{food, grocery}},
			{`DELETE FROM delivery_profiles WHERE id = $1`, rider},
			{`DELETE FROM vendor_outlets WHERE id = ANY($1)`, []string{outlet, storeOutlet}},
			{`DELETE FROM grocery_profiles WHERE id = $1`, store},
			{`DELETE FROM restaurants WHERE id = $1`, rest},
			{`DELETE FROM users WHERE id = ANY($1)`, []string{customer, riderUser}},
		} {
			if _, err := pool.Exec(bg, q.sql, q.arg); err != nil {
				t.Logf("cleanup: %v", err)
			}
		}
	})
	for _, u := range []string{customer, riderUser} {
		exec(`INSERT INTO users (id, username, fcm_token) VALUES ($1, $1, $1)`, u)
	}
	exec(`INSERT INTO restaurants (id, name, address, created_by, is_active) VALUES ($1, 'Map Kitchen', 'Riyadh', $2, true)`, rest, customer)
	exec(`INSERT INTO vendor_outlets (id, restaurant_id, address) VALUES ($1, $2, '{"latitude":"24.7114","longitude":"46.6744"}')`, outlet, rest)
	exec(`INSERT INTO grocery_profiles (id, user_id, store_name, owner_name, phone, is_active) VALUES ($1, $2, 'Map Mart', 'Owner', '5550030', true)`, store, customer)
	exec(`INSERT INTO vendor_outlets (id, restaurant_id, address) VALUES ($1, $2, '{"latitude":"24.6500","longitude":"46.7100"}')`, storeOutlet, store)
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, is_active, current_lat, current_lng, last_location_update)
		VALUES ($1, $2, 'Map Rider', '1', true, 24.70, 46.68, localtimestamp)`, rider, riderUser)
	exec(`INSERT INTO orders (id, user_id, restaurant_id, outlet_id, status, total_amount, delivery_person_id, drop_lat, drop_lng)
		VALUES ($1, $2, $3, $4, 'picked_up', 50, $5, 24.69, 46.69)`, food, customer, rest, outlet, riderUser)
	exec(`INSERT INTO orders (id, user_id, outlet_id, cart_type, status, total_amount) VALUES ($1, $2, $3, 'grocery', 'pending', 30)`,
		grocery, customer, store)

	get := func(id string) map[string]any {
		t.Helper()
		o, err := repo.GetOrder(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	same := func(o map[string]any, key string, want any) {
		t.Helper()
		if o[key] != want {
			t.Errorf("%s = %v (%T), want %v", key, o[key], o[key], want)
		}
	}

	o := get(food)
	same(o, "store_lat", 24.7114)
	same(o, "store_lng", 46.6744)
	same(o, "drop_lat", 24.69)
	same(o, "rider_lat", 24.70)
	same(o, "rider_lng", 46.68)

	// A grocery order finds its store through the store's outlet.
	g := get(grocery)
	same(g, "store_lat", 24.65)
	same(g, "rider_lat", nil)

	// An old position isn't shown as where the rider is.
	exec(`UPDATE delivery_profiles SET last_location_update = localtimestamp - interval '20 minutes' WHERE id = $1`, rider)
	same(get(food), "rider_lat", nil)

	// Nor is the rider's position once the order is delivered.
	exec(`UPDATE delivery_profiles SET last_location_update = localtimestamp WHERE id = $1`, rider)
	exec(`UPDATE orders SET status = 'delivered' WHERE id = $1`, food)
	same(get(food), "rider_lat", nil)
}
