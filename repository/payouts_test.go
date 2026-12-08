package repository

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

// Weekly statements: stores get what they sold less commission and refunds
// charged to them; a fleet gets trips × Trdin's rate for it and tips, less
// refunds and cash its riders hold, in one payment that also covers its
// riders (Trdin works out each rider's share when the fleet pays them
// through Trdin); cash handed in later comes back and what a partner owed
// carries over. Admin pays with a reference, never while payouts are held.
func TestWeeklyPayouts(t *testing.T) {
	pool := testDB(t)
	repo := NewPayoutRepository(pool)
	ctx := context.Background()
	capturePushes(t)

	// A week long past, so only this test's orders fall in it.
	w1 := time.Date(2020, 1, 6, 0, 0, 0, 0, time.UTC)
	w2 := w1.AddDate(0, 0, 7)
	w3 := w2.AddDate(0, 0, 7)
	id := GetIdToRecord
	customer, cook, grocer, owner, ua, ub, admin, stranger := id("POUSR"), id("POUSR"), id("POUSR"), id("POUSR"), id("POUSR"),
		id("POUSR"), id("POUSR"), id("POUSR")
	users := []string{customer, cook, grocer, owner, ua, ub, admin, stranger}
	rest, mart, fleet, pa, pb := id("PORST"), id("POGRO"), id("POFLT"), id("PODP"), id("PODP")
	o1, o2, o3, oLate, oHold := id("POORD"), id("POORD"), id("POORD"), id("POORD"), id("POORD")
	orders := []string{o1, o2, o3, oLate, oHold}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM payout_statements WHERE week_start IN ($1, $2, $3)`, w1, w2, w3)
		_, _ = pool.Exec(bg, `DELETE FROM payout_weeks WHERE week_start IN ($1, $2, $3)`, w1, w2, w3)
		_, _ = pool.Exec(bg, `DELETE FROM partner_actions WHERE partner_id = ANY($1)`, []string{rest, mart, fleet})
		_, _ = pool.Exec(bg, `DELETE FROM refunds WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM payment_events WHERE payment_id IN (SELECT id FROM payments WHERE order_id = ANY($1))`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM payments WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_trace_events WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_profiles WHERE id = ANY($1)`, []string{pa, pb})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_vendor_profiles WHERE id = $1`, fleet)
		_, _ = pool.Exec(bg, `DELETE FROM grocery_profiles WHERE id = $1`, mart)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username, fcm_token) VALUES ($1, $1, $1)`, u)
	}
	exec(`INSERT INTO restaurants (id, name, address, created_by, commission_rate, bank_details)
VALUES ($1, 'QA Pay Grill', 'Riyadh', $2, 15, '{"iban": "SA0380000000608010167519", "account_name": "QA Pay Grill Est."}')`, rest, cook)
	exec(`INSERT INTO grocery_profiles (id, user_id, store_name, owner_name, phone, commission_rate) VALUES ($1, $2, 'QA Pay Mart', 'O', '5550301', 10)`,
		mart, grocer)
	exec(`INSERT INTO delivery_vendor_profiles (id, user_id, company_name, phone, invite_code) VALUES ($1, $2, 'QA Pay Fleet', '5550302', $3)`,
		fleet, owner, "PO-"+fleet[len(fleet)-6:])
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, vendor_id, is_active) VALUES
  ($1, $2, 'Rider A', '1', $5, true), ($3, $4, 'Rider B', '2', $5, true)`, pa, ua, pb, ub, fleet)

	// Trdin's rate for this fleet, and the fleet pays riders through Trdin.
	if _, err := repo.SetTripRate(ctx, fleet, new(float64)); !errors.Is(err, ErrTripRate) {
		t.Errorf("rate 0: %v", err)
	}
	rate := 15.0
	if p, err := repo.SetTripRate(ctx, fleet, &rate); err != nil || p.TripRate != 15 || !p.TripRateSet {
		t.Fatalf("set rate: %+v %v", p, err)
	}
	if _, err := repo.SetRiderPayout(ctx, owner, "trdin", 0); !errors.Is(err, ErrRiderPayout) {
		t.Errorf("trdin without a rider rate: %v", err)
	}
	if p, err := repo.SetRiderPayout(ctx, owner, "trdin", 10); err != nil || p.RiderPayout != "trdin" || p.RiderTripRate != 10 {
		t.Fatalf("rider payout: %+v %v", p, err)
	}

	deliver := func(o, rider, store string, grocery bool, items string, tip float64, at time.Time, payStatus string, total float64) {
		t.Helper()
		col := "restaurant_id"
		if grocery {
			col = "outlet_id"
		}
		exec(`INSERT INTO orders (id, user_id, `+col+`, status, items, total_amount, tip, order_date, delivery_person_id, payment_method)
