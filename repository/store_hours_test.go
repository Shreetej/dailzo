package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dailzo/models"
)

func TestWithinHours(t *testing.T) {
	at := func(hm string) time.Time {
		v, err := time.Parse("15:04", hm)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		now, opens, closes string
		want               bool
	}{
		{"11:59", "12:00", "23:00", false},
		{"12:00", "12:00", "23:00", true},
		{"22:59", "12:00", "23:00", true},
		{"23:00", "12:00", "23:00", false},
		{"01:00", "18:00", "02:00", true}, // past midnight
		{"02:00", "18:00", "02:00", false},
		{"17:00", "18:00", "02:00", false},
		{"03:00", "", "", true}, // no hours set
		{"03:00", "9am", "9pm", true},
		{"03:00", "10:00", "10:00", true},
	}
	for _, c := range cases {
		if got := WithinHours(at(c.now), c.opens, c.closes); got != c.want {
			t.Errorf("%s in %s–%s = %v, want %v", c.now, c.opens, c.closes, got, c.want)
		}
	}
}

// A store switched off by its owner, or outside its hours, can't be ordered
// from; customers see it as closed, after the open ones, with when it opens.
func TestStoreClosed(t *testing.T) {
	pool := testDB(t)
	store := NewStorefrontRepository(pool)
	analytics := NewAnalyticsRepository(pool)
	ctx := context.Background()

	id := GetIdToRecord
	cook, grocer, customer := id("SHUSR"), id("SHUSR"), id("SHUSR")
	rest, mart := id("SHRST"), id("SHGRO")
	dish, milk := id("SHFP"), id("SHFP")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM cart_items WHERE user_id = $1`, customer)
		_, _ = pool.Exec(bg, `DELETE FROM food_products WHERE id = ANY($1)`, []string{dish, milk})
		_, _ = pool.Exec(bg, `DELETE FROM vendor_store_status WHERE user_id = ANY($1)`, []string{cook, grocer})
		_, _ = pool.Exec(bg, `DELETE FROM grocery_profiles WHERE id = $1`, mart)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{cook, grocer, customer})
		clockNow = time.Now
	})
	for _, u := range []string{cook, grocer, customer} {
		exec(`INSERT INTO users (id, username) VALUES ($1, $1)`, u)
	}
	exec(`INSERT INTO restaurants (id, name, address, created_by, is_active, opening_time, closing_time)
VALUES ($1, 'QA Hours Grill', 'Riyadh', $2, true, '12:00', '23:00')`, rest, cook)
	exec(`INSERT INTO grocery_profiles (id, user_id, store_name, owner_name, phone, is_active, working_hours)
VALUES ($1, $2, 'QA Night Mart', 'Owner', '5550099', true, '18:00-02:00')`, mart, grocer)
	exec(`INSERT INTO food_products (id, name, type, price, kind, created_by, restaurant_id) VALUES ($1, 'QA Burger', 'veg', 20, 'food', $2, $3)`,
		dish, cook, rest)
	exec(`INSERT INTO food_products (id, name, type, price, kind, created_by, outlet_id, stock_quantity) VALUES ($1, 'QA Milk', 'veg', 5, 'grocery', $2, $3, 20)`,
		milk, grocer, mart)

	loc := models.MarketLocation()
	clockNow = func() time.Time { return time.Date(2026, 12, 8, 10, 0, 0, 0, loc) }
	var closed *StoreClosedError
	_, err := store.AddCartItem(ctx, customer, "food", dish, "", 1, nil)
	if !errors.As(err, &closed) || closed.ClosedReason != "hours" || closed.OpensAt != "12:00" || closed.Store != "QA Hours Grill" {
		t.Fatalf("add before opening: %v", err)
	}
	list, err := store.GetRestaurants(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seenClosed := false
	for _, r := range list {
		if strings.TrimSpace(strVal(r["id"])) == rest {
			seenClosed = true
			if r["is_open"] != false || r["opens_at"] != "12:00" {
				t.Errorf("listed as %v opens %v", r["is_open"], r["opens_at"])
			}
		} else if seenClosed && r["is_open"] == true {
			t.Errorf("open %v listed after a closed store", r["name"])
		}
	}

	// Open at 13:00; past midnight for the night mart.
	clockNow = func() time.Time { return time.Date(2026, 12, 8, 13, 0, 0, 0, loc) }
	if _, err := store.AddCartItem(ctx, customer, "food", dish, "", 1, nil); err != nil {
		t.Fatalf("add while open: %v", err)
	}
	clockNow = func() time.Time { return time.Date(2026, 12, 9, 1, 0, 0, 0, loc) }
	if _, err := store.AddCartItem(ctx, customer, "grocery", milk, "", 1, nil); err != nil {
		t.Fatalf("add at 1 am to a store open till 2: %v", err)
	}
	products, err := store.GetProducts(ctx, "", mart, "", "")
	if err != nil || len(products) != 1 || products[0]["store_open"] != true {
		t.Errorf("night mart products: %v %v", products, err)
	}

	// The owner switches it off: the cart is refused at checkout.
	clockNow = func() time.Time { return time.Date(2026, 12, 8, 13, 0, 0, 0, loc) }
	exec(`DELETE FROM cart_items WHERE user_id = $1 AND product_id = $2`, customer, milk)
	if err := analytics.SetStoreStatus(ctx, cook, false); err != nil {
		t.Fatal(err)
	}
	_, err = store.Checkout(ctx, customer, map[string]any{"cart_type": "food", "delivery_address": "Test street"})
	if !errors.As(err, &closed) || closed.ClosedReason != "switched_off" || closed.OpensAt != "" {
		t.Fatalf("checkout while switched off: %v", err)
	}
	products, err = store.GetProducts(ctx, "", "", rest, "")
	if err != nil || len(products) != 1 || products[0]["store_open"] != false || products[0]["store_closed_reason"] != "switched_off" {
		t.Errorf("switched-off products: %v %v", products, err)
	}
}

// Hours set on the Outlets screen (per day) decide over the hours given when
// joining; a day left out is closed; hours past midnight carry into the next
// morning; stores with no outlet hours keep their own.
func TestStoreOpenByOutletWeek(t *testing.T) {
	loc := models.MarketLocation()
	tue := func(h, m int) time.Time { return time.Date(2026, 12, 8, h, m, 0, 0, loc) } // a Tuesday
	week := `[{"monday": {"open": "18:00", "close": "02:00"},
	           "tuesday": {"open": "09:00", "close": "17:00"},
	           "thursday": {"opening": "10:00", "closing": "24:00"}}]`
	cases := []struct {
		name   string
		now    time.Time
		raw    string
		on     bool
		want   bool
		reason string
		opens  string
	}{
		{"in today's hours", tue(10, 0), week, true, true, "", ""},
		{"before today's hours", tue(8, 0), week, true, false, "hours", "09:00"},
		{"Monday's night runs into Tuesday", tue(1, 30), week, true, true, "", ""},
		{"after Monday's night ends", tue(2, 0), week, true, false, "hours", "09:00"},
		{"after today's hours: Thursday next", tue(18, 0), week, true, false, "hours", "10:00"},
		{"closed Wednesday", time.Date(2026, 12, 9, 12, 0, 0, 0, loc), week, true, false, "hours", "10:00"},
		{"old keys, open till midnight", time.Date(2026, 12, 10, 23, 30, 0, 0, loc), week, true, true, "", ""},
		{"switched off", tue(10, 0), week, false, false, "switched_off", ""},
		{"any open outlet opens the store", tue(20, 0), `[{"tuesday": {"open": "09:00", "close": "17:00"}}, {"tuesday": {"open": "19:00", "close": "23:00"}}]`, true, true, "", ""},
		// No outlet hours: the joining hours (12:00–23:00) decide.
		{"no outlet hours", tue(10, 0), `[]`, true, false, "hours", "12:00"},
		{"unreadable outlet hours", tue(13, 0), `[{"tuesday": {"open": "9am", "close": "5pm"}}]`, true, true, "", ""},
	}
	for _, c := range cases {
		got := storeOpenFrom(c.now, c.on, "12:00", "23:00", []byte(c.raw))
		if got.Open != c.want || got.ClosedReason != c.reason || got.OpensAt != c.opens {
			t.Errorf("%s: got %+v, want open=%v reason=%q opens=%q", c.name, got, c.want, c.reason, c.opens)
		}
	}
}
