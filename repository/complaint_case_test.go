package repository

import (
	"context"
	"errors"
	"testing"
)

// A partner sees complaints on orders that carry their items (only their own
// lines), can ask Trdin once, and can refund an open one from their payout.
func TestPartnerComplaintCases(t *testing.T) {
	pool := testDB(t)
	repo := NewComplaintCaseRepository(pool)
	ctx := context.Background()

	owner, customer := GetIdToRecord("CCUSR"), GetIdToRecord("CCUSR")
	rest, other := GetIdToRecord("CCRST"), GetIdToRecord("CCRST")
	order := GetIdToRecord("ORCC")
	asked, refunded := GetIdToRecord("CMPT"), GetIdToRecord("CMPT")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM refunds WHERE order_id = $1`, order)
		_, _ = pool.Exec(bg, `DELETE FROM complaints WHERE id = ANY($1)`, []string{asked, refunded})
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = $1`, order)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = ANY($1)`, []string{rest, other})
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{owner, customer})
	})
	exec(`INSERT INTO users (id, username, first_name) VALUES ($1, $1, 'Owner'), ($2, $2, 'Asha')`, owner, customer)
	exec(`INSERT INTO restaurants (id, name, address, created_by) VALUES ($1, 'Case Test', 'x', $3), ($2, 'Other Place', 'x', NULL)`, rest, other, owner)
	// A mixed order: one line from the partner, one from another seller.
	exec(`INSERT INTO orders (id, status, items, restaurant_id, restaurant_name, total_amount, user_id) VALUES
	      ($1, 'delivered', $2::jsonb, $3, 'Case Test', 0, $4)`, order,
		`[{"name":"BBQ Burger","quantity":1,"price":319,"restaurant_id":"`+rest+`","options":[{"label":"Large"},{"label":"Extra cheese"}]},
		  {"name":"Atta 5 kg","quantity":2,"price":60,"restaurant_id":"`+other+`"}]`, rest, customer)
	exec(`INSERT INTO complaints (id, order_id, user_id, complaint_type, description, status, requested_refund, photo_urls)
	      VALUES ($1, $3, $4, 'missing_item', 'No cheese', 'open', 30, '["/media/a.jpg"]'),
	             ($2, $3, $4, 'food_quality', 'Cold', 'open', NULL, '[]')`, asked, refunded, order, customer)

	mine := VendorScope{BusinessIDs: []string{rest}}
	list, err := repo.PartnerCases(ctx, mine, StageOpen)
	if err != nil {
		t.Fatal(err)
	}
	var c *ComplaintCase
	for i := range list {
		if list[i].ID == asked {
			c = &list[i]
		}
	}
	if c == nil {
		t.Fatalf("complaint missing from the partner's open list: %+v", list)
	}
	if len(c.Lines) != 1 || c.Lines[0].Name != "BBQ Burger" || c.Lines[0].Options != "Large, Extra cheese" || c.LinesTotal != 319 {
		t.Errorf("lines = %+v total %v, want only the partner's burger", c.Lines, c.LinesTotal)
	}
	if c.RequestedRefund == nil || *c.RequestedRefund != 30 || len(c.Photos) != 1 || c.CustomerName != "Asha" || c.OrderNo == "" {
		t.Errorf("case = %+v", c)
	}
	if c.DueAt == nil || c.MinutesLeft > 120 || c.MinutesLeft < 110 {
		t.Errorf("reply window: due %v, %d min left", c.DueAt, c.MinutesLeft)
	}

	// Strangers see nothing.
	if list, _ := repo.PartnerCases(ctx, VendorScope{BusinessIDs: []string{GetIdToRecord("NOPE")}}, ""); len(list) != 0 {
		t.Errorf("a stranger sees %d complaints", len(list))
	}
	if _, err := repo.PartnerCase(ctx, VendorScope{BusinessIDs: []string{GetIdToRecord("NOPE")}}, asked); !errors.Is(err, ErrCaseNotFound) {
		t.Errorf("stranger reading one: %v", err)
	}

	// Ask Trdin: it moves to the desk and can't then be refunded by the partner.
	if err := repo.PartnerAskTrdin(ctx, mine, asked, owner, "Cheese was added"); err != nil {
		t.Fatal(err)
	}
	got, _ := repo.PartnerCase(ctx, mine, asked)
	if got.Stage != StageWithTrdin || got.PartnerReply != "Cheese was added" || got.EscalatedAt == nil || got.EscalatedBy != "partner" {
		t.Errorf("after asking Trdin: %+v", got)
	}
	if err := repo.PartnerRefund(ctx, mine, asked, owner, 10, ""); !errors.Is(err, ErrCaseClosed) {
		t.Errorf("refund after asking Trdin: %v", err)
	}

	// Refund: more than the partner's lines is refused; a fair amount settles it.
	if err := repo.PartnerRefund(ctx, mine, refunded, owner, 400, ""); !errors.Is(err, ErrBadRefund) {
		t.Errorf("refund above the partner's lines: %v", err)
	}
	if err := repo.PartnerRefund(ctx, mine, refunded, owner, 50, "Sorry, a new one is on us"); err != nil {
		t.Fatal(err)
	}
	got, _ = repo.PartnerCase(ctx, mine, refunded)
	if got.Stage != StageResolved || got.RefundAmount != 50 || got.RefundPaidBy != "restaurant" || got.Culprit != "restaurant" {
		t.Errorf("after refund: %+v", got)
	}
	var n int
	var amt float64
	if err := pool.QueryRow(ctx, `SELECT count(*), coalesce(sum(amount),0)::float8 FROM refunds WHERE order_id = $1 AND status = 'approved'`, order).Scan(&n, &amt); err != nil || n != 1 || amt != 50 {
		t.Errorf("refund rows = %d / %v (%v)", n, amt, err)
	}
	if total, _ := repo.PartnerRefundsCharged(ctx, mine); total != 50 {
		t.Errorf("refunds charged = %v, want 50", total)
	}
	if err := repo.PartnerAskTrdin(ctx, mine, refunded, owner, ""); !errors.Is(err, ErrCaseClosed) {
		t.Errorf("asking Trdin after a refund: %v", err)
	}
}