VALUES ($1, $2, $3, 'delivered', $4, $5, $6, $7, $8, 'cod')`, o, customer, store, items, total, tip, at, rider)
		exec(`INSERT INTO delivery_trace_events (id, order_id, status, timestamp, actor_type) VALUES ($1, $2, 'delivered', $3, 'delivery_partner')`,
			id("PODT"), o, at)
		exec(`INSERT INTO payments (id, order_id, user_id, amount, status, is_cod, cod_collected_at) VALUES ($1, $2, $3, $4, $5, true, now())`,
			id("POPAY"), o, customer, total, payStatus)
	}
	deliver(o1, ua, rest, false, `[{"product_id": "x", "price": 50, "quantity": 2, "restaurant_id": "`+rest+`"}]`, 5, w1.Add(26*time.Hour), "cod_collected", 120)
	deliver(o2, ub, mart, true, `[{"product_id": "y", "price": 30, "quantity": 1, "outlet_id": "`+mart+`"}]`, 0, w1.Add(50*time.Hour), "cod_reconciled", 45)
	deliver(o3, ua, rest, false, `[{"product_id": "z", "price": 20, "quantity": 1, "restaurant_id": "`+rest+`"}]`, 0, w2.Add(30*time.Hour), "cod_reconciled", 40)
	// Rider B keeps this cash past week 2 and week 3.
	deliver(oHold, ub, rest, false, `[{"product_id": "z", "price": 20, "quantity": 1, "restaurant_id": "`+rest+`"}]`, 0, w2.Add(40*time.Hour), "cod_collected", 30)
	deliver(oLate, ub, mart, true, `[{"product_id": "y", "price": 30, "quantity": 1}]`, 0, w2.AddDate(0, 0, 7).Add(time.Hour), "cod_reconciled", 45)
	exec(`INSERT INTO refunds (id, user_id, order_id, amount, status, refund_date, created_on, last_updated_on, paid_by, payer_id, decided_on)
VALUES ($1, $2, $3, 20, 'credited', $5, $5, $5, 'restaurant', $4, $5)`, id("PORF"), customer, o1, rest, w1.Add(72*time.Hour))
	exec(`INSERT INTO refunds (id, user_id, order_id, amount, status, refund_date, created_on, last_updated_on, paid_by, payer_id, decided_on)
VALUES ($1, $2, $3, 6, 'sent', $5, $5, $5, 'fleet', $4, $5)`, id("PORF"), customer, o2, fleet, w1.Add(72*time.Hour))

	// A rider sees how their fleet pays them and the week's trips and tips.
	if p, err := repo.RiderPayOf(ctx, ua, w1.Add(30*time.Hour)); err != nil || p.FleetName != "QA Pay Fleet" ||
		p.RiderPayout != "trdin" || p.RiderTripRate != 10 || p.Trips != 1 || p.Tips != 5 || !p.WeekStart.Equal(w1) {
		t.Errorf("rider pay: %+v %v", p, err)
	}
	if _, err := repo.RiderPayOf(ctx, stranger, w1); !errors.Is(err, ErrRiderNotFound) {
		t.Errorf("not a rider: %v", err)
	}
	if err := repo.MakeWeek(ctx, w1.Add(40*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := repo.MakeWeek(ctx, w1); err != nil {
		t.Fatalf("make again: %v", err)
	}
	_, week, err := repo.AdminWeek(ctx, w1, "")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]PayoutStatement{}
	for _, s := range week {
		by[s.PartnerID] = s
	}
	if len(week) != 3 {
		t.Errorf("statements: %d, want 3 (store, mart, fleet): riders are paid in the fleet's payout", len(week))
	}
	near := func(a, b float64) bool { return math.Abs(a-b) < 0.001 }
	if s := by[rest]; s.Orders != 1 || !near(s.Gross, 100) || !near(s.Commission, 15) || !near(s.Refunds, 20) || !near(s.Net, 65) ||
		s.Status != PayoutToPay || s.BankName != "Al Rajhi Bank" || s.IBAN != "SA0380000000608010167519" {
		t.Errorf("restaurant: %+v", s)
	}
	if s := by[mart]; !near(s.Gross, 30) || !near(s.Commission, 3) || !near(s.Net, 27) || s.PartnerType != "grocery" {
		t.Errorf("grocery: %+v", s)
	}
	// Fleet: 2 trips × 15 + tips 5 − refund 6 − cash held 120. Its riders'
	// shares (A: 1 trip × 10 + tip 5; B: 1 trip × 10) are in that payment.
	f := by[fleet]
	if f.Trips != 2 || !near(f.Gross, 30) || !near(f.Tips, 5) || !near(f.Refunds, 6) || !near(f.CashHeld, 120) ||
		!near(f.RiderShares, 25) || !near(f.Net, -91) || f.Status != PayoutOwed {
		t.Errorf("fleet: %+v", f)
	}
	if _, ok := by[pa]; ok {
		t.Errorf("a rider got a statement of their own")
	}
	if p, err := repo.RiderPayOf(ctx, ua, w2); err != nil || len(p.Weeks) != 1 || !near(p.Weeks[0].Share, 15) ||
		p.Weeks[0].Trips != 1 || !near(p.Weeks[0].TripRate, 10) || p.Weeks[0].FleetStatus != PayoutOwed ||
		p.Weeks[0].FleetName != "QA Pay Fleet" || !p.Weeks[0].WeekStart.Equal(w1) {
		t.Errorf("rider A's week: %+v %v", p, err)
	}

	// Paying: not while held; once, with a reference.
	exec(`INSERT INTO partner_actions (id, partner_type, partner_id, action, by_role, by_user, reason)
