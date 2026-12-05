package repository

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// seedRefundOrder gives user an order of 50.00 to ask a refund on.
func seedRefundOrder(t *testing.T, pool *pgxpool.Pool, user string) string {
	t.Helper()
	ctx := context.Background()
	order := GetIdToRecord("ORDTEST")
	if _, err := pool.Exec(ctx, `INSERT INTO orders (id, status, items, total_amount, user_id, created_on)
		VALUES ($1, 'delivered', '[]', 50, $2, localtimestamp)`, order, user); err != nil {
		t.Fatalf("seed order: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM refunds WHERE order_id = $1`, order); err != nil {
			t.Errorf("cleanup refunds: %v", err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM orders WHERE id = $1`, order); err != nil {
			t.Errorf("cleanup order: %v", err)
		}
	})
	return order
}

// A refund request keeps the order it was raised for, and the customer's
// refund list returns it so the app can say which order it belongs to.
func TestCreateRefund_KeepsOrderID(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()
	user := seedTestUser(t, pool)
	order := seedRefundOrder(t, pool, user)

	created, err := repo.CreateRefund(ctx, user, map[string]any{
		"order_id": order, "amount": 22.0, "reason": "Missing item",
	})
	if err != nil {
		t.Fatalf("CreateRefund: %v", err)
	}
	if created["status"] != "requested" || created["order_id"] != order {
		t.Fatalf("CreateRefund returned %v", created)
	}

	list, err := repo.GetRefunds(ctx, user)
	if err != nil {
		t.Fatalf("GetRefunds: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("GetRefunds returned %d rows, want 1", len(list))
	}
	if got := list[0]["order_id"]; got != order {
		t.Errorf("order_id = %v, want %s", got, order)
	}
	if got := list[0]["reason"]; got != "Missing item" {
		t.Errorf("reason = %v, want Missing item", got)
	}
}

// A refund is only for one of the customer's own orders, and never more
// than that order cost.
func TestCreateRefund_Refused(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()
	user := seedTestUser(t, pool)
	other := seedTestUser(t, pool)
	order := seedRefundOrder(t, pool, user)

	cases := []struct {
		name string
		user string
		body map[string]any
		want error
	}{
		{"no order", user, map[string]any{"amount": 5.0, "reason": "x"}, ErrNotYourOrder},
		{"someone else's order", other, map[string]any{"order_id": order, "amount": 5.0}, ErrNotYourOrder},
		{"more than the order", user, map[string]any{"order_id": order, "amount": 50.01}, ErrBadRefundAmount},
		{"nothing", user, map[string]any{"order_id": order, "amount": 0.0}, ErrBadRefundAmount},
		{"negative", user, map[string]any{"order_id": order, "amount": -3.0}, ErrBadRefundAmount},
		{"a payment of another order", user, map[string]any{"order_id": order, "amount": 5.0, "payment_id": "PAY-NOT-THIS-ORDER"}, ErrNotYourOrder},
	}
	for _, c := range cases {
		if _, err := repo.CreateRefund(ctx, c.user, c.body); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
	list, err := repo.GetRefunds(ctx, user)
	if err != nil {
		t.Fatalf("GetRefunds: %v", err)
	}
	if len(list) != 0 {
		t.Errorf("refused requests left %d refund rows", len(list))
	}
}
