package repository

import (
	"context"
	"encoding/json"
	"math"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A seller's dashboard figures are their own: top products, categories,
// low sellers and the payout used to add up every seller on the platform
// (Burger Point's home listed another restaurant's dish, and its "next
// payout" was the total of all restaurants' delivered orders).
func TestAnalyticsScopedToSeller(t *testing.T) {
	pool := testDB(t)
	repo := NewAnalyticsRepository(pool)
	ctx := context.Background()

	var food, foodOwner, grocery, groceryOwner string
	if err := pool.QueryRow(ctx, `
		SELECT trim(p.id), trim(r.created_by) FROM food_products p
		JOIN restaurants r ON r.id = p.restaurant_id
		WHERE coalesce(r.created_by, '') <> '' AND p.kind = 'food' LIMIT 1`).Scan(&food, &foodOwner); err != nil {
		t.Skipf("no restaurant product with an owner: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT trim(p.id), trim(g.user_id) FROM food_products p
		JOIN grocery_profiles g ON g.id = p.outlet_id
		WHERE p.kind = 'grocery' AND trim(g.user_id) <> $1 LIMIT 1`, foodOwner).Scan(&grocery, &groceryOwner); err != nil {
		t.Skipf("no grocery product with another owner: %v", err)
	}

	payoutBefore := map[string]float64{}
	for owner, role := range map[string]string{foodOwner: "restaurant", groceryOwner: "grocery"} {
		p, err := repo.PayoutSummary(ctx, role, owner)
		if err != nil {
			t.Fatal(err)
		}
		payoutBefore[owner] = p.Amount
	}

	// One delivered order with an item from each seller (a mixed cart).
	items, _ := json.Marshal([]map[string]any{
		{"product_id": food, "name": "food", "quantity": 3, "price": 100},
		{"product_id": grocery, "name": "grocery", "quantity": 2, "price": 10},
	})
	orderID := GetIdToRecord("TESTORD")
	if _, err := pool.Exec(ctx, `INSERT INTO orders (id, status, total_amount, items, cart_type)
		VALUES ($1, 'delivered', 320, $2, 'food')`, orderID, items); err != nil {
		t.Fatalf("seed order: %v", err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM orders WHERE id = $1`, orderID) })

	trends, err := repo.ProductTrends(ctx, "restaurant", "7d", foodOwner)
	if err != nil {
		t.Fatal(err)
	}
	if !hasTrend(trends, food) {
		t.Errorf("the restaurant's own product is missing from its trends")
	}
	if hasTrend(trends, grocery) {
		t.Errorf("another seller's product is in the restaurant's trends")
	}
	if n := notOwned(t, pool, trendIDs(trends), foodOwner); n > 0 {
		t.Errorf("%d trending products don't belong to the restaurant", n)
	}

	low, err := repo.LowSellers(ctx, "grocery", "30d", groceryOwner)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, l := range low {
		ids = append(ids, l.ProductID)
	}
	if n := notOwned(t, pool, ids, groceryOwner); n > 0 {
		t.Errorf("%d low sellers don't belong to the grocery store", n)
	}

	for owner, want := range map[string]float64{foodOwner: 300, groceryOwner: 20} {
		role := "restaurant"
		if owner == groceryOwner {
			role = "grocery"
		}
		p, err := repo.PayoutSummary(ctx, role, owner)
		if err != nil {
			t.Fatal(err)
		}
		pct, err := repo.commissionPct(ctx, role, owner)
		if err != nil {
			t.Fatal(err)
		}
		got := p.Amount - payoutBefore[owner]
		if math.Abs(got-want*(1-pct)) > 0.01 {
			t.Errorf("%s payout grew by %.2f, want %.2f (its own items only)", role, got, want*(1-pct))
		}
	}
}

func hasTrend(list []ProductTrend, id string) bool {
	for _, t := range list {
		if t.ProductID == id {
			return true
		}
	}
	return false
}

func trendIDs(list []ProductTrend) []string {
	out := []string{}
	for _, t := range list {
		out = append(out, t.ProductID)
	}
	return out
}

// notOwned counts the products in ids that the seller doesn't sell.
func notOwned(t *testing.T, pool *pgxpool.Pool, ids []string, owner string) int {
	t.Helper()
	products := NewFoodProductRepository(pool)
	n := 0
	for _, id := range ids {
		_, owned, err := products.ProductOwnedBy(context.Background(), id, owner)
		if err != nil {
			t.Fatal(err)
		}
		if !owned {
			n++
		}
	}
	return n
}
