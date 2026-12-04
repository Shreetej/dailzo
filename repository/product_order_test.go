package repository

import (
	"context"
	"errors"
	"testing"
)

// A partner drags their dishes into a new order: the list comes back in
// that order, and bad lists are refused without changing anything.
func TestSetProductOrder(t *testing.T) {
	pool := testDB(t)
	repo := NewFoodProductRepository(pool)
	ctx := context.Background()

	ids := []string{GetIdToRecord("PFTEST"), GetIdToRecord("PFTEST"), GetIdToRecord("PFTEST")}
	for i, id := range ids {
		// Names in alphabetical order, so a saved order shows as a change.
		name := []string{"A dish", "B dish", "C dish"}[i]
		if _, err := pool.Exec(ctx, `INSERT INTO food_products (id, name, type, price, kind) VALUES ($1, $2, 'veg', 10, 'food')`, id, name); err != nil {
			t.Fatalf("seed dish: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM food_products WHERE id = ANY($1)`, ids)
	})

	order := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT trim(id) FROM food_products WHERE id = ANY($1) ORDER BY sort_order, name`, ids)
		if err != nil {
			t.Fatalf("read order: %v", err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("scan: %v", err)
			}
			got = append(got, id)
		}
		return got
	}
	same := func(got, want []string) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}

	// C, A, B — padded ids (as the app sends them) must match too.
	want := []string{ids[2], ids[0], ids[1]}
	if err := repo.SetProductOrder(ctx, []string{ids[2] + "  ", ids[0], ids[1]}); err != nil {
		t.Fatalf("save order: %v", err)
	}
	if got := order(); !same(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}

	for name, bad := range map[string][]string{
		"empty":    {},
		"repeated": {ids[0], ids[0]},
		"blank":    {ids[0], " "},
	} {
		if err := repo.SetProductOrder(ctx, bad); !errors.Is(err, ErrInvalidProductOrder) {
			t.Errorf("%s: err = %v, want ErrInvalidProductOrder", name, err)
		}
	}
	if got := order(); !same(got, want) {
		t.Fatalf("refused lists changed the order: %v", got)
	}
}
