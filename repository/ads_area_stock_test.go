package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"dailzo/models"
)

// Grocery items stop at the stock the store has; a cancelled order puts its
// items back. An item at 0 used to be ordered all the same.
func TestGroceryStockRules(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()

	var userID, item string
	var stock int
	if err := pool.QueryRow(ctx, `
		SELECT trim(u.id) FROM users u WHERE u.user_type = 'customer'
		  AND NOT EXISTS (SELECT 1 FROM cart_items c WHERE c.user_id = u.id)
		LIMIT 1`).Scan(&userID); err != nil {
		t.Skipf("no customer with an empty cart: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT trim(p.id), p.stock_quantity FROM food_products p JOIN grocery_profiles g ON g.id = p.outlet_id
		WHERE p.kind = 'grocery' AND p.is_active AND g.is_active AND p.available_times IS NULL
		  AND NOT EXISTS (SELECT 1 FROM product_option_groups o WHERE trim(o.product_id) = trim(p.id))
		ORDER BY p.created_on LIMIT 1`).Scan(&item, &stock); err != nil {
		t.Skipf("need a grocery item: %v", err)
	}
	setStock := func(n int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `UPDATE food_products SET stock_quantity = $2 WHERE trim(id) = $1`, item, n); err != nil {
			t.Fatal(err)
		}
	}
	clockNow = func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, models.MarketLocation()) }
	t.Cleanup(func() {
		clockNow = time.Now
		bg := context.Background()
		if _, err := pool.Exec(bg, `DELETE FROM cart_items WHERE user_id = $1`, userID); err != nil {
			t.Logf("cleanup: %v", err)
		}
		if _, err := pool.Exec(bg, `UPDATE food_products SET stock_quantity = $2 WHERE trim(id) = $1`, item, stock); err != nil {
			t.Logf("cleanup: %v", err)
		}
	})

	setStock(2)
	line, err := repo.AddCartItem(ctx, userID, "grocery", item, "", 2, nil)
	if err != nil {
		t.Fatalf("two of two left: %v", err)
	}
	var gone *OutOfStockError
	if _, err := repo.AddCartItem(ctx, userID, "grocery", item, "", 1, nil); !errors.As(err, &gone) || gone.Left != 2 {
		t.Errorf("a third of two: %v", err)
	}
	if err := repo.SetCartItemQty(ctx, userID, line, 3); !errors.As(err, &gone) {
		t.Errorf("set to three of two: %v", err)
	}
	if err := repo.SetCartItemQty(ctx, userID, line, 1); err != nil {
		t.Errorf("set to one: %v", err)
	}
	setStock(0)
	if err := repo.SetCartItemQty(ctx, userID, line, 1); !errors.As(err, &gone) || gone.Left != 0 {
		t.Errorf("one when sold out: %v", err)
	}

	// Taking stock at checkout, and two customers after the last ones.
	setStock(2)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	cart := []map[string]any{{"product_id": item, "quantity": 1}, {"product_id": item, "quantity": 1}}
	if err := takeStock(ctx, tx, cart); err != nil {
		t.Fatalf("take two of two: %v", err)
	}
	if err := takeStock(ctx, tx, cart[:1]); !errors.As(err, &gone) || gone.Left != 0 {
		t.Errorf("take one more: %v", err)
	}
	// A dish isn't counted, whatever its stock says.
	var dish string
	if err := tx.QueryRow(ctx, `SELECT trim(id) FROM food_products WHERE kind = 'food' AND stock_quantity = 0 LIMIT 1`).Scan(&dish); err == nil {
		if err := takeStock(ctx, tx, []map[string]any{{"product_id": dish, "quantity": 5}}); err != nil {
			t.Errorf("dish with stock 0: %v", err)
		}
	}
}

// A cancelled order's grocery items go back on the shelf, except those the
// store said ran out.
func TestReturnStock(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	var orderID, item string
	var qty, before int
	if err := pool.QueryRow(ctx, `
		SELECT o.id, trim(i->>'product_id'), (i->>'quantity')::int, p.stock_quantity
		FROM orders o, jsonb_array_elements(o.items) i
		JOIN food_products p ON trim(p.id) = trim(i->>'product_id') AND p.kind = 'grocery'
		WHERE jsonb_typeof(o.items) = 'array' LIMIT 1`).Scan(&orderID, &item, &qty, &before); err != nil {
		t.Skipf("need an order with a grocery item: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM order_out_of_stock_items WHERE order_id = $1`, orderID); err != nil {
		t.Fatal(err)
	}
	if err := returnStock(ctx, tx, orderID); err != nil {
		t.Fatal(err)
	}
	var after int
	if err := tx.QueryRow(ctx, `SELECT stock_quantity FROM food_products WHERE trim(id) = $1`, item).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after < before+qty {
		t.Errorf("stock %d → %d, want at least +%d", before, after, qty)
	}
	// The store said it ran out: it stays out.
	if err := soldOut(ctx, tx, []string{item}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO order_out_of_stock_items (order_id, product_id) VALUES ($1, $2)`, orderID, item); err != nil {
		t.Fatal(err)
	}
	if err := returnStock(ctx, tx, orderID); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `SELECT stock_quantity FROM food_products WHERE trim(id) = $1`, item).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != 0 {
		t.Errorf("ran out, then cancelled: stock %d, want 0", after)
	}
}

func TestAdShowing(t *testing.T) {
	loc := models.MarketLocation()
	three := 3
	ad := models.AdCampaign{Status: "active", StartDate: "2026-12-10", DurationDays: 5, MaxClicks: &three,
		Slots: []string{"lunch", "dinner"}}
	ad.EndDate = adEndDate(ad.StartDate, ad.DurationDays)
	cases := []struct {
		name   string
		at     time.Time
		clicks int
		status string
		want   bool
	}{
		{"lunch", time.Date(2026, 12, 11, 13, 0, 0, 0, loc), 0, "active", true},
		{"morning", time.Date(2026, 12, 11, 9, 0, 0, 0, loc), 0, "active", false},
		{"dinner", time.Date(2026, 12, 11, 22, 59, 0, 0, loc), 0, "active", true},
		{"before start", time.Date(2026, 12, 9, 13, 0, 0, 0, loc), 0, "active", false},
		{"after end", time.Date(2026, 12, 15, 13, 0, 0, 0, loc), 0, "active", false},
		{"taps used", time.Date(2026, 12, 11, 13, 0, 0, 0, loc), 3, "active", false},
		{"paused", time.Date(2026, 12, 11, 13, 0, 0, 0, loc), 0, "paused", false},
	}
	for _, c := range cases {
		a := ad
		a.Clicks, a.Status = c.clicks, c.status
		if got := AdShowing(a, c.at); got != c.want {
			t.Errorf("%s: showing %v, want %v", c.name, got, c.want)
		}
	}
	if n := tapsFromText("Top of Food · ٣٠٠ نقرة"); n == nil || *n != 300 {
		t.Errorf("taps from Arabic name: %v", n)
	}
	if _, err := cleanSlots([]string{"brunch"}); !errors.Is(err, ErrBadSlot) {
		t.Errorf("unknown slot: %v", err)
	}
	if s, _ := cleanSlots([]string{"breakfast", "lunch", "snacks", "dinner", "lunch"}); len(s) != 0 {
		t.Errorf("every slot is all day: %v", s)
	}
}

// A tap is charged once per customer per day, never the store's own, and
// the ad ends when the taps bought are used.
func TestTapAd(t *testing.T) {
	pool := testDB(t)
	repo := NewMarketingRepository(pool)
	ctx := context.Background()

	var store, owner string
	if err := pool.QueryRow(ctx, `SELECT trim(id), created_by FROM restaurants
		WHERE is_active AND created_by IS NOT NULL LIMIT 1`).Scan(&store, &owner); err != nil {
		t.Skipf("need a restaurant with an owner: %v", err)
	}
	var customers []string
	rows, err := pool.Query(ctx, `SELECT trim(id) FROM users WHERE user_type = 'customer' ORDER BY created_on LIMIT 3`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		customers = append(customers, id)
	}
	rows.Close()
	if len(customers) < 3 {
		t.Skip("need three customers")
	}
	now := time.Date(2026, 12, 11, 13, 0, 0, 0, models.MarketLocation())
	two := 2
	ad, err := repo.CreateAdCampaign(ctx, models.AdCampaign{RestaurantID: &store, Kind: "custom", Name: "test ad",
		Cpc: 11.5, TargetCustomers: "All customers", Timeslot: "All day", StartDate: "2026-12-10",
		DurationDays: 30, MaxClicks: &two})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `DELETE FROM ad_campaigns WHERE id = $1`, ad.ID); err != nil {
			t.Logf("cleanup: %v", err)
		}
	})

	tap := func(user string) (bool, error) { return repo.TapAd(ctx, ad.ID, user, now) }
	if ok, err := tap(owner); err != nil || ok {
		t.Errorf("the store's own tap: %v %v", ok, err)
	}
	if ok, err := tap(customers[0]); err != nil || !ok {
		t.Errorf("first tap: %v %v", ok, err)
	}
	if ok, err := tap(customers[0]); err != nil || ok {
		t.Errorf("same customer again today: %v %v", ok, err)
	}
	if ok, err := tap(customers[1]); err != nil || !ok {
		t.Errorf("second customer: %v %v", ok, err)
	}
	if _, err := tap(customers[2]); !errors.Is(err, ErrAdNotShowing) {
		t.Errorf("after the taps bought: %v", err)
	}
	var clicks, spend int
	var status string
	if err := pool.QueryRow(ctx, `SELECT clicks, spend, status FROM ad_campaigns WHERE id = $1`, ad.ID).
		Scan(&clicks, &spend, &status); err != nil {
		t.Fatal(err)
	}
	if clicks != 2 || spend != 23 || status != "inactive" {
		t.Errorf("clicks %d spend %d status %s, want 2, 23, inactive", clicks, spend, status)
	}
}

func TestDeliveryReach(t *testing.T) {
	// Riyadh to Mumbai is about 2,800 km.
	if d := DistanceKm(24.7136, 46.6753, 19.0760, 72.8777); d < 2700 || d > 2900 {
		t.Errorf("Riyadh–Mumbai %.0f km", d)
	}
	lat, lng := 24.7136, 46.6753
	a := StoreArea{Name: "Mart", Lat: &lat, Lng: &lng, RadiusKm: 5}
	if _, ok := a.Reach(24.75, 46.70); !ok {
		t.Error("4.8 km with 5 km: should deliver")
	}
	if d, ok := a.Reach(24.80, 46.70); ok || d == nil {
		t.Errorf("10 km with 5 km: %v %v", d, ok)
	}
	if d, ok := (StoreArea{RadiusKm: 5}).Reach(19.07, 72.87); !ok || d != nil {
		t.Error("a store with no pin isn't refused")
	}
	if _, ok := (StoreArea{RadiusKm: 5, HideUnpinned: true}).Reach(19.07, 72.87); ok {
		t.Error("a store with no pin, where the country hides them, is refused")
	}

	pool := testDB(t)
	ctx := context.Background()
	areas := NewDeliveryAreaRepository(pool)
	all, err := areas.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var store StoreArea
	for _, s := range all.Stores {
		if s.HasPin() {
			store = s
			break
		}
	}
	if store.ID == "" {
		t.Skip("need a store with a map pin")
	}
	t.Cleanup(func() {
		if err := areas.SetStore(context.Background(), store.ID, store.OwnKm); err != nil {
			t.Logf("cleanup: %v", err)
		}
	})
	one := 1.0
	if err := areas.SetStore(ctx, store.ID, &one); err != nil {
		t.Fatal(err)
	}
	near, far := *store.Lat+0.005, *store.Lat+0.05 // ~0.6 km and ~5.6 km north
	if err := checkReach(ctx, pool, []string{store.ID, ""}, &near, store.Lng); err != nil {
		t.Errorf("0.6 km with 1 km: %v", err)
	}
	var out *OutOfAreaError
	if err := checkReach(ctx, pool, []string{store.ID}, &far, store.Lng); !errors.As(err, &out) || out.RadiusKm != 1 {
		t.Errorf("5.6 km with 1 km: %v", err)
	}
	if err := checkReach(ctx, pool, []string{store.ID}, nil, nil); err != nil {
		t.Errorf("no pin: %v", err)
	}
	huge := 500.0
	if err := areas.SetStore(ctx, store.ID, &huge); !errors.Is(err, ErrBadRadius) {
		t.Errorf("500 km: %v", err)
	}
	if err := areas.SetCountry(ctx, "XX", 5, false, ""); !errors.Is(err, ErrAreaNotFound) {
		t.Errorf("unknown country: %v", err)
	}
	if err := areas.SetStore(ctx, "NOPE", &one); !errors.Is(err, ErrAreaNotFound) {
		t.Errorf("unknown store: %v", err)
	}
}

// A grocery store's own delivery area (set in its profile) applies unless
// Trdin gave the store one; asking for a pin only goes to stores without.
func TestStoreOwnAreaAndPin(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	areas := NewDeliveryAreaRepository(pool)
	all, err := areas.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var withArea, pinned, unpinned *StoreArea
	for i := range all.Stores {
		s := &all.Stores[i]
		if s.StoreKm != nil && s.OwnKm == nil && withArea == nil {
			withArea = s
		}
		if s.HasPin() && pinned == nil {
			pinned = s
		}
		if !s.HasPin() && unpinned == nil {
			unpinned = s
		}
	}
	var setOwn int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM grocery_profiles
		WHERE is_active AND delivery_radius_km IS NULL AND service_area ~ '[1-9]'`).Scan(&setOwn); err != nil {
		t.Fatal(err)
	}
	if setOwn > 0 && withArea == nil {
		t.Fatalf("%d grocery stores set their own area, none came back with it", setOwn)
	}
	if withArea != nil && withArea.RadiusKm != *withArea.StoreKm {
		t.Errorf("%s: applies %.1f km, store set %.1f km", withArea.Name, withArea.RadiusKm, *withArea.StoreKm)
	}
	if pinned != nil {
		if err := areas.AskForPin(ctx, pinned.ID); !errors.Is(err, ErrStoreHasPin) {
			t.Errorf("ask a pinned store: %v", err)
		}
	}
	if err := areas.AskForPin(ctx, "NOPE"); !errors.Is(err, ErrAreaNotFound) {
		t.Errorf("ask an unknown store: %v", err)
	}
	_ = unpinned // asking one sends a real notification, so it isn't done here

	lat, lng := 24.7, 46.6
	if err := (BusinessChanges{Lat: &lat}).validate(); !errors.Is(err, ErrInvalidBusiness) {
		t.Errorf("latitude without longitude: %v", err)
	}
	bad := 120.0
	if err := (BusinessChanges{Lat: &bad, Lng: &lng}).validate(); !errors.Is(err, ErrInvalidBusiness) {
		t.Errorf("latitude 120: %v", err)
	}
	if err := (BusinessChanges{Lat: &lat, Lng: &lng}).validate(); err != nil {
		t.Errorf("a real pin: %v", err)
	}
}

// With a pin, only ads for stores that deliver there are kept; an ad whose
// store isn't open or doesn't exist is dropped.
func TestAdsReaching(t *testing.T) {
	pool := testDB(t)
	repo := NewMarketingRepository(pool)
	ctx := context.Background()
	areas, err := storeAreas(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	var store StoreArea
	for _, a := range areas {
		if a.HasPin() {
			store = a
			break
		}
	}
	if store.ID == "" {
		t.Skip("need a store with a map pin")
	}
	gone := "NO-SUCH-STORE"
	ads := []models.AdCampaign{{ID: "near", RestaurantID: &store.ID}, {ID: "gone", RestaurantID: &gone}, {ID: "none"}}

	got, err := repo.AdsReaching(ctx, ads, *store.Lat, *store.Lng)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "near" {
		t.Errorf("at the store's door: %+v, want only the store's ad", got)
	}
	// About 1,100 km north: past any delivery distance (at most 100 km).
	got, err = repo.AdsReaching(ctx, ads, *store.Lat+10, *store.Lng)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("far away: %+v, want none", got)
	}
}
