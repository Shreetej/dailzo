package repository

import (
	"context"
	"math"
	"testing"
)

func TestMapPoint(t *testing.T) {
	cases := []struct {
		lat, lng any
		ok       bool
	}{
		{24.7136, 46.6753, true},
		{"24.7136", " 46.6753 ", true},
		{nil, 46.6, false},
		{0.0, 0.0, false}, // the app's "no location yet"
		{91.0, 10.0, false},
		{10.0, -181.0, false},
		{"abc", "1", false},
	}
	for _, c := range cases {
		if _, _, ok := mapPoint(c.lat, c.lng); ok != c.ok {
			t.Errorf("mapPoint(%v, %v) ok = %v, want %v", c.lat, c.lng, ok, c.ok)
		}
	}
	// Kingdom Centre to Al Faisaliah Tower in Riyadh: about 2.6 km.
	if d := distanceKm(24.7114, 46.6744, 24.6904, 46.6853); math.Abs(d-2.6) > 0.15 {
		t.Errorf("distanceKm = %v, want about 2.6", d)
	}
}

// Checkout keeps the address's map pin; a request then shows the trip's pay,
// the outlet and drop pins and the distance between them. An order with no
// pin still shows its pay and no distance.
func TestDeliveryRequestPayAndDistance(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	store := NewStorefrontRepository(pool)
	repo := NewDeliveryRepository(pool)

	customer, rider := GetIdToRecord("DRUSR"), GetIdToRecord("DRUSR")
	rest, outlet, dish := GetIdToRecord("DRRST"), GetIdToRecord("DROUT"), GetIdToRecord("DRDSH")
	pinned, unpinned := GetIdToRecord("ORDR"), GetIdToRecord("ORDR")
	orders := []string{pinned, unpinned}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM cart_items WHERE user_id = $1`, customer)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1) OR user_id = $2`, orders, customer)
		_, _ = pool.Exec(bg, `DELETE FROM food_products WHERE id = $1`, dish)
		_, _ = pool.Exec(bg, `DELETE FROM vendor_outlets WHERE id = $1`, outlet)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{customer, rider})
	})
	for _, u := range []string{customer, rider} {
		exec(`INSERT INTO users (id, username) VALUES ($1, $1)`, u)
	}

	// Checkout stores the pin the app sends; a missing or 0,0 pin stores none.
	exec(`INSERT INTO food_products (id, name, type, price, kind, created_by) VALUES ($1, 'Pin test dish', 'veg', 10, 'food', $2)`, dish, customer)
	for _, pin := range []map[string]any{
		{"delivery_lat": "24.6904", "delivery_lng": 46.6853},
		{"delivery_lat": 0.0, "delivery_lng": 0.0},
	} {
		if _, err := store.AddCartItem(ctx, customer, "food", dish, "", 1, nil); err != nil {
			t.Fatalf("add to cart: %v", err)
		}
		meta := map[string]any{"cart_type": "food", "delivery_address": "Olaya St, Riyadh"}
		for k, v := range pin {
			meta[k] = v
		}
		order, err := store.Checkout(ctx, customer, meta)
		if err != nil {
			t.Fatalf("checkout: %v", err)
		}
		var lat, lng *float64
		if err := pool.QueryRow(ctx, `SELECT drop_lat, drop_lng FROM orders WHERE id = $1`, order["id"]).Scan(&lat, &lng); err != nil {
			t.Fatal(err)
		}
		if pin["delivery_lat"] == 0.0 {
			if lat != nil || lng != nil {
				t.Errorf("0,0 pin stored as %v,%v", *lat, *lng)
			}
		} else if lat == nil || lng == nil || *lat != 24.6904 || *lng != 46.6853 {
			t.Errorf("pin stored as %v,%v", lat, lng)
		}
	}

	// A ready order from a restaurant whose outlet has a pin.
	exec(`INSERT INTO restaurants (id, name, address) VALUES ($1, 'Pin Kitchen', 'Riyadh')`, rest)
	exec(`INSERT INTO vendor_outlets (id, restaurant_id, address) VALUES ($1, $2, '{"latitude":"24.7114","longitude":"46.6744"}')`, outlet, rest)
	exec(`INSERT INTO orders (id, status, total_amount, user_id, restaurant_id, restaurant_name, delivery_address, drop_lat, drop_lng)
	      VALUES ($1, 'ready', 50, $3, $4, 'Pin Kitchen', 'Olaya St', 24.6904, 46.6853),
	             ($2, 'ready', 50, $3, $4, 'Pin Kitchen', 'Old address', NULL, NULL)`, pinned, unpinned, customer, rest)

	tasks, err := repo.GetAvailableOrders(ctx, rider)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, task := range tasks {
		switch task.OrderID {
		case pinned:
			found++
			if task.Pay != deliveryFeePerTrip || task.PickupLat == nil || *task.PickupLat != 24.7114 ||
				task.DropoffLng == nil || *task.DropoffLng != 46.6853 || math.Abs(task.DistanceKm-2.6) > 0.15 {
				t.Errorf("pinned request = %+v", task)
			}
		case unpinned:
			found++
			if task.Pay != deliveryFeePerTrip || task.PickupLat == nil || task.DropoffLat != nil || task.DistanceKm != 0 {
				t.Errorf("unpinned request = %+v", task)
			}
		}
	}
	if found != 2 {
		t.Fatalf("found %d of the 2 requests", found)
	}

	// A rider in Jeddah isn't offered these Riyadh pickups; one in Riyadh is.
	offered := func(lat, lng float64) int {
		t.Helper()
		tasks, err := repo.GetAvailableOrdersNear(ctx, rider, &lat, &lng)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, task := range tasks {
			if task.OrderID == pinned || task.OrderID == unpinned {
				n++
			}
		}
		return n
	}
	if n := offered(21.5433, 39.1728); n != 0 {
		t.Errorf("rider in Jeddah offered %d Riyadh pickups", n)
	}
	if n := offered(24.7000, 46.6800); n != 2 {
		t.Errorf("rider in Riyadh offered %d of the 2 pickups", n)
	}
}
