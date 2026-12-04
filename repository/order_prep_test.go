package repository

import (
	"context"
	"testing"
	"time"
)

// Accepting an order keeps the preparation time the kitchen picked and when
// it accepted; both come back on the vendor's order list. The time used to
// be asked for and thrown away.
func TestAcceptOrderKeepsThePromise(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()

	orderID := GetIdToRecord("TESTORD")
	if _, err := pool.Exec(ctx, `INSERT INTO orders (id, status, total_amount, items, cart_type)
		VALUES ($1, 'pending', 10, '[]'::jsonb, 'food')`, orderID); err != nil {
		t.Fatalf("seed order: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM orders WHERE id = $1`, orderID) })

	read := func() (int, time.Time) {
		t.Helper()
		var minutes *int
		var at *time.Time
		if err := pool.QueryRow(ctx, `SELECT prep_minutes, accepted_at FROM orders WHERE id = $1`, orderID).
			Scan(&minutes, &at); err != nil {
			t.Fatal(err)
		}
		if minutes == nil || at == nil {
			t.Fatalf("not saved: minutes=%v at=%v", minutes, at)
		}
		return *minutes, *at
	}

	if err := repo.AcceptOrder(ctx, orderID, 20); err != nil {
		t.Fatal(err)
	}
	minutes, first := read()
	if minutes != 20 {
		t.Fatalf("prep minutes = %d, want 20", minutes)
	}

	// Accepting again without a time keeps both the time and the moment.
	if err := repo.AcceptOrder(ctx, orderID, 0); err != nil {
		t.Fatal(err)
	}
	if minutes, again := read(); minutes != 20 || !again.Equal(first) {
		t.Fatalf("second accept changed the promise: %d at %v (was 20 at %v)", minutes, again, first)
	}

	for _, bad := range []int{-1, MaxPrepMinutes + 1} {
		if err := repo.AcceptOrder(ctx, orderID, bad); err == nil {
			t.Fatalf("AcceptOrder(%d) should fail", bad)
		}
	}
}
