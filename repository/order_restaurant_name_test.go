package repository

import (
	"context"
	"testing"
)

// Cart lines restored from the server carry no restaurant name, so a mixed
// order arrived with none and the app showed " · 3 items". Checkout now
// names the restaurant from its id.
func TestSellerNameFor(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	var restID, restName, storeID, storeName string
	if err := pool.QueryRow(ctx, `SELECT trim(id), name FROM restaurants WHERE coalesce(name, '') <> '' LIMIT 1`).Scan(&restID, &restName); err != nil {
		t.Skipf("no restaurant: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT trim(id), store_name FROM grocery_profiles WHERE coalesce(store_name, '') <> '' LIMIT 1`).Scan(&storeID, &storeName); err != nil {
		t.Skipf("no grocery store: %v", err)
	}
	// The restaurant names a food or mixed order; the store names a grocery one.
	if got := sellerNameFor(ctx, pool, restID, storeID); got != restName {
		t.Errorf("restaurant + store = %q, want %q", got, restName)
	}
	if got := sellerNameFor(ctx, pool, "", storeID); got != storeName {
		t.Errorf("grocery order = %q, want %q", got, storeName)
	}
	if got := sellerNameFor(ctx, pool, "", ""); got != "" {
		t.Errorf("no seller = %q, want empty", got)
	}
}

func TestRestaurantNameFor(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	var id, want string
	if err := pool.QueryRow(ctx, `SELECT trim(id), name FROM restaurants WHERE coalesce(name, '') <> '' LIMIT 1`).Scan(&id, &want); err != nil {
		t.Skipf("no restaurant: %v", err)
	}
	if got := restaurantNameFor(ctx, pool, id); got != want {
		t.Errorf("restaurantNameFor(%s) = %q, want %q", id, got, want)
	}
	if got := restaurantNameFor(ctx, pool, ""); got != "" {
		t.Errorf("empty id = %q, want empty", got)
	}
	if got := restaurantNameFor(ctx, pool, "NO-SUCH"); got != "" {
		t.Errorf("missing id = %q, want empty", got)
	}
}
