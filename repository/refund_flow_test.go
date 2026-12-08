package repository

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestAddWorkingDays(t *testing.T) {
	thu := time.Date(2026, 12, 10, 21, 0, 0, 0, time.UTC)
	if got := addWorkingDays(thu, 3).Format("Mon 2"); got != "Tue 15" {
		t.Errorf("Thu + 3 working days = %s, want Tue 15", got)
	}
	sun := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	if got := addWorkingDays(sun, 3).Format("Mon 2"); got != "Wed 16" {
		t.Errorf("Sun + 3 working days = %s, want Wed 16", got)
	}
}

// A customer asks for a refund; support approves it (within their limit,
// choosing who pays) or turns it down; the customer takes Trdin credit or a
// bank transfer; admin sends it; credit is used at checkout and given back
// when the order is cancelled.
func TestRefundFlow(t *testing.T) {
	pool := testDB(t)
	desk := NewRefundDesk(pool)
	store := NewStorefrontRepository(pool)
	control := NewOrderControlRepository(pool)
	payments := NewPaymentV2Repository(pool)
	ctx := context.Background()
	pushes := capturePushes(t)

	id := GetIdToRecord
	customer, stranger, cook, staff, admin := id("RFUSR"), id("RFUSR"), id("RFUSR"), id("RFUSR"), id("RFUSR")
	users := []string{customer, stranger, cook, staff, admin}
	rest, dish, delivered := id("RFRST"), id("RFFP"), id("RFORD")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		var orders []string
		rows, err := pool.Query(bg, `SELECT id FROM orders WHERE user_id = $1`, customer)
		if err == nil {
			for rows.Next() {
				var o string
				if rows.Scan(&o) == nil {
					orders = append(orders, o)
				}
			}
			rows.Close()
		}
		_, _ = pool.Exec(bg, `DELETE FROM customer_credit WHERE user_id = $1`, customer)
		_, _ = pool.Exec(bg, `DELETE FROM refunds WHERE user_id = $1`, customer)
		_, _ = pool.Exec(bg, `DELETE FROM payment_events WHERE payment_id IN (SELECT id FROM payments WHERE order_id = ANY($1))`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM payments WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_trace_events WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM cart_items WHERE user_id = $1`, customer)
		_, _ = pool.Exec(bg, `DELETE FROM food_products WHERE id = $1`, dish)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username, fcm_token) VALUES ($1, $1, $1)`, u)
	}
	exec(`UPDATE users SET first_name = 'Sara', last_name = 'A' WHERE id = $1`, customer)
	exec(`INSERT INTO restaurants (id, name, address, created_by, is_active) VALUES ($1, 'QA Refund Grill', 'Riyadh', $2, true)`, rest, cook)
	exec(`INSERT INTO orders (id, user_id, restaurant_id, restaurant_name, status, total_amount, order_date, payment_method)
VALUES ($1, $2, $3, 'QA Refund Grill', 'delivered', 126.5, localtimestamp, 'cod')`, delivered, customer, rest)

	// Asking.
	ask := func(amount float64) string {
		t.Helper()
		out, err := store.CreateRefund(ctx, customer, map[string]any{"order_id": delivered, "amount": amount, "reason": "cold"})
		if err != nil {
			t.Fatalf("ask %.2f: %v", amount, err)
		}
		return out["id"].(string)
	}
	first := ask(36)
	if _, err := store.CreateRefund(ctx, customer, map[string]any{"order_id": delivered, "amount": 5}); !errors.Is(err, ErrRefundAlreadyAsked) {
		t.Errorf("second open request: %v", err)
	}
	queue, err := desk.Queue(ctx, "to_decide", false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range queue {
		if c.ID == first {
			found = true
			if c.Customer != "Sara A" || c.Store != "QA Refund Grill" || c.StoreKind != "restaurant" || c.Amount != 36 || c.OrderNo != orderNo(delivered) {
				t.Errorf("queue row: %+v", c)
			}
		}
	}
	if !found {
		t.Error("request not in to_decide")
	}

	// Deciding.
	if err := desk.Decide(ctx, staff, 20, first, RefundDecision{Approve: true, Payer: "store"}); !errors.Is(err, ErrOverLimit) {
		t.Errorf("over limit: %v", err)
	}
	if err := desk.Decide(ctx, staff, 100, first, RefundDecision{Approve: true, Payer: "fleet"}); !errors.Is(err, ErrRefundPayer) {
		t.Errorf("fleet without a rider: %v", err)
	}
	if err := desk.Decide(ctx, staff, 100, first, RefundDecision{Approve: true, Payer: "store"}); err != nil {
		t.Fatal(err)
	}
	if err := desk.Decide(ctx, staff, 100, first, RefundDecision{Approve: false}); !errors.Is(err, ErrRefundDecided) {
		t.Errorf("decide twice: %v", err)
	}
	var paidBy, payer string
	if err := pool.QueryRow(ctx, `SELECT paid_by, payer_id FROM refunds WHERE id = $1`, first).Scan(&paidBy, &payer); err != nil ||
		paidBy != "restaurant" || payer != rest {
		t.Errorf("charged to %s %s %v", paidBy, payer, err)
	}
	if got := pushes.to(customer); len(got) != 1 || !strings.Contains(got[0], "Choose Trdin credit or a bank transfer") {
		t.Errorf("customer told: %v", got)
	}

	// Taking it as credit.
	if _, err := desk.Choose(ctx, stranger, first, RefundChoice{Method: "credit"}); !errors.Is(err, ErrRefundNotFound) {
		t.Errorf("stranger chooses: %v", err)
	}
	if _, err := desk.Choose(ctx, customer, first, RefundChoice{Method: "cash"}); !errors.Is(err, ErrRefundMethod) {
		t.Errorf("unknown method: %v", err)
	}
	c, err := desk.Choose(ctx, customer, first, RefundChoice{Method: "credit"})
	if err != nil || c.Status != RefundCredited || c.Method != "credit" {
		t.Fatalf("credit: %+v %v", c, err)
	}
	if _, err := desk.Choose(ctx, customer, first, RefundChoice{Method: "credit"}); !errors.Is(err, ErrRefundNotChosen) {
		t.Errorf("choose twice: %v", err)
	}
	credit, err := desk.Credit(ctx, customer)
	if err != nil || credit.Balance != 36 || len(credit.Entries) != 1 || credit.Entries[0].Kind != "refund" {
		t.Errorf("credit: %+v %v", credit, err)
	}

	// A second refund, by bank.
	second := ask(18.4)
	if err := desk.Decide(ctx, staff, 100, second, RefundDecision{Approve: true, Payer: "trdin", Note: "Sorry"}); err != nil {
		t.Fatal(err)
	}
	var ibanErr *IBANError
	if _, err := desk.Choose(ctx, customer, second, RefundChoice{Method: "bank", AccountName: "Sara Al Harbi", IBAN: "SA0480000000608010167519"}); !errors.As(err, &ibanErr) {
		t.Errorf("bad IBAN: %v", err)
	}
	if _, err := desk.Choose(ctx, customer, second, RefundChoice{Method: "bank", AccountName: " S ", IBAN: "SA0380000000608010167519"}); !errors.Is(err, ErrAccountName) {
		t.Errorf("no name: %v", err)
	}
	c, err = desk.Choose(ctx, customer, second, RefundChoice{Method: "bank", AccountName: "Sara  Al Harbi", IBAN: "sa03 8000 0000 6080 1016 7519"})
	if err != nil || c.Status != RefundSending || c.BankName != "Al Rajhi Bank" || c.IBAN != "7519" || c.AccountName != "Sara Al Harbi" || c.SendBy == nil {
		t.Fatalf("bank: %+v %v", c, err)
	}
	toSend, err := desk.Queue(ctx, "to_send", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range toSend {
		if s.ID == second && s.IBAN != "SA0380000000608010167519" {
			t.Errorf("admin sees IBAN %s", s.IBAN)
		}
	}
	if err := desk.MarkSent(ctx, admin, second, "x"); !errors.Is(err, ErrBankReference) {
		t.Errorf("short reference: %v", err)
	}
	if err := desk.MarkSent(ctx, admin, second, "TRF90114"); err != nil {
		t.Fatal(err)
	}
	if err := desk.MarkSent(ctx, admin, second, "TRF90114"); !errors.Is(err, ErrRefundNotChosen) {
		t.Errorf("send twice: %v", err)
	}
	pushes.to(customer)

	// Turned down; and never more than the order cost.
	third := ask(10)
	if err := desk.Decide(ctx, staff, 100, third, RefundDecision{Note: "The photo shows a different order."}); err != nil {
		t.Fatal(err)
	}
	if got := pushes.to(customer); len(got) != 1 || !strings.Contains(got[0], "different order") {
		t.Errorf("customer told no: %v", got)
	}
	if _, err := store.CreateRefund(ctx, customer, map[string]any{"order_id": delivered, "amount": 73}); !errors.Is(err, ErrBadRefundAmount) {
		t.Errorf("more than is left (72.10): %v", err)
	}
	mine, err := desk.Mine(ctx, customer)
	if err != nil || len(mine) != 3 || mine[0].ID != third || mine[0].Status != RefundRejected || mine[1].Reference != "TRF90114" {
		t.Errorf("my refunds: %+v %v", mine, err)
	}

	// Credit pays first at checkout; cancelling gives it back.
	exec(`INSERT INTO food_products (id, name, type, price, kind, created_by, restaurant_id) VALUES ($1, 'QA Wrap', 'veg', 20, 'food', $2, $3)`,
		dish, cook, rest)
	if _, err := store.AddCartItem(ctx, customer, "food", dish, "", 1, nil); err != nil {
		t.Fatal(err)
	}
	order, err := store.Checkout(ctx, customer, map[string]any{"cart_type": "food", "delivery_address": "Olaya", "use_credit": true,
		"payment_method": "cod"})
	if err != nil {
		t.Fatal(err)
	}
	newID := order["id"].(string)
	total, used, toPay := order["total_amount"].(float64), order["credit_used"].(float64), order["to_pay"].(float64)
	if used != math.Min(36, total) || math.Abs(toPay-(total-used)) > 0.001 {
		t.Errorf("checkout: total %v credit %v to pay %v", total, used, toPay)
	}
	po, err := payments.OrderForPayment(ctx, newID)
	if err != nil || math.Abs(po.Total-toPay) > 0.001 {
		t.Errorf("cash due %v, want %v (%v)", po.Total, toPay, err)
	}
	if credit, _ = desk.Credit(ctx, customer); math.Abs(credit.Balance-(36-used)) > 0.001 {
		t.Errorf("balance after checkout %v", credit.Balance)
	}
	if err := control.CustomerCancel(ctx, customer, newID, "changed_mind"); err != nil {
		t.Fatal(err)
	}
	if credit, _ = desk.Credit(ctx, customer); credit.Balance != 36 || credit.Entries[0].Kind != "order_return" {
		t.Errorf("credit after cancel: %+v", credit)
	}
}
