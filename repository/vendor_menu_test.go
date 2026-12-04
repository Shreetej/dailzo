package repository

import (
	"context"
	"strings"
	"testing"
)

// A partner who takes a dish off sale must still see it in their own menu
// (to put it back on sale); a list not scoped to a partner shows only what
// is on sale.
func TestPartnerMenuKeepsDishesOffSale(t *testing.T) {
	pool := testDB(t)
	repo := NewFoodProductRepository(pool)
	ctx := context.Background()

	// A throwaway partner account, removed with its dishes afterwards.
	owner := GetIdToRecord("PFTUSR")
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username) VALUES ($1, $1)`, owner); err != nil {
		t.Fatalf("seed partner: %v", err)
	}
	onSale, offSale := GetIdToRecord("PFTEST"), GetIdToRecord("PFTEST")
	for id, active := range map[string]bool{onSale: true, offSale: false} {
		if _, err := pool.Exec(ctx, `INSERT INTO food_products (id, name, type, price, kind, created_by, is_active) VALUES ($1, 'Test dish', 'veg', 10, 'food', $2, $3)`, id, owner, active); err != nil {
			t.Fatalf("seed dish: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM food_products WHERE id = ANY($1)`, []string{onSale, offSale})
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, owner)
	})

	has := func(owner string) map[string]bool {
		t.Helper()
		products, err := repo.GetProductsWithFilters(ctx, nil, nil, nil, nil, nil, owner)
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		got := map[string]bool{}
		for _, p := range products {
			got[strings.TrimSpace(p.ID)] = true
		}
		return got
	}

	mine := has(owner)
	if !mine[onSale] || !mine[offSale] {
		t.Fatalf("partner menu: on sale %v, off sale %v; want both", mine[onSale], mine[offSale])
	}
	if all := has(""); all[offSale] {
		t.Fatal("unscoped list shows a dish that is off sale")
	}
}
