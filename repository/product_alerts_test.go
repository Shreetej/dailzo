package repository

import (
	"context"
	"testing"
)

// Expiry alerts and auto-discount suggestions list only the signed-in
// seller's own products, with the fields the app reads, and never null.
func TestProductAlertsAreTheSellers(t *testing.T) {
	pool := testDB(t)
	repo := NewFoodProductRepository(pool)
	ctx := context.Background()

	grocer, cook, stranger := GetIdToRecord("PAUSR"), GetIdToRecord("PAUSR"), GetIdToRecord("PAUSR")
	store, rest := GetIdToRecord("PAGRO"), GetIdToRecord("PARST")
	// food_products.id is a fixed-width column: ids come back trimmed.
	soon, later, past, off, dish := GetIdToRecord("PAPRD"), GetIdToRecord("PAPRD"), GetIdToRecord("PAPRD"), GetIdToRecord("PAPRD"), GetIdToRecord("PAPRD")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM food_products WHERE id = ANY($1)`, []string{soon, later, past, off, dish})
		_, _ = pool.Exec(bg, `DELETE FROM grocery_profiles WHERE id = $1`, store)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{grocer, cook, stranger})
	})
	for _, u := range []string{grocer, cook, stranger} {
		exec(`INSERT INTO users (id, username) VALUES ($1, $1)`, u)
	}
	exec(`INSERT INTO grocery_profiles (id, user_id, store_name, owner_name, phone) VALUES ($1, $2, 'Alert Mart', 'Owner', '5550003')`, store, grocer)
	exec(`INSERT INTO restaurants (id, name, address, created_by) VALUES ($1, 'Alert Kitchen', 'Riyadh', $2)`, rest, cook)
	exec(`INSERT INTO food_products (id, name, type, price, kind, outlet_id, is_active, expiry_date, auto_discount_enabled, auto_discount_pct) VALUES
	  ($1, 'Milk', 'veg', 5, 'grocery', $5, true, CURRENT_DATE + 2, true, 20),
	  ($2, 'Rice', 'veg', 9, 'grocery', $5, true, CURRENT_DATE + 6, true, 10),
	  ($3, 'Old bread', 'veg', 2, 'grocery', $5, true, CURRENT_DATE - 1, true, 30),
	  ($4, 'Hidden jam', 'veg', 4, 'grocery', $5, false, CURRENT_DATE + 1, true, 15)`, soon, later, past, off, store)
	exec(`INSERT INTO food_products (id, name, type, price, kind, restaurant_id, is_active, expiry_date) VALUES
	  ($1, 'Kitchen stock', 'veg', 3, 'food', $2, true, CURRENT_DATE + 1)`, dish, rest)

	alerts, err := repo.GetExpiryAlerts(ctx, grocer)
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 2 || alerts[0].ProductID != soon || alerts[0].DaysLeft != 2 || alerts[0].Name != "Milk" ||
		alerts[1].ProductID != later || alerts[1].DaysLeft != 6 || alerts[0].ExpiryDate == "" {
		t.Errorf("grocer's expiry alerts: %+v", alerts)
	}
	discounts, err := repo.GetAutoDiscounts(ctx, grocer)
	if err != nil {
		t.Fatal(err)
	}
	if len(discounts) != 1 || discounts[0].ProductID != soon || discounts[0].SuggestedDiscount != 20 || discounts[0].DaysLeft != 2 {
		t.Errorf("grocer's auto discounts: %+v", discounts)
	}

	// The restaurant sees only its own dish; someone with no store sees an
	// empty list, not every seller's products.
	alerts, err = repo.GetExpiryAlerts(ctx, cook)
	if err != nil || len(alerts) != 1 || alerts[0].ProductID != dish {
		t.Errorf("restaurant's expiry alerts: %+v, %v", alerts, err)
	}
	for _, f := range []func() (int, bool){
		func() (int, bool) {
			a, err := repo.GetExpiryAlerts(ctx, stranger)
			return len(a), err == nil && a != nil
		},
		func() (int, bool) {
			a, err := repo.GetAutoDiscounts(ctx, stranger)
			return len(a), err == nil && a != nil
		},
	} {
		if n, ok := f(); n != 0 || !ok {
			t.Errorf("no store: %d items, ok=%v (want an empty, non-nil list)", n, ok)
		}
	}
}
