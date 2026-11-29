package repository

import (
	"context"
	"testing"
)

// Only the restaurant or grocery store that sells a product may change or
// delete it. PATCH and DELETE /products/:id used to accept any signed-in
// account, so a customer could change a product's price or picture.
func TestProductOwnedBy(t *testing.T) {
	pool := testDB(t)
	repo := NewFoodProductRepository(pool)
	ctx := context.Background()

	var productID, ownerID, groceryProduct, groceryOwner, customerID string
	if err := pool.QueryRow(ctx, `
		SELECT trim(p.id), trim(r.created_by) FROM food_products p
		JOIN restaurants r ON r.id = p.restaurant_id
		WHERE coalesce(r.created_by, '') <> '' LIMIT 1`).Scan(&productID, &ownerID); err != nil {
		t.Skipf("no restaurant product with an owner: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT trim(p.id), trim(g.user_id) FROM food_products p
		JOIN grocery_profiles g ON g.id = p.outlet_id LIMIT 1`).Scan(&groceryProduct, &groceryOwner); err != nil {
		t.Skipf("no grocery product with an owner: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT trim(id) FROM users WHERE user_type = 'customer' LIMIT 1`).Scan(&customerID); err != nil {
		t.Skipf("no customer: %v", err)
	}

	cases := []struct {
		name, product, user string
		found, owned        bool
	}{
		{"restaurant owner", productID, ownerID, true, true},
		{"grocery owner", groceryProduct, groceryOwner, true, true},
		{"customer", productID, customerID, true, false},
		{"another seller", productID, groceryOwner, true, false},
		{"missing product", "NO-SUCH-PRODUCT", ownerID, false, false},
	}
	for _, c := range cases {
		found, owned, err := repo.ProductOwnedBy(ctx, c.product, c.user)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if found != c.found || owned != c.owned {
			t.Errorf("%s: found=%v owned=%v, want %v %v", c.name, found, owned, c.found, c.owned)
		}
	}
}
