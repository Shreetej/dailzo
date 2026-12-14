package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"dailzo/models"
)

// A dish's choices keep the store's rules: a pick in each required group,
// at most one in a pick-one group. A dish with no size, or both Regular and
// Large, used to be taken.
func TestAddCartItemChoiceRules(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	ctx := context.Background()

	var userID, dish string
	if err := pool.QueryRow(ctx, `
		SELECT trim(u.id) FROM users u WHERE u.user_type = 'customer'
		  AND NOT EXISTS (SELECT 1 FROM cart_items c WHERE c.user_id = u.id AND c.cart_type = 'food')
		LIMIT 1`).Scan(&userID); err != nil {
		t.Skipf("no customer with an empty food cart: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT trim(a.id) FROM food_products a WHERE a.restaurant_id IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM product_option_groups g WHERE trim(g.product_id) = trim(a.id))
		LIMIT 1`).Scan(&dish); err != nil {
		t.Skipf("need a dish without choices: %v", err)
	}
	size, extras := GetIdToRecord("OPTG"), GetIdToRecord("OPTG")
	regular, large, cheese := GetIdToRecord("OPT"), GetIdToRecord("OPT"), GetIdToRecord("OPT")
	if _, err := pool.Exec(ctx, `INSERT INTO product_option_groups (id, product_id, name, selection, is_required) VALUES
		($1, $3, 'Size', 'single', true), ($2, $3, 'Extras', 'multi', false)`, size, extras, dish); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO product_options (id, group_id, label, price_delta) VALUES
		($1, $4, 'Regular', 0), ($2, $4, 'Large', 8), ($3, $5, 'Cheese', 3)`,
		regular, large, cheese, size, extras); err != nil {
		t.Fatal(err)
	}
	clockNow = func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, models.MarketLocation()) }
	t.Cleanup(func() {
		clockNow = time.Now
		bg := context.Background()
		if _, err := pool.Exec(bg, `DELETE FROM cart_items WHERE user_id = $1 AND cart_type = 'food'`, userID); err != nil {
			t.Logf("cleanup: %v", err)
		}
		if _, err := pool.Exec(bg, `DELETE FROM product_options WHERE group_id = ANY($1)`, []string{size, extras}); err != nil {
			t.Logf("cleanup: %v", err)
		}
		if _, err := pool.Exec(bg, `DELETE FROM product_option_groups WHERE id = ANY($1)`, []string{size, extras}); err != nil {
			t.Logf("cleanup: %v", err)
		}
	})

	var bad *BadChoicesError
	if _, err := repo.AddCartItem(ctx, userID, "food", dish, "", 1, nil); !errors.As(err, &bad) {
		t.Errorf("no size: %v", err)
	}
	if _, err := repo.AddCartItem(ctx, userID, "food", dish, "", 1, []string{regular, large}); !errors.As(err, &bad) {
		t.Errorf("two sizes: %v", err)
	}
	if _, err := repo.AddCartItem(ctx, userID, "food", dish, "", 1, []string{large, cheese}); err != nil {
		t.Errorf("one size and an extra: %v", err)
	}
	// An id that isn't offered is left out at checkout, so it doesn't fail.
	if _, err := repo.AddCartItem(ctx, userID, "food", dish, "", 1, []string{regular, "OPT_gone"}); err != nil {
		t.Errorf("a size and a removed choice: %v", err)
	}
}
