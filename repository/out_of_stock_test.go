package repository

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
)

// A store runs out of an item: the customer goes on without it (bill worked
// out again) or cancels free; no answer in time goes on without it. A store
// cancelling tells the customer and rider and charges nobody.
func TestOutOfStockAndStoreCancel(t *testing.T) {
	pool := testDB(t)
	repo := NewOrderControlRepository(pool)
	store := NewStorefrontRepository(pool)
	ctx := context.Background()
	pushes := capturePushes(t)

	id := GetIdToRecord
	customer, stranger, cook, riderUser := id("OSUSR"), id("OSUSR"), id("OSUSR"), id("OSUSR")
	users := []string{customer, stranger, cook, riderUser}
	rest := id("OSRST")
	oGoOn, oAll, oQuiet, oReady, oCancel, oPaid := id("OSORD"), id("OSORD"), id("OSORD"), id("OSORD"), id("OSORD"), id("OSORD")
	orders := []string{oGoOn, oAll, oQuiet, oReady, oCancel, oPaid}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM order_out_of_stock_items WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM refunds WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM payments WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_trace_events WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_tasks WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username, fcm_token) VALUES ($1, $1, $1)`, u)
	}
	exec(`INSERT INTO restaurants (id, name, address, created_by) VALUES ($1, 'QA Burger Point', 'Riyadh', $2)`, rest, cook)

	// The bill the market's rules give for a subtotal (no discount or tip).
	billing := NewBillingRepository(pool)
	cfg, err := billing.GetBillingConfig(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	bill := func(sub float64, lines int) float64 { return billing.QuoteCart(ctx, cfg, sub, sub, 0, 0, lines).Total }

	items, err := json.Marshal([]map[string]any{
		{"product_id": "P-VEG", "name": "Veg Burger", "price": 18, "quantity": 2},
		{"product_id": "P-CHZ", "name": "Cheese Burger", "price": 22, "quantity": 1},
		{"product_id": "P-FRY", "name": "French Fries", "price": 12, "quantity": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	full := bill(70, 3)
	for _, o := range []struct{ id, status string }{{oGoOn, "preparing"}, {oAll, "confirmed"}, {oQuiet, "preparing"},
		{oReady, "ready"}, {oCancel, "preparing"}, {oPaid, "preparing"}} {
		exec(`INSERT INTO orders (id, user_id, restaurant_id, status, items, subtotal, total_amount, order_date, accepted_at, payment_method)
