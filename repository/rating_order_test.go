package repository

import (
	"context"
	"errors"
	"testing"
)

// A customer rates only their own delivered order, the store and rider come
// from the order, and rating again replaces the earlier rating.
func TestRateOrder(t *testing.T) {
	pool := testDB(t)
	repo := NewRatingRepository(pool)
	ctx := context.Background()
	customer := seedTestUser(t, pool)
	other := seedTestUser(t, pool)
	rider := seedTestUser(t, pool)
	rest := GetIdToRecord("RESTTEST")
	order := GetIdToRecord("ORDTEST")
	// Cleanups run last-in first-out: the order goes before its restaurant.
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM restaurants WHERE id = $1`, rest); err != nil {
			t.Errorf("cleanup restaurant: %v", err)
		}
	})
	if _, err := pool.Exec(ctx, `INSERT INTO restaurants (id, name, address, created_by) VALUES ($1, 'Rating Test', 'x', $2)`,
		rest, other); err != nil {
		t.Fatalf("seed restaurant: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM ratings WHERE order_id = $1`, order); err != nil {
			t.Errorf("cleanup ratings: %v", err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM orders WHERE id = $1`, order); err != nil {
			t.Errorf("cleanup order: %v", err)
		}
	})
	if _, err := pool.Exec(ctx, `INSERT INTO orders (id, status, items, total_amount, user_id, restaurant_id, delivery_person_id, created_on)
		VALUES ($1, 'preparing', '[]', 20, $2, $3, $4, localtimestamp)`, order, customer, rest, rider); err != nil {
		t.Fatalf("seed order: %v", err)
	}

	if _, err := repo.RateOrder(ctx, customer, order, "restaurant", 5, ""); !errors.Is(err, ErrRatingNotDelivered) {
		t.Fatalf("before delivery: err = %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE orders SET status = 'delivered' WHERE id = $1`, order); err != nil {
		t.Fatalf("deliver: %v", err)
	}
	if _, err := repo.RateOrder(ctx, other, order, "restaurant", 1, ""); !errors.Is(err, ErrRatingNotYours) {
		t.Fatalf("someone else's order: err = %v", err)
	}
	for _, bad := range []struct {
		kind  string
		stars int
	}{{"restaurant", 0}, {"restaurant", 6}, {"hotel", 4}} {
		if _, err := repo.RateOrder(ctx, customer, order, bad.kind, bad.stars, ""); !errors.Is(err, ErrRatingBadInput) {
			t.Errorf("%v: err = %v", bad, err)
		}
	}

	if _, err := repo.RateOrder(ctx, customer, order, "restaurant", 2, "cold"); err != nil {
		t.Fatalf("rate food: %v", err)
	}
	if _, err := repo.RateOrder(ctx, customer, order, "restaurant", 4, "fine after all"); err != nil {
		t.Fatalf("rate food again: %v", err)
	}
	if _, err := repo.RateOrder(ctx, customer, order, "delivery", 5, ""); err != nil {
		t.Fatalf("rate delivery: %v", err)
	}

	rows, err := pool.Query(ctx, `SELECT entity_type, entity_id, rating FROM ratings WHERE order_id = $1 ORDER BY entity_type`, order)
	if err != nil {
		t.Fatalf("read ratings: %v", err)
	}
	defer rows.Close()
	type got struct {
		kind, id string
		stars    int
	}
	var all []got
	for rows.Next() {
		var g got
		if err := rows.Scan(&g.kind, &g.id, &g.stars); err != nil {
			t.Fatalf("scan: %v", err)
		}
		all = append(all, g)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	want := []got{{"delivery", rider, 5}, {"restaurant", rest, 4}}
	if len(all) != len(want) || all[0] != want[0] || all[1] != want[1] {
		t.Fatalf("ratings = %+v, want %+v", all, want)
	}
}
