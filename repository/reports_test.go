package repository

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"dailzo/models"
)

// A partner's report counts only their own lines of an order, takes Trdin's
// fee off, pays out only delivered orders, lists dishes with no orders and
// says whether a search matches their menu.
func TestReport(t *testing.T) {
	pool := testDB(t)
	repo := NewAnalyticsRepository(pool)
	ctx := context.Background()

	owner := GetIdToRecord("RPTUSR")
	rest := GetIdToRecord("RPTRST")
	tag := strings.ToLower(GetIdToRecord("zq"))
	sold, quiet, other := GetIdToRecord("PFRPT"), GetIdToRecord("PFRPT"), GetIdToRecord("PFRPT")
	flour := GetIdToRecord("PFRPT")
	delivered, ready, cancelled := GetIdToRecord("ORRPT"), GetIdToRecord("ORRPT"), GetIdToRecord("ORRPT")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, []string{delivered, ready, cancelled})
		_, _ = pool.Exec(bg, `DELETE FROM search_logs WHERE query LIKE $1`, tag+"%")
		_, _ = pool.Exec(bg, `DELETE FROM food_products WHERE id = ANY($1)`, []string{sold, quiet, other, flour})
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, owner)
		reportsNow = time.Now
	})
	exec(`INSERT INTO users (id, username) VALUES ($1, $1)`, owner)
	exec(`INSERT INTO restaurants (id, name, address, created_by, commission_rate) VALUES ($1, 'Report Test', 'Test street', $2, 20)`, rest, owner)
	exec(`INSERT INTO food_products (id, name, type, price, kind, created_by, restaurant_id) VALUES
	      ($1, $4 || ' burger', 'veg', 100, 'food', $5, $6),
	      ($2, $4 || ' fries', 'veg', 50, 'food', $5, $6),
	      ($3, 'someone else', 'veg', 40, 'food', NULL, NULL),
	      ($7, $4 || ' atta', 'veg', 60, 'grocery', NULL, NULL)`, sold, quiet, other, tag, owner, rest, flour)

	// Orders "now" so they fall inside the window whatever the clock says.
	reportsNow = func() time.Time { return time.Now().In(models.MarketLocation()) }
	items := func(qty int) string {
		return `[{"product_id":"` + sold + `","quantity":` + strconv.Itoa(qty) + `,"price":100},{"product_id":"` + other + `","quantity":1,"price":40}]`
	}
	exec(`INSERT INTO orders (id, status, payment_method, items, restaurant_id, total_amount) VALUES
	      ($1, 'delivered', 'Cash On Delivery', $4::jsonb, $7, 0),
	      ($2, 'ready', 'Card', $5::jsonb, $7, 0),
	      ($3, 'cancelled', 'Card', $6::jsonb, $7, 0)`,
		delivered, ready, cancelled, items(2), items(1), items(5), rest)
	// Searched often enough to be in the top searches whatever else is logged.
	for i := 0; i < 20; i++ {
		exec(`INSERT INTO search_logs (id, query, created_on) VALUES ($1, $4 || ' burger', now()), ($2, $4 || ' pizza', now()),
		      ($3, $4 || ' atta', now())`,
			GetIdToRecord("SLRPT"), GetIdToRecord("SLRPT"), GetIdToRecord("SLRPT"), tag)
	}

	got, err := repo.Report(ctx, "restaurant", owner, 7)
	if err != nil {
		t.Fatal(err)
	}
	if got.Orders != 2 || got.Units != 3 || got.Sales != 300 || got.Cancelled != 1 {
		t.Errorf("orders=%d units=%d sales=%v cancelled=%d, want 2 3 300 1", got.Orders, got.Units, got.Sales, got.Cancelled)
	}
	// The fee is the restaurant's own commission (20% here), set by admin.
	if got.FeePct != 0.2 || got.Fee != 60 || got.Earnings != 240 || got.DueNow != 160 {
		t.Errorf("pct=%v fee=%v earnings=%v due=%v, want 0.2 60 240 160", got.FeePct, got.Fee, got.Earnings, got.DueNow)
	}
	if got.AverageOrder != 150 || got.Delivered != 1 {
		t.Errorf("average=%v delivered=%d", got.AverageOrder, got.Delivered)
	}
	if len(got.Days) != 7 || got.Days[6].Sales != 300 || got.Days[6].Orders != 2 {
		t.Errorf("days = %+v, want today's 300 from 2 orders last", got.Days)
	}
	if len(got.Payments) != 2 {
		t.Errorf("payments = %+v", got.Payments)
	}
	if got.DishCount != 2 || len(got.BestSellers) != 1 || got.BestSellers[0].Units != 3 ||
		len(got.NoOrders) != 1 || got.NoOrders[0].ProductID != quiet {
		t.Errorf("dishes: count=%d best=%+v none=%+v", got.DishCount, got.BestSellers, got.NoOrders)
	}
	matched := map[string]bool{}
	for _, s := range got.Searches {
		if strings.HasPrefix(s.Query, tag) {
			matched[s.Query] = s.OnMenu
		}
	}
	if on, ok := matched[tag+" burger"]; !ok || !on {
		t.Errorf("search for the burger should match the menu: %v", matched)
	}
	if on, ok := matched[tag+" pizza"]; !ok || on {
		t.Errorf("search for pizza should not match the menu: %v", matched)
	}
	// Only grocery items match it, so it's a grocery search.
	if _, ok := matched[tag+" atta"]; ok {
		t.Errorf("a grocery-only search shouldn't be in a restaurant's report: %v", matched)
	}
}
