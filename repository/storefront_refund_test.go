package repository

import (
	"context"
	"testing"
)

// A refund request keeps the order it was raised for, and the customer's
// refund list returns it so the app can say which order it belongs to.
func TestCreateRefund_KeepsOrderID(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()
	user := seedTestUser(t, pool)
	t.Cleanup(func() {
		pool.Exec(ctx, `DELETE FROM refunds WHERE user_id = $1`, user)
	})

	created, err := repo.CreateRefund(ctx, user, map[string]any{
		"order_id": "ORD-TEST-1", "amount": 22.0, "reason": "Missing item",
	})
	if err != nil {
		t.Fatalf("CreateRefund: %v", err)
	}
	if created["status"] != "requested" || created["order_id"] != "ORD-TEST-1" {
		t.Fatalf("CreateRefund returned %v", created)
	}

	list, err := repo.GetRefunds(ctx, user)
	if err != nil {
		t.Fatalf("GetRefunds: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("GetRefunds returned %d rows, want 1", len(list))
	}
	if got := list[0]["order_id"]; got != "ORD-TEST-1" {
		t.Errorf("order_id = %v, want ORD-TEST-1", got)
	}
	if got := list[0]["reason"]; got != "Missing item" {
		t.Errorf("reason = %v, want Missing item", got)
	}
}

// Without an order id the refund is still created (older app versions).
func TestCreateRefund_WithoutOrderID(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()
	user := seedTestUser(t, pool)
	t.Cleanup(func() {
		pool.Exec(ctx, `DELETE FROM refunds WHERE user_id = $1`, user)
	})
	if _, err := repo.CreateRefund(ctx, user, map[string]any{"amount": 5.0, "reason": "x"}); err != nil {
		t.Fatalf("CreateRefund: %v", err)
	}
	list, err := repo.GetRefunds(ctx, user)
	if err != nil || len(list) != 1 {
		t.Fatalf("GetRefunds = %v, %v", list, err)
	}
	if list[0]["order_id"] != nil {
		t.Errorf("order_id = %v, want nil", list[0]["order_id"])
	}
}
