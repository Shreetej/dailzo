package repository

import (
	"context"
	"errors"
	"testing"
)

// Only the order's rider records reaching the store, only before pickup,
// and only once: a second tap keeps the first time.
func TestRecordStoreArrival(t *testing.T) {
	pool := testDB(t)
	repo := NewDeliveryRepository(pool)
	ctx := context.Background()
	customer := seedTestUser(t, pool)
	rider := seedTestUser(t, pool)
	stranger := seedTestUser(t, pool)
	order := GetIdToRecord("ORDTEST")
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM delivery_trace_events WHERE order_id = $1`, order); err != nil {
			t.Errorf("cleanup events: %v", err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM orders WHERE id = $1`, order); err != nil {
			t.Errorf("cleanup order: %v", err)
		}
	})
	if _, err := pool.Exec(ctx, `INSERT INTO orders (id, status, items, total_amount, user_id, delivery_person_id, created_on)
		VALUES ($1, 'preparing', '[]', 10, $2, $3, localtimestamp)`, order, customer, rider); err != nil {
		t.Fatalf("seed order: %v", err)
	}

	for _, who := range []string{customer, stranger} {
		if _, err := repo.RecordStoreArrival(ctx, who, order, nil, nil); !errors.Is(err, ErrArrivalNotYours) {
			t.Errorf("non-rider %s: err = %v", who, err)
		}
	}
	lat, lng := 24.71, 46.67
	first, err := repo.RecordStoreArrival(ctx, rider, order, &lat, &lng)
	if err != nil {
		t.Fatalf("rider arrives: %v", err)
	}
	again, err := repo.RecordStoreArrival(ctx, rider, order, nil, nil)
	if err != nil {
		t.Fatalf("rider taps again: %v", err)
	}
	if !again.Equal(first) {
		t.Errorf("second tap moved the time: %v -> %v", first, again)
	}
	var n int
	var gotLat float64
	if err := pool.QueryRow(ctx, `SELECT count(*), max(lat)::float8 FROM delivery_trace_events WHERE order_id = $1 AND status = $2`,
		order, StoreArrivalStatus).Scan(&n, &gotLat); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 || gotLat != lat {
		t.Errorf("arrival events = %d at lat %v, want 1 at %v", n, gotLat, lat)
	}

	for _, status := range []string{"picked_up", "delivered", "cancelled"} {
		if _, err := pool.Exec(ctx, `UPDATE orders SET status = $2 WHERE id = $1`, order, status); err != nil {
			t.Fatalf("set %s: %v", status, err)
		}
		if _, err := repo.RecordStoreArrival(ctx, rider, order, nil, nil); !errors.Is(err, ErrArrivalTooLate) {
			t.Errorf("%s: err = %v", status, err)
		}
	}
}
