package repository

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A customer cancels free until the store accepts, then asks Trdin; support
// cancels within their refund limit.
func TestCustomerCancel(t *testing.T) {
	pool := testDB(t)
	repo := NewOrderControlRepository(pool)
	store := NewStorefrontRepository(pool)
	ctx := context.Background()
	pushes := capturePushes(t)

	id := func(p string) string { return GetIdToRecord(p) }
	customer, stranger, cook, staff := id("CCUSR"), id("CCUSR"), id("CCUSR"), id("CCUSR")
	users := []string{customer, stranger, cook, staff}
	rest := id("CCRST")
	oNew, oRace, oAccepted, oPicked, oPaid := id("CCORD"), id("CCORD"), id("CCORD"), id("CCORD"), id("CCORD")
	orders := []string{oNew, oRace, oAccepted, oPicked, oPaid}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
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
	exec(`INSERT INTO restaurants (id, name, address, created_by) VALUES ($1, 'QA Grill', 'Riyadh', $2)`, rest, cook)
	exec(`INSERT INTO orders (id, user_id, restaurant_id, status, total_amount, order_date, accepted_at, payment_method) VALUES
  ($1, $6, $7, 'pending', 126.5, localtimestamp, NULL, 'cod'),
  ($2, $6, $7, 'pending', 40, localtimestamp, NULL, 'cod'),
  ($3, $6, $7, 'preparing', 60, localtimestamp, localtimestamp, 'cod'),
  ($4, $6, $7, 'picked_up', 70, localtimestamp, localtimestamp, 'cod'),
  ($5, $6, $7, 'confirmed', 120, localtimestamp, localtimestamp, 'card')`,
		oNew, oRace, oAccepted, oPicked, oPaid, customer, rest)
	exec(`INSERT INTO payments (id, order_id, user_id, amount, status, is_cod) VALUES ($1, $2, $3, 126.5, 'cod_pending', true)`,
		id("CCPAY"), oNew, customer)
	exec(`INSERT INTO payments (id, order_id, user_id, amount, status, amount_captured, is_cod) VALUES ($1, $2, $3, 120, 'captured', 120, false)`,
		id("CCPAY"), oPaid, customer)
	exec(`INSERT INTO delivery_tasks (id, order_id, status) VALUES ($1, $2, 'assigned')`, id("CCTSK"), oNew)

	// Cancelling before the store accepts.
	if err := repo.CustomerCancel(ctx, customer, oNew, "bored"); !errors.Is(err, ErrBadCancelReason) {
		t.Errorf("unknown reason: %v", err)
	}
	if err := repo.CustomerCancel(ctx, stranger, oNew, "mistake"); !errors.Is(err, ErrOrderNotFound) {
		t.Errorf("someone else's order: %v", err)
	}
	if err := repo.CustomerCancel(ctx, customer, oAccepted, "mistake"); !errors.Is(err, ErrStoreAccepted) {
		t.Errorf("accepted order: %v", err)
	}
	if err := repo.CustomerCancel(ctx, customer, oNew, "mistake"); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	var status, reason, by, pay, task string
	if err := pool.QueryRow(ctx, `SELECT o.status, o.cancel_reason, o.cancelled_by,
  (SELECT status FROM payments WHERE order_id = o.id), (SELECT status FROM delivery_tasks WHERE order_id = o.id)
FROM orders o WHERE o.id = $1`, oNew).Scan(&status, &reason, &by, &pay, &task); err != nil {
		t.Fatal(err)
	}
	if status != "cancelled" || reason != "customer_mistake" || by != customer || pay != "cancelled" || task != "cancelled" {
		t.Errorf("after cancel: status %s reason %s by %s payment %s task %s", status, reason, by, pay, task)
	}
	if got := pushes.to(cook); len(got) != 1 || !strings.Contains(got[0], "cancelled order #") {
		t.Errorf("store told: %v", got)
	}
	if err := repo.CustomerCancel(ctx, customer, oNew, "mistake"); !errors.Is(err, ErrOrderClosed) {
		t.Errorf("cancel twice: %v", err)
	}
	if err := repo.CustomerCancel(ctx, stranger, oNew, "mistake"); !errors.Is(err, ErrOrderNotFound) {
		t.Errorf("someone else's cancelled order: %v", err)
	}

	// The store accepting after the customer cancelled loses.
	if err := repo.CustomerCancel(ctx, customer, oRace, "changed_mind"); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateOrderStatus(ctx, oRace, "pending", "confirmed"); !errors.Is(err, ErrStatusChanged) {
		t.Errorf("store accepts a cancelled order: %v", err)
	}

	// Asking Trdin once the store has started.
	if _, err := repo.AskToCancel(ctx, customer, oRace, "too_long", ""); !errors.Is(err, ErrOrderClosed) {
		t.Errorf("ask on a cancelled order: %v", err)
	}
	if _, err := repo.AskToCancel(ctx, customer, oPicked, "too_long", ""); !errors.Is(err, ErrPickedUp) {
		t.Errorf("ask once picked up: %v", err)
	}
	if _, err := repo.AskToCancel(ctx, customer, oAccepted, "too_long", strings.Repeat("x", MaxCancelNote+1)); !errors.Is(err, ErrBadCancelReason) {
		t.Errorf("note too long: %v", err)
	}
	if _, err := repo.AskToCancel(ctx, stranger, oAccepted, "too_long", ""); !errors.Is(err, ErrOrderNotFound) {
		t.Errorf("stranger asks: %v", err)
	}
	ask, err := repo.AskToCancel(ctx, customer, oAccepted, "wrong_address", "It's the old flat")
	if err != nil || ask.Already || ask.OrderNo != orderNo(oAccepted) {
		t.Fatalf("ask: %+v %v", ask, err)
	}
	if ask, err = repo.AskToCancel(ctx, customer, oAccepted, "too_long", ""); err != nil || !ask.Already {
		t.Errorf("ask again: %+v %v", ask, err)
	}
	var askReason, askStatus string
	if err := pool.QueryRow(ctx, `SELECT cancel_ask_reason, status FROM orders WHERE id = $1 AND cancel_asked_on IS NOT NULL`,
		oAccepted).Scan(&askReason, &askStatus); err != nil || askReason != "wrong_address" || askStatus != "preparing" {
		t.Errorf("ask kept: %s %s %v", askReason, askStatus, err)
	}

	// Support cancels within their limit; cash orders have nothing to refund.
	in := CancelInput{Reason: "customer_asked", Refund: "full", Payer: "trdin"}
	if err := repo.DeskCancel(ctx, staff, 100, oPaid, in); !errors.Is(err, ErrOverLimit) {
		t.Errorf("over limit: %v", err)
	}
	in = CancelInput{Reason: "customer_asked", Refund: "part", Amount: 50, Payer: "store"}
	if err := repo.DeskCancel(ctx, staff, 100, oPaid, in); err != nil {
		t.Fatalf("desk cancel: %v", err)
	}
	var refund float64
	var paidBy, actor string
	if err := pool.QueryRow(ctx, `SELECT o.refund_amount::float8, o.refund_paid_by,
  (SELECT notes FROM delivery_trace_events WHERE order_id = o.id AND status = 'trdin_cancelled')
FROM orders o WHERE o.id = $1`, oPaid).Scan(&refund, &paidBy, &actor); err != nil {
		t.Fatal(err)
	}
	if refund != 50 || paidBy != "restaurant" || !strings.HasPrefix(actor, "support · customer_asked") {
		t.Errorf("desk cancel: refund %v by %s actor %s", refund, paidBy, actor)
	}
	if err := repo.DeskCancel(ctx, staff, 100, oAccepted, CancelInput{Reason: "customer_asked"}); err != nil {
		t.Errorf("desk cancels a cash order: %v", err)
	}
}
