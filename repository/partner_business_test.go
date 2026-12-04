package repository

import (
	"context"
	"strings"
	"testing"
)

// A new dish from the Partner app names no restaurant; the server finds the
// one the account owns (and nothing for an account that owns none).
func TestPartnerBusiness(t *testing.T) {
	pool := testDB(t)
	repo := NewFoodProductRepository(pool)
	ctx := context.Background()

	owner, stranger := GetIdToRecord("PFTUSR"), GetIdToRecord("PFTUSR")
	rest := GetIdToRecord("PFTRST")
	for _, u := range []string{owner, stranger} {
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, username) VALUES ($1, $1)`, u); err != nil {
			t.Fatalf("seed user: %v", err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO restaurants (id, name, address, created_by, is_active) VALUES ($1, 'Test kitchen', 'Test street', $2, true)`, rest, owner); err != nil {
		t.Fatalf("seed restaurant: %v", err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{owner, stranger})
	})

	rid, oid, err := repo.PartnerBusiness(ctx, owner)
	if err != nil || rid != rest || oid != "" {
		t.Fatalf("owner: got %q %q %v, want restaurant %q", rid, oid, err, rest)
	}
	rid, oid, err = repo.PartnerBusiness(ctx, stranger)
	if err != nil || rid != "" || oid != "" {
		t.Fatalf("stranger: got %q %q %v, want nothing", rid, oid, err)
	}
}

// A dish saved with only its category's name gets that category's id, so the
// customer app's category pages list it.
func TestCategoryIDByName(t *testing.T) {
	pool := testDB(t)
	repo := NewFoodProductRepository(pool)
	ctx := context.Background()
	cat := GetIdToRecord("PFTCAT")
	if _, err := pool.Exec(ctx, `INSERT INTO categories (id, name, kind) VALUES ($1, $1, 'food')`, cat); err != nil {
		t.Fatalf("seed category: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM categories WHERE id = $1`, cat) })

	got, err := repo.categoryIDByName(ctx, "food", "  "+strings.ToLower(cat)+" ")
	if err != nil || got == nil || *got != cat {
		t.Fatalf("got %v %v, want %s", got, err, cat)
	}
	if got, _ := repo.categoryIDByName(ctx, "grocery", cat); got != nil {
		t.Fatalf("a food category matched a grocery dish: %v", *got)
	}
	if got, _ := repo.categoryIDByName(ctx, "food", "no such category "+cat); got != nil {
		t.Fatalf("unknown name matched %v", *got)
	}
}
