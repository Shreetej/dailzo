package repository

import (
	"context"
	"testing"
)

// Grocery cart lines need the pack size ("5 kg", "500 g"), not just the
// unit; the cart used to show only "kg".
func TestGetCart_IncludesPackWeight(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()

	var userID, productID string
	// A customer with an empty grocery cart, so the test touches only its own line.
	if err := pool.QueryRow(ctx, `
		SELECT trim(u.id) FROM users u WHERE u.user_type = 'customer'
		  AND NOT EXISTS (SELECT 1 FROM cart_items c WHERE c.user_id = u.id AND c.cart_type = 'grocery')
		LIMIT 1`).Scan(&userID); err != nil {
		t.Skipf("no customer with an empty grocery cart: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT trim(id) FROM food_products WHERE weight > 0 AND coalesce(unit, '') <> '' AND kind = 'grocery' LIMIT 1`).Scan(&productID); err != nil {
		t.Skipf("no grocery product with a weight: %v", err)
	}
	const cartType = "grocery"
	lineID, err := repo.AddCartItem(ctx, userID, cartType, productID, "", 1, nil)
	if err != nil {
		t.Fatalf("AddCartItem: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM cart_items WHERE id = $1`, lineID)
	})
	lines, err := repo.GetCart(ctx, userID, cartType)
	if err != nil || len(lines) != 1 {
		t.Fatalf("GetCart: %d lines, %v", len(lines), err)
	}
	if w, ok := lines[0]["weight"].(float64); !ok || w <= 0 {
		t.Fatalf("weight = %#v, want a positive number", lines[0]["weight"])
	}
}