VALUES ($1, $2, $3, $4, $5, 70, $6, localtimestamp, localtimestamp, 'cod')`, o.id, customer, rest, o.status, string(items), full)
		exec(`INSERT INTO payments (id, order_id, user_id, amount, status, is_cod) VALUES ($1, $2, $3, $4, 'cod_pending', true)`,
			id("OSPAY"), o.id, customer, full)
	}

	// Asking.
	if _, err := repo.AskOutOfStock(ctx, cook, oGoOn, []string{"P-NOPE"}); !errors.Is(err, ErrStockNotOnIt) {
		t.Errorf("item not on the order: %v", err)
	}
	if _, err := repo.AskOutOfStock(ctx, cook, oReady, []string{"P-CHZ"}); !errors.Is(err, ErrStockTooLate) {
		t.Errorf("ready order: %v", err)
	}
	ask, err := repo.AskOutOfStock(ctx, cook, oGoOn, []string{"P-CHZ", " P-CHZ"})
	want := bill(48, 2)
	if err != nil || len(ask.Items) != 1 || ask.Items[0] != "Cheese Burger" || math.Abs(ask.NewTotal-want) > 0.001 || ask.NothingLeft {
		t.Fatalf("ask: %+v %v (want new total %.2f)", ask, err, want)
	}
	if got := pushes.to(customer); len(got) != 1 || !strings.Contains(got[0], "run out of Cheese Burger") {
		t.Errorf("customer told: %v", got)
	}
	if _, err := repo.AskOutOfStock(ctx, cook, oGoOn, []string{"P-FRY"}); !errors.Is(err, ErrStockAskOpen) {
		t.Errorf("second ask while one is open: %v", err)
	}

	// Answering: go on without it.
	if err := repo.AnswerOutOfStock(ctx, stranger, oGoOn, "go_on"); !errors.Is(err, ErrOrderNotFound) {
		t.Errorf("stranger answers: %v", err)
	}
	if err := repo.AnswerOutOfStock(ctx, customer, oGoOn, "maybe"); !errors.Is(err, ErrBadStockAnswer) {
		t.Errorf("bad answer: %v", err)
	}
	if err := repo.AnswerOutOfStock(ctx, customer, oGoOn, "go_on"); err != nil {
		t.Fatalf("go on: %v", err)
	}
	var total, subtotal, payAmount float64
	var kept, removed int
	var answer string
	read := func(o string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT total_amount::float8, subtotal::float8, jsonb_array_length(items),
  coalesce(jsonb_array_length(removed_items), 0), coalesce(stock_answer, ''),
  (SELECT amount::float8 FROM payments WHERE order_id = o.id)
FROM orders o WHERE id = $1`, o).Scan(&total, &subtotal, &kept, &removed, &answer, &payAmount); err != nil {
			t.Fatal(err)
		}
	}
	read(oGoOn)
	if math.Abs(total-want) > 0.001 || subtotal != 48 || kept != 2 || removed != 1 || answer != "go_on" || math.Abs(payAmount-want) > 0.001 {
		t.Errorf("after go on: total %v subtotal %v kept %d removed %d answer %s cash %v", total, subtotal, kept, removed, answer, payAmount)
	}
	if got := pushes.to(cook); len(got) != 1 || !strings.Contains(got[0], "without Cheese Burger") {
		t.Errorf("store told: %v", got)
	}
	if err := repo.AnswerOutOfStock(ctx, customer, oGoOn, "cancel"); !errors.Is(err, ErrNoStockAsk) {
		t.Errorf("answer twice: %v", err)
	}

	// Everything ran out: only cancelling is possible.
	ask, err = repo.AskOutOfStock(ctx, cook, oAll, []string{"P-VEG", "P-CHZ", "P-FRY"})
	if err != nil || !ask.NothingLeft || ask.NewTotal != 0 {
		t.Fatalf("ask all: %+v %v", ask, err)
	}
	if err := repo.AnswerOutOfStock(ctx, customer, oAll, "go_on"); !errors.Is(err, ErrNothingLeft) {
		t.Errorf("go on with nothing: %v", err)
	}
	if err := repo.AnswerOutOfStock(ctx, customer, oAll, "cancel"); err != nil {
		t.Fatal(err)
	}
	var status, reason, pay string
	if err := pool.QueryRow(ctx, `SELECT status, cancel_reason, (SELECT status FROM payments WHERE order_id = o.id)
FROM orders o WHERE id = $1`, oAll).Scan(&status, &reason, &pay); err != nil || status != "cancelled" || reason != "out_of_stock" || pay != "cancelled" {
		t.Errorf("cancel for out of stock: %s %s %s %v", status, reason, pay, err)
	}

	// No answer in 5 minutes: the order goes on without it.
	if _, err := repo.AskOutOfStock(ctx, cook, oQuiet, []string{"P-FRY"}); err != nil {
		t.Fatal(err)
	}
	repo.only = []string{oQuiet}
	if err := repo.RunRules(ctx); err != nil {
		t.Fatal(err)
	}
	read(oQuiet)
	if answer != "" {
		t.Errorf("answered before the time is up: %s", answer)
	}
	exec(`UPDATE orders SET stock_asked_on = localtimestamp - interval '6 minutes' WHERE id = $1`, oQuiet)
	pushes.to(customer)
	if err := repo.RunRules(ctx); err != nil {
		t.Fatal(err)
	}
	read(oQuiet)
	if answer != "timeout_go_on" || subtotal != 58 || kept != 2 {
		t.Errorf("after the time: answer %s subtotal %v kept %d", answer, subtotal, kept)
	}
	if got := pushes.to(customer); len(got) != 1 || !strings.Contains(got[0], "goes on without French Fries") {
		t.Errorf("customer told of the timeout: %v", got)
	}

	// The store cancels: the customer and rider are told, the task ends.
	exec(`UPDATE orders SET delivery_person_id = $2 WHERE id = $1`, oCancel, riderUser)
	exec(`INSERT INTO delivery_tasks (id, order_id, status) VALUES ($1, $2, 'accepted')`, id("OSTSK"), oCancel)
	if err := store.StoreCancel(ctx, cook, oCancel, "ready", "too_busy"); !errors.Is(err, ErrStatusChanged) {
		t.Errorf("stale status: %v", err)
	}
	if err := store.StoreCancel(ctx, cook, oCancel, "preparing", "too_busy"); err != nil {
		t.Fatal(err)
	}
	var task string
	if err := pool.QueryRow(ctx, `SELECT status, cancel_reason, (SELECT status FROM payments WHERE order_id = o.id),
  (SELECT status FROM delivery_tasks WHERE order_id = o.id) FROM orders o WHERE id = $1`, oCancel).Scan(&status, &reason, &pay, &task); err != nil {
		t.Fatal(err)
	}
	if status != "cancelled" || reason != "store_too_busy" || pay != "cancelled" || task != "cancelled" {
		t.Errorf("store cancel: %s %s %s %s", status, reason, pay, task)
	}
	if got := pushes.to(customer); len(got) != 1 || !strings.Contains(got[0], "You pay nothing") {
		t.Errorf("customer told: %v", got)
	}
	if got := pushes.to(riderUser); len(got) != 1 || !strings.Contains(got[0], "Don't go to the store") {
		t.Errorf("rider told: %v", got)
	}

	// Paid online: refunded in full from the store's payout.
	exec(`UPDATE orders SET payment_method = 'card' WHERE id = $1`, oPaid)
	exec(`UPDATE payments SET is_cod = false, status = 'captured', amount_captured = amount WHERE order_id = $1`, oPaid)
	if err := store.StoreCancel(ctx, cook, oPaid, "preparing", ""); err != nil {
		t.Fatal(err)
	}
	var refund, refundRow float64
	var paidBy string
	if err := pool.QueryRow(ctx, `SELECT refund_amount::float8, refund_paid_by, cancel_reason,
  (SELECT sum(amount)::float8 FROM refunds WHERE order_id = o.id) FROM orders o WHERE id = $1`, oPaid).Scan(&refund, &paidBy, &reason, &refundRow); err != nil {
		t.Fatal(err)
	}
	if math.Abs(refund-full) > 0.001 || paidBy != "restaurant" || reason != "store_other" || math.Abs(refundRow-full) > 0.001 {
		t.Errorf("paid order: refund %v by %s reason %s row %v", refund, paidBy, reason, refundRow)
	}
}
