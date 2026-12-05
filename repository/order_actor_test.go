package repository

import (
	"context"
	"errors"
	"testing"
)

// Order status comes from the restaurant or store that sells the order (and
// the rider for delivery steps). PATCH /vendor/orders/:id/status and PATCH
// /orders/:id/status used to accept any signed-in account, so a customer
// could mark their own order confirmed or delivered.
func TestCheckStatusChange(t *testing.T) {
	const (
		ok    = ""
		notMe = "not yours"
		order = "out of order"
	)
	cases := []struct {
		from, to      string
		seller, rider bool
		userType      string
		want          string
	}{
		// The store moves its order forward and can cancel until pickup.
		{"pending", "preparing", true, false, "restaurant", ok},
		{"pending", "confirmed", true, false, "restaurant", ok},
		{"preparing", "ready", true, false, "grocery", ok},
		{"ready", "picked_up", true, false, "restaurant", ok},
		{"ready", "cancelled", true, false, "restaurant", ok},
		{"ready", "preparing", true, false, "restaurant", order},
		{"picked_up", "cancelled", true, false, "restaurant", order},
		{"preparing", "delivered", true, false, "restaurant", notMe},
		{"pending", "picked_up", true, false, "restaurant", order},
		// The rider picks up, goes and delivers, never backwards.
		{"ready", "picked_up", false, true, "delivery_partner", ok},
		{"preparing", "picked_up", false, true, "delivery_partner", ok},
		{"pending", "picked_up", false, true, "delivery_partner", order},
		{"picked_up", "in_transit", false, true, "delivery_partner", ok},
		{"picked_up", "delivered", false, true, "delivery_partner", ok},
		{"in_transit", "delivered", false, true, "delivery_partner", ok},
		{"ready", "delivered", false, true, "delivery_partner", order},
		{"in_transit", "picked_up", false, true, "delivery_partner", order},
		{"preparing", "ready", false, true, "delivery_partner", notMe},
		{"ready", "cancelled", false, true, "delivery_partner", notMe},
		// Nothing moves once delivered or cancelled, admin included.
		{"delivered", "pending", true, false, "restaurant", order},
		{"delivered", "cancelled", false, false, "admin", order},
		{"cancelled", "preparing", false, false, "admin", order},
		{"pending", "delivered", false, false, "admin", ok},
		// Anyone else has no part in it.
		{"pending", "preparing", false, false, "customer", notMe},
		{"pending", "preparing", false, false, "restaurant", notMe},
	}
	for _, c := range cases {
		err := CheckStatusChange(c.from, c.to, c.seller, c.rider, c.userType)
		got := ok
		switch {
		case errors.Is(err, ErrStatusNotYours):
			got = notMe
		case errors.Is(err, ErrStatusOutOfOrder):
			got = order
		case err != nil:
			got = err.Error()
		}
		if got != c.want {
			t.Errorf("seller=%v rider=%v %s: %s -> %s = %q, want %q", c.seller, c.rider, c.userType, c.from, c.to, got, c.want)
		}
	}
	if !CodeMatches("4821", " 4821 ") || CodeMatches("4821", "4822") || CodeMatches("", "") {
		t.Error("CodeMatches")
	}
	const base = "https://firebasestorage.googleapis.com/v0/b/"
	for _, c := range []struct {
		url, order string
		want       bool
	}{
		{base + "dailzo.firebasestorage.app/o/delivery_pickups%2FOR1%2F1_a.jpg?alt=media&token=t", "OR1", true},
		{base + "dailzo.appspot.com/o/delivery_pickups%2FOR1%2F1_a.jpg", "OR1", true},
		{base + "dailzo.firebasestorage.app/o/delivery_pickups%2FOR2%2F1_a.jpg", "OR1", false}, // another order's
		{base + "dailzo.firebasestorage.app/o/delivery_pickups%2F1_a.jpg", "OR1", false},       // no order
		{base + "dailzo.firebasestorage.app/o/delivery_pickups%2FOR1%2F..%2FOR2%2Fa.jpg", "OR1", false},
		{base + "dailzo.firebasestorage.app/o/delivery_pickups%2FOR1%2F", "OR1", false},
		{base + "someone-else/o/delivery_pickups%2FOR1%2F1_a.jpg", "OR1", false},
		{"http://firebasestorage.googleapis.com/v0/b/dailzo.appspot.com/o/delivery_pickups%2FOR1%2Fa.jpg", "OR1", false},
		{"https://example.com/v0/b/dailzo.appspot.com/o/delivery_pickups%2FOR1%2Fa.jpg", "OR1", false},
		{base + "dailzo.appspot.com/o/delivery_pickups%2F%2Fa.jpg", "", false},
	} {
		if got := IsPickupPhotoFor(c.url, c.order); got != c.want {
			t.Errorf("IsPickupPhotoFor(%s, %s) = %v", c.url, c.order, got)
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
