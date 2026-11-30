package repository

import (
	"context"
	"testing"
)

// Order status comes from the restaurant or store that sells the order (and
// the rider for delivery steps). PATCH /vendor/orders/:id/status and PATCH
// /orders/:id/status used to accept any signed-in account, so a customer
// could mark their own order confirmed or delivered.
func TestOrderStatusAllowed(t *testing.T) {
	cases := []struct {
		seller, rider bool
		userType      string
		status        string
		want          bool
	}{
		{true, false, "restaurant", "preparing", true},
		{true, false, "grocery", "cancelled", true},
		{false, true, "delivery_partner", "picked_up", true},
		{false, true, "delivery_partner", "delivered", true},
		{false, true, "delivery_partner", "ready", true},      // re-sent with "reached restaurant"
		{false, true, "delivery_partner", "preparing", false}, // only the seller confirms
		{false, true, "delivery_partner", "cancelled", false},
		{false, false, "admin", "delivered", true},
		{false, false, "customer", "preparing", false},
		{false, false, "customer", "delivered", false},
		{false, false, "restaurant", "preparing", false}, // another restaurant
	}
	for _, c := range cases {
		if got := OrderStatusAllowed(c.seller, c.rider, c.userType, c.status); got != c.want {
			t.Errorf("seller=%v rider=%v %s -> %s = %v, want %v", c.seller, c.rider, c.userType, c.status, got, c.want)
		}
	}
}

func TestOrderActor(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()

	var orderID, sellerID, customerID string
	if err := pool.QueryRow(ctx, `
		SELECT trim(o.id), trim(r.created_by), trim(o.user_id) FROM orders o
		JOIN restaurants r ON r.id = o.restaurant_id
		WHERE coalesce(r.created_by, '') <> '' LIMIT 1`).Scan(&orderID, &sellerID, &customerID); err != nil {
		t.Skipf("no restaurant order with an owner: %v", err)
	}
	found, seller, rider, err := repo.OrderActor(ctx, orderID, sellerID)
	if err != nil || !found || !seller || rider {
		t.Errorf("seller: found=%v seller=%v rider=%v err=%v", found, seller, rider, err)
	}
	found, seller, rider, err = repo.OrderActor(ctx, orderID, customerID)
	if err != nil || !found || seller || rider {
		t.Errorf("customer: found=%v seller=%v rider=%v err=%v", found, seller, rider, err)
	}
	if found, _, _, err = repo.OrderActor(ctx, "NO-SUCH-ORDER", sellerID); err != nil || found {
		t.Errorf("missing order: found=%v err=%v", found, err)
	}
}
