package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"dailzo/models"
)

// A food cart holds dishes from one restaurant. A cart with two restaurants
// became one order that only the first restaurant saw, so the second
// restaurant's dishes were never made.
func TestAddCartItem_OneRestaurantPerFoodCart(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()

	var userID, dishA, dishA2, dishB string
	if err := pool.QueryRow(ctx, `
		SELECT trim(u.id) FROM users u WHERE u.user_type = 'customer'
		  AND NOT EXISTS (SELECT 1 FROM cart_items c WHERE c.user_id = u.id AND c.cart_type = 'food')
		LIMIT 1`).Scan(&userID); err != nil {
		t.Skipf("no customer with an empty food cart: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT trim(a.id), trim(a2.id), trim(b.id) FROM food_products a
		JOIN food_products a2 ON a2.restaurant_id = a.restaurant_id AND a2.id <> a.id
		JOIN food_products b ON b.restaurant_id <> a.restaurant_id AND b.restaurant_id IS NOT NULL
		WHERE a.restaurant_id IS NOT NULL
		  -- Restaurants' dishes with no required choice: those need a pick
		  -- to be added (grocery items carry an empty restaurant_id).
		  AND EXISTS (SELECT 1 FROM restaurants r WHERE r.id = a.restaurant_id)
		  AND EXISTS (SELECT 1 FROM restaurants r WHERE r.id = b.restaurant_id)
		  AND NOT EXISTS (SELECT 1 FROM product_option_groups g WHERE trim(g.product_id) = trim(a.id) AND g.is_required AND g.is_active AND g.removed_at IS NULL) AND NOT EXISTS (SELECT 1 FROM product_option_groups g WHERE trim(g.product_id) = trim(a2.id) AND g.is_required AND g.is_active AND g.removed_at IS NULL) AND NOT EXISTS (SELECT 1 FROM product_option_groups g WHERE trim(g.product_id) = trim(b.id) AND g.is_required AND g.is_active AND g.removed_at IS NULL)
		LIMIT 1`).Scan(&dishA, &dishA2, &dishB); err != nil {
		t.Skipf("need dishes from two restaurants: %v", err)
	}
	// Noon on a Wednesday, market time: inside every seeded store's hours,
	// whatever time the test runs.
	clockNow = func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, models.MarketLocation()) }
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM cart_items WHERE user_id = $1 AND cart_type = 'food'`, userID)
		clockNow = time.Now
	})

	if _, err := repo.AddCartItem(ctx, userID, "food", dishA, "", 1, nil); err != nil {
		t.Fatalf("first dish: %v", err)
	}
	if _, err := repo.AddCartItem(ctx, userID, "food", dishA2, "", 1, nil); err != nil {
		t.Fatalf("same restaurant: %v", err)
	}
	_, err := repo.AddCartItem(ctx, userID, "food", dishB, "", 1, nil)
	var other *CartOtherRestaurantError
	if !errors.As(err, &other) || other.Restaurant == "" {
		t.Fatalf("another restaurant: err = %v, want CartOtherRestaurantError naming the cart's restaurant", err)
	}
	lines, _ := repo.GetCart(ctx, userID, "food")
	if len(lines) != 2 {
		t.Fatalf("cart has %d lines, want 2", len(lines))
	}
	if name, _ := lines[0]["restaurant_name"].(string); name == "" {
		t.Errorf("cart lines should carry their restaurant name, got %#v", lines[0]["restaurant_name"])
	}
}

func TestCartRestaurantCount(t *testing.T) {
	cart := []map[string]any{
		{"restaurant_id": "R1"}, {"restaurant_id": "R1  "}, {"restaurant_id": nil}, {"restaurant_id": ""},
	}
	if n := cartRestaurantCount(cart); n != 1 {
		t.Errorf("one restaurant + groceries = %d, want 1", n)
	}
	cart = append(cart, map[string]any{"restaurant_id": "R2"})
	if n := cartRestaurantCount(cart); n != 2 {
		t.Errorf("two restaurants = %d, want 2", n)
	}
}
