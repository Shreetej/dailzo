package repository

import (
	"context"
	"errors"
	"testing"
)

// An order with no delivery address is refused, including the blank string
// of spaces the customer app sent when no address was chosen.
func TestCheckout_RequiresDeliveryAddress(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()
	user := seedTestUser(t, pool)

	for _, addr := range []any{nil, "", "       ", " \t\n "} {
		meta := map[string]any{"cart_type": "mixed", "delivery_address": addr}
		if addr == nil {
			delete(meta, "delivery_address")
		}
		_, err := repo.Checkout(ctx, user, meta)
		if !errors.Is(err, ErrDeliveryAddressRequired) {
			t.Errorf("Checkout(address=%q) error = %v, want ErrDeliveryAddressRequired", addr, err)
		}
	}
}

// With an address the check passes and Checkout goes on to the cart
// (empty here, so it stops at "cart is empty").
func TestCheckout_WithAddressReachesCart(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()
	user := seedTestUser(t, pool)

	_, err := repo.Checkout(ctx, user, map[string]any{
		"cart_type": "mixed", "delivery_address": "12 King Fahd Rd, Riyadh",
	})
	if err == nil || err.Error() != "cart is empty" {
		t.Fatalf("Checkout error = %v, want cart is empty", err)
	}
}
