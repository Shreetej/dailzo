package repository

import (
	"context"
	"errors"
	"testing"
)

// Admin's Home counts a never-accepted order and its partner; the partner
// page shows sales, waiting orders, items on sale, commission and bank.
func TestAdminHome(t *testing.T) {
	pool := testDB(t)
	repo := NewAdminHomeRepository(pool)
	ctx := context.Background()

	owner, customer := GetIdToRecord("AHUSR"), GetIdToRecord("AHUSR")
	rest, order, dish := GetIdToRecord("AHRST"), GetIdToRecord("ORAH"), GetIdToRecord("PFAH")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = $1`, order)
		_, _ = pool.Exec(bg, `DELETE FROM food_products WHERE id = $1`, dish)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{owner, customer})
	})
	exec(`INSERT INTO users (id, username) VALUES ($1, $1), ($2, $2)`, owner, customer)
	exec(`INSERT INTO restaurants (id, name, address, created_by, commission_rate, bank_details)
	      VALUES ($1, 'Home Test', 'x', $2, 18, '{"bank_name":"Al Rajhi","account_number":"SA001234"}')`, rest, owner)
	exec(`INSERT INTO food_products (id, name, type, price, kind, restaurant_id) VALUES ($1, 'Soup', 'veg', 10, 'food', $2)`, dish, rest)

	before, err := repo.Today(ctx)
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO orders (id, status, items, restaurant_id, total_amount, user_id, created_on) VALUES ($1, 'pending', '[]', $2, 120, $3, localtimestamp)`, order, rest, customer)
	after, err := repo.Today(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after.NeverAccepted != before.NeverAccepted+1 || after.LiveOrders != before.LiveOrders+1 || after.SalesToday != before.SalesToday+120 {
		t.Errorf("today before %+v after %+v", before, after)
	}
	if len(after.Week) != 7 || after.Week[6].Orders < 1 {
		t.Errorf("week = %+v", after.Week)
	}

	p, err := repo.Partner(ctx, rest)
	if err != nil {
		t.Fatal(err)
	}
	if p.Type != "restaurant" || p.Orders30 != 1 || p.Sales30 != 120 || p.Waiting != 1 || p.WaitingSince == nil ||
		p.Items != 1 || p.ItemsOnSale != 1 || p.CommissionPct != 18 || !p.HasBank || p.BankLast4 != "1234" {
		t.Errorf("partner = %+v", p)
	}
	if _, err := repo.Partner(ctx, GetIdToRecord("NOPE")); !errors.Is(err, ErrBusinessNotFound) {
		t.Errorf("unknown partner: %v", err)
	}
}