VALUES ($1, 'grocery', $2, 'hold_payouts', 'trdin', $3, 'test')`, id("PACT"), mart, admin)
	if err := repo.MarkPaid(ctx, admin, by[mart].ID, "TRF1"); !errors.Is(err, ErrPayoutHeld) {
		t.Errorf("held: %v", err)
	}
	if err := repo.MarkPaid(ctx, admin, by[rest].ID, "x"); !errors.Is(err, ErrBankReference) {
		t.Errorf("short reference: %v", err)
	}
	if err := repo.MarkPaid(ctx, admin, by[rest].ID, "TRF90220"); err != nil {
		t.Fatal(err)
	}
	if err := repo.MarkPaid(ctx, admin, by[rest].ID, "TRF90220"); !errors.Is(err, ErrPayoutNotDue) {
		t.Errorf("pay twice: %v", err)
	}
	if err := repo.MarkPaid(ctx, admin, by[fleet].ID, "TRF1"); !errors.Is(err, ErrPayoutNotDue) {
		t.Errorf("pay what is owed: %v", err)
	}

	// The partner sees their own, with the orders it counts.
	mine, err := repo.Mine(ctx, cook)
	if err != nil || len(mine) != 1 || mine[0].Status != PayoutPaid || mine[0].Reference != "TRF90220" || mine[0].IBAN != "7519" {
		t.Errorf("mine: %+v %v", mine, err)
	}
	s, list, err := repo.One(ctx, cook, false, by[rest].ID)
	if err != nil || s.ID != by[rest].ID || len(list) != 1 {
		t.Errorf("one: %+v %v %v", s, list, err)
	}
	if _, _, err := repo.One(ctx, stranger, false, by[rest].ID); !errors.Is(err, ErrPayoutNotFound) {
		t.Errorf("stranger reads: %v", err)
	}

	// Rider A hands in the cash; next week it comes back and the debt is
	// carried in: 2 trips × 15 + 120 back − 30 rider B holds − 91 owed = 29.
	held, err := repo.CashHeld(ctx, fleet)
	if err != nil || len(held) != 2 || held[0].Amount != 120 || held[1].Amount != 30 {
		t.Fatalf("cash held: %+v %v", held, err)
	}
	held = held[:1]
	if err != nil || len(held) != 1 || held[0].RiderID != pa || held[0].Amount != 120 || held[0].Orders != 1 || len(held[0].OrderNo) != 1 || held[0].Oldest == "" {
		t.Fatalf("cash held: %+v %v", held, err)
	}
	if p, err := repo.SetRequireShift(ctx, fleet, true); err != nil || !p.RequireShift {
		t.Fatalf("require shift: %+v %v", p, err)
	}
	if _, err := repo.SetRequireShift(ctx, "no-such-fleet", true); !errors.Is(err, ErrFleetNotFound) {
		t.Errorf("unknown fleet: %v", err)
	}
	if got, err := repo.CashHandedIn(ctx, pa); err != nil || got != 120 {
		t.Fatalf("hand in: %v %v", got, err)
	}
	if err := repo.MakeWeek(ctx, w2); err != nil {
		t.Fatal(err)
	}
	_, week, err = repo.AdminWeek(ctx, w2, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range week {
		if s.PartnerID == fleet && (!near(s.CashReturned, 120) || !near(s.CashHeld, 30) || !near(s.CarriedIn, -91) ||
			!near(s.Net, 29) || !near(s.RiderShares, 20) || s.Status != PayoutToPay) {
			t.Errorf("fleet week 2: %+v", s)
		}
		if s.PartnerID == mart {
			t.Errorf("an order delivered after the week was counted: %+v", s)
		}
	}
	var carried string
	if err := pool.QueryRow(ctx, `SELECT status FROM payout_statements WHERE id = $1`, f.ID).Scan(&carried); err != nil || carried != PayoutCarried {
		t.Errorf("week 1 fleet status %s %v", carried, err)
	}
	// Week 3: rider B still holds the 30 already taken in week 2; it isn't
	// taken again.
	if err := repo.MakeWeek(ctx, w3); err != nil {
		t.Fatal(err)
	}
	_, week, err = repo.AdminWeek(ctx, w3, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range week {
		if s.PartnerID == fleet && s.CashHeld != 0 {
			t.Errorf("cash held taken twice: %+v", s)
		}
	}
	if err := repo.MakeWeek(ctx, time.Now()); !errors.Is(err, ErrWeekNotOver) {
		t.Errorf("this week: %v", err)
	}
}
