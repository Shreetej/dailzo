package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dailzo/models"
)

// A dish limited to breakfast: the partner sees its times, customers see it
// last and greyed outside them, and the server refuses to add it to a cart
// or check it out then.
func TestDishTimes(t *testing.T) {
	pool := testDB(t)
	products := NewFoodProductRepository(pool)
	store := NewStorefrontRepository(pool)
	ctx := context.Background()

	owner := GetIdToRecord("PFTUSR")
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username) VALUES ($1, $1)`, owner); err != nil {
		t.Fatalf("seed partner: %v", err)
	}
	// One name prefix so the catalog search finds just these two.
	tag := strings.ToLower(GetIdToRecord("DT"))
	breakfast, allDay := GetIdToRecord("PFTEST"), GetIdToRecord("PFTEST")
	for id, name := range map[string]string{breakfast: tag + " A breakfast", allDay: tag + " B all day"} {
		if _, err := pool.Exec(ctx, `INSERT INTO food_products (id, name, type, price, kind, created_by) VALUES ($1, $2, 'veg', 10, 'food', $3)`, id, name, owner); err != nil {
			t.Fatalf("seed dish: %v", err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM cart_items WHERE user_id = $1`, owner)
		_, _ = pool.Exec(bg, `DELETE FROM food_products WHERE id = ANY($1)`, []string{breakfast, allDay})
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, owner)
		clockNow = time.Now
	})

	// Bad times are refused and change nothing.
	bad := &models.DishTimes{Slots: []models.TimeSlot{{From: "11:00", To: "11:00"}}}
	if err := products.SetDishTimes(ctx, []string{breakfast}, bad); !errors.Is(err, models.ErrInvalidDishTimes) {
		t.Fatalf("bad times: want ErrInvalidDishTimes, got %v", err)
	}

	times := &models.DishTimes{Slots: []models.TimeSlot{{From: "09:00", To: "11:30"}}}
	if err := products.SetDishTimes(ctx, []string{breakfast + "  "}, times); err != nil {
		t.Fatalf("set times: %v", err)
	}

	loc := models.MarketLocation()
	clockNow = func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, loc) } // Wed 10:00
	if _, err := store.AddCartItem(ctx, owner, "food", breakfast, "", 1, nil); err != nil {
		t.Fatalf("add at breakfast: %v", err)
	}

	clockNow = func() time.Time { return time.Date(2026, 12, 2, 13, 0, 0, 0, loc) } // Wed 13:00
	var notNow *DishNotAvailableError
	_, err := store.AddCartItem(ctx, owner, "food", breakfast, "", 1, nil)
	if !errors.As(err, &notNow) || notNow.AvailableFrom != "09:00" || notNow.AvailableFromDay != "thu" {
		t.Fatalf("add after breakfast: want not available until thu 09:00, got %v", err)
	}
	if _, err := store.AddCartItem(ctx, owner, "food", allDay, "", 1, nil); err != nil {
		t.Fatalf("add all-day dish: %v", err)
	}
	_, err = store.Checkout(ctx, owner, map[string]any{"cart_type": "food", "delivery_address": "Test street"})
	if !errors.Is(err, ErrDishNotOrderableNow) {
		t.Fatalf("checkout with a breakfast dish at lunch: want ErrDishNotOrderableNow, got %v", err)
	}

	// Customers: the breakfast dish comes last and says when it is back.
	catalog, err := store.GetProducts(ctx, "", "", "", tag)
	if err != nil {
		t.Fatalf("catalog: %v", err)
	}
	if len(catalog) != 2 {
		t.Fatalf("catalog: got %d dishes, want 2", len(catalog))
	}
	first, last := catalog[0], catalog[1]
	if strings.TrimSpace(strVal(first["id"])) != allDay || first["available_now"] != true {
		t.Errorf("catalog first = %v (now %v), want the all-day dish", first["name"], first["available_now"])
	}
	if strings.TrimSpace(strVal(last["id"])) != breakfast || last["available_now"] != false ||
		last["available_from"] != "09:00" || last["available_from_day"] != "thu" {
		t.Errorf("catalog last = %v now=%v from=%v %v, want breakfast dish from thu 09:00",
			last["name"], last["available_now"], last["available_from"], last["available_from_day"])
	}

	// The partner sees the times on their menu, in their own order.
	mine, err := products.GetProductsWithFilters(ctx, nil, nil, nil, nil, nil, owner)
	if err != nil {
		t.Fatalf("partner menu: %v", err)
	}
	for _, p := range mine {
		if strings.TrimSpace(p.ID) != breakfast {
			continue
		}
		if p.AvailableTimes == nil || p.AvailableTimes.Slots[0].To != "11:30" || p.DishAvailability == nil {
			t.Errorf("partner menu times = %+v", p.AvailableTimes)
		}
	}

	// Lifting the limit makes it orderable again.
	if err := products.SetDishTimes(ctx, []string{breakfast}, nil); err != nil {
		t.Fatalf("clear times: %v", err)
	}
	if _, err := store.AddCartItem(ctx, owner, "food", breakfast, "", 1, nil); err != nil {
		t.Fatalf("add after lifting the limit: %v", err)
	}
}
