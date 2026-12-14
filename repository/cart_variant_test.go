package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"dailzo/models"
)

// A size or pack is only taken for its own product, and only while it is
// offered: a cheap variant of another product used to set the price.
func TestAddCartItemVariantMustBeTheProducts(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()

	var userID, dish, otherDish string
	if err := pool.QueryRow(ctx, `
		SELECT trim(u.id) FROM users u WHERE u.user_type = 'customer'
		  AND NOT EXISTS (SELECT 1 FROM cart_items c WHERE c.user_id = u.id AND c.cart_type = 'food')
		LIMIT 1`).Scan(&userID); err != nil {
		t.Skipf("no customer with an empty food cart: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT trim(a.id), trim(b.id) FROM food_products a
		JOIN food_products b ON b.restaurant_id = a.restaurant_id AND b.id <> a.id
		WHERE a.kind = 'food' AND btrim(coalesce(a.restaurant_id, '')) <> '' AND NOT EXISTS (SELECT 1 FROM product_option_groups g WHERE trim(g.product_id) = trim(a.id) AND g.is_required AND g.is_active AND g.removed_at IS NULL) LIMIT 1`).Scan(&dish, &otherDish); err != nil {
		t.Skipf("need two dishes from one restaurant: %v", err)
	}
	own, cheap, off := GetIdToRecord("VAR"), GetIdToRecord("VAR"), GetIdToRecord("VAR")
	if _, err := pool.Exec(ctx, `INSERT INTO product_variants (id, product_id, variant_name, price, is_active) VALUES
		($1, $4, 'Large', 30, true), ($2, $5, 'Tiny', 2, true), ($3, $4, 'Old size', 1, false)`,
		own, cheap, off, dish, otherDish); err != nil {
		t.Fatal(err)
	}
	clockNow = func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, models.MarketLocation()) }
	t.Cleanup(func() {
		clockNow = time.Now
		bg := context.Background()
		if _, err := pool.Exec(bg, `DELETE FROM cart_items WHERE user_id = $1 AND cart_type = 'food'`, userID); err != nil {
			t.Logf("cleanup: %v", err)
		}
		if _, err := pool.Exec(bg, `DELETE FROM product_variants WHERE id = ANY($1)`, []string{own, cheap, off}); err != nil {
			t.Logf("cleanup: %v", err)
		}
	})

	if _, err := repo.AddCartItem(ctx, userID, "food", dish, cheap, 1, nil); !errors.Is(err, ErrBadVariant) {
		t.Errorf("another product's variant: %v", err)
	}
	if _, err := repo.AddCartItem(ctx, userID, "food", dish, off, 1, nil); !errors.Is(err, ErrBadVariant) {
		t.Errorf("a variant no longer offered: %v", err)
	}
	if _, err := repo.AddCartItem(ctx, userID, "food", dish, own, 1, nil); err != nil {
		t.Fatalf("the product's own variant: %v", err)
	}
	// A line already in a cart with someone else's variant isn't priced by it.
	if _, err := pool.Exec(ctx, `INSERT INTO cart_items (id, user_id, cart_type, product_id, variant_id, quantity, selected_option_ids, added_on, last_updated_on)
		VALUES ($1, $2, 'food', $3, $4, 1, '[]', now(), now())`, GetIdToRecord("CART"), userID, dish, cheap); err != nil {
		t.Fatal(err)
	}
	lines, err := repo.GetCart(ctx, userID, "food")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if v, _ := l["variant_price"].(float64); v == 2 {
			t.Errorf("priced by another product's variant: %v", l)
		}
	}

	// Adding more than 99 of one line stops at 99.
	for i := 0; i < 3; i++ {
		if _, err := repo.AddCartItem(ctx, userID, "food", dish, own, 50, nil); err != nil {
			t.Fatal(err)
		}
	}
	var qty int
	if err := pool.QueryRow(ctx, `SELECT quantity FROM cart_items WHERE user_id = $1 AND variant_id = $2`, userID, own).Scan(&qty); err != nil {
		t.Fatal(err)
	}
	if qty != 99 {
		t.Errorf("quantity = %d, want 99", qty)
	}
}

// While the customer decides about items that ran out, the order can't be
// made ready or handed over: their answer could still cancel it.
func TestWaitingForCustomerBlocksLaterSteps(t *testing.T) {
	s := OrderSteps{WaitingForCustomer: true}
	for _, st := range []string{"ready", "picked_up", "out_for_delivery", "delivered"} {
		if !s.WaitBlocks(st) {
			t.Errorf("%s allowed while waiting", st)
		}
	}
	for _, st := range []string{"preparing", "cancelled"} {
		if s.WaitBlocks(st) {
			t.Errorf("%s blocked while waiting", st)
		}
	}
	if (OrderSteps{}).WaitBlocks("ready") {
		t.Error("ready blocked with nothing asked")
	}
}
