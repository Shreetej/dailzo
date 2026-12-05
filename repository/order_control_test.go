package repository

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"

	"dailzo/models"
)

// pushLog records the phone notifications sent while a test runs. Each test
// user's FCM token is their user id, so tokens name who was told.
type pushLog struct {
	mu   sync.Mutex
	sent map[string][]string
}

func capturePushes(t *testing.T) *pushLog {
	t.Helper()
	p := &pushLog{sent: map[string][]string{}}
	old := PushNotify
	PushNotify = func(token, title, body string) error {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.sent[token] = append(p.sent[token], title+" | "+body)
		return nil
	}
	t.Cleanup(func() { PushNotify = old })
	return p
}

// to returns what was sent to user and forgets it.
func (p *pushLog) to(user string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.sent[user]
	delete(p.sent, user)
	return out
}

// Trdin's live orders: what needs Trdin by the rules, one order's details
// and history, giving an order to a rider, offering it again, taking it off a
// rider (Trdin or the rider's fleet), cancelling with a refund charged to the
// right payout, a store asking Trdin for a rider, and the rules runner.
func TestOrderControl(t *testing.T) {
	pool := testDB(t)
	repo := NewOrderControlRepository(pool)
	delivery := NewDeliveryRepository(pool)
	ctx := context.Background()
	pushes := capturePushes(t)

	id := func(p string) string { return GetIdToRecord(p) }
	admin, customer, cook, grocer, owner, other := id("OCUSR"), id("OCUSR"), id("OCUSR"), id("OCUSR"), id("OCUSR"), id("OCUSR")
	ua, ub, uc, ud := id("OCUSR"), id("OCUSR"), id("OCUSR"), id("OCUSR")
	users := []string{admin, customer, cook, grocer, owner, other, ua, ub, uc, ud}
	rest, store, fleet, otherFleet := id("OCRST"), id("OCGRO"), id("OCFLT"), id("OCFLT")
	pa, pb, pc, pd := id("OCDP"), id("OCDP"), id("OCDP"), id("OCDP")
	oOld, oNew, oReady, oHeld, oCOD, oGro, oFleet, oTrip := id("OCORD"), id("OCORD"), id("OCORD"), id("OCORD"), id("OCORD"), id("OCORD"), id("OCORD"), id("OCORD")
	rWarn, rCancel, rStill := id("OCORD"), id("OCORD"), id("OCORD")
	orders := []string{oOld, oNew, oReady, oHeld, oCOD, oGro, oFleet, oTrip, rWarn, rCancel, rStill}

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	var savedRules OrderRules
	var hadRules bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM order_rules WHERE id = 1)`).Scan(&hadRules); err != nil {
		t.Fatal(err)
	}
	var savedCancel, savedNoRider, savedStill *int
	var savedBy *string
	if hadRules {
		if err := pool.QueryRow(ctx, `SELECT cancel_unaccepted_minutes, no_rider_minutes, rider_still_minutes, warn_store_first,
  warn_fleet_first, updated_on, updated_by FROM order_rules WHERE id = 1`).Scan(&savedCancel, &savedNoRider, &savedStill,
			&savedRules.WarnStoreFirst, &savedRules.WarnFleetFirst, &savedRules.UpdatedOn, &savedBy); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		if hadRules {
			_, _ = pool.Exec(bg, `UPDATE order_rules SET cancel_unaccepted_minutes = $1, no_rider_minutes = $2, rider_still_minutes = $3,
  warn_store_first = $4, warn_fleet_first = $5, updated_on = $6, updated_by = $7 WHERE id = 1`, savedCancel, savedNoRider, savedStill,
				savedRules.WarnStoreFirst, savedRules.WarnFleetFirst, savedRules.UpdatedOn, savedBy)
		} else {
			_, _ = pool.Exec(bg, `DELETE FROM order_rules WHERE id = 1`)
		}
		_, _ = pool.Exec(bg, `DELETE FROM partner_actions WHERE partner_id = ANY($1)`, []string{rest, store, fleet})
		_, _ = pool.Exec(bg, `DELETE FROM refunds WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM payments WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM rider_request_log WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_trace_events WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_tasks WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_profiles WHERE id = ANY($1)`, []string{pa, pb, pc, pd})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_vendor_profiles WHERE id = ANY($1)`, []string{fleet, otherFleet})
		_, _ = pool.Exec(bg, `DELETE FROM grocery_profiles WHERE id = $1`, store)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username, fcm_token) VALUES ($1, $1, $1)`, u)
	}
	exec(`UPDATE users SET first_name = 'Asha', last_name = 'K' WHERE id = $1`, customer)
	exec(`INSERT INTO restaurants (id, name, address, created_by) VALUES ($1, 'QA Kitchen', 'Mumbai', $2)`, rest, cook)
	exec(`INSERT INTO grocery_profiles (id, user_id, store_name, owner_name, phone) VALUES ($1, $2, 'QA Mart', 'Owner', '5550010')`, store, grocer)
	exec(`INSERT INTO delivery_vendor_profiles (id, user_id, company_name, phone, invite_code) VALUES
  ($1, $2, 'QA Fleet', '5550011', 'OC-1'), ($3, $4, 'Other Fleet', '5550012', 'OC-2')`, fleet, owner, otherFleet, other)
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, vendor_id, is_active, is_online) VALUES
  ($1, $2, 'Rider A', '1', $9, true, true), ($3, $4, 'Rider B', '2', $9, true, true),
  ($5, $6, 'Rider C', '3', NULL, true, true), ($7, $8, 'Rider D', '4', $9, false, false)`, pa, ua, pb, ub, pc, uc, pd, ud, fleet)
	exec(`UPDATE delivery_profiles SET last_moved_on = localtimestamp - interval '25 minutes' WHERE id = $1`, pa)

	// Orders. A grocery order names its store in outlet_id, not restaurant_id.
	exec(`INSERT INTO orders (id, user_id, restaurant_id, outlet_id, status, total_amount, order_date, delivery_person_id,
  rider_assigned_on, accepted_at, status_changed_on, payment_method) VALUES
  ($1, $9, $10, NULL, 'pending', 100, localtimestamp - interval '20 minutes', NULL, NULL, NULL, NULL, 'card'),
  ($2, $9, $10, NULL, 'pending', 50, localtimestamp - interval '2 minutes', NULL, NULL, NULL, NULL, 'card'),
  ($3, $9, NULL, $11, 'ready', 60, localtimestamp - interval '40 minutes', NULL, NULL, localtimestamp - interval '35 minutes',
       localtimestamp - interval '15 minutes', 'cod'),
  ($4, $9, $10, NULL, 'picked_up', 70, localtimestamp - interval '50 minutes', $12, localtimestamp - interval '30 minutes',
       localtimestamp - interval '45 minutes', localtimestamp - interval '28 minutes', 'card'),
  ($5, $9, $10, NULL, 'preparing', 80, localtimestamp - interval '6 minutes', NULL, NULL, localtimestamp - interval '5 minutes',
       localtimestamp - interval '5 minutes', 'cod'),
  ($6, $9, NULL, $11, 'preparing', 30, localtimestamp - interval '6 minutes', NULL, NULL, localtimestamp - interval '5 minutes',
       localtimestamp - interval '5 minutes', 'card'),
  ($7, $9, $10, NULL, 'picked_up', 60, localtimestamp - interval '30 minutes', $13, localtimestamp - interval '10 minutes',
       localtimestamp - interval '25 minutes', localtimestamp - interval '5 minutes', 'card'),
  ($8, $9, $10, NULL, 'ready', 40, localtimestamp - interval '30 minutes', NULL, NULL, localtimestamp - interval '25 minutes',
       localtimestamp - interval '1 minute', 'cod')`,
		oOld, oNew, oReady, oHeld, oCOD, oGro, oFleet, oTrip, customer, rest, store, ua, ub)
	pay := func(order string, amount float64, cod bool) {
		t.Helper()
		exec(`INSERT INTO payments (id, order_id, user_id, amount, status, amount_captured, is_cod) VALUES ($1, $2, $3, $4, 'captured', $4, $5)`,
			id("OCPAY"), order, customer, amount, cod)
	}
	pay(oOld, 100, false)
	pay(oCOD, 80, true)
	pay(oGro, 30, false)
	pay(oFleet, 60, false)

	// Rules: bad values are refused; no automatic cancel yet.
	for _, bad := range []OrderRules{{NoRiderMinutes: 0, RiderStillMinutes: 15}, {NoRiderMinutes: 10, RiderStillMinutes: 1441},
		{CancelUnacceptedMinutes: new(int), NoRiderMinutes: 10, RiderStillMinutes: 15}} {
		if _, err := repo.SaveRules(ctx, admin, bad); !errors.Is(err, ErrBadRules) {
			t.Errorf("bad rules %+v: %v", bad, err)
		}
	}
	rules, err := repo.SaveRules(ctx, admin, OrderRules{NoRiderMinutes: 10, RiderStillMinutes: 15, WarnStoreFirst: true, WarnFleetFirst: true})
	if err != nil || rules.CancelUnacceptedMinutes != nil || rules.NoRiderMinutes != 10 || rules.UpdatedOn == nil {
		t.Fatalf("save rules: %+v %v", rules, err)
	}

	now, err := repo.WallNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	live := func() LiveOrders {
		t.Helper()
		n, err := repo.WallNow(ctx)
		if err != nil {
			t.Fatal(err)
		}
		v, err := repo.Live(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		if !v.Now.Equal(n) {
			t.Errorf("live now = %v, want %v", v.Now, n)
		}
		return v
	}
	find := func(list []LiveOrder, id string) (LiveOrder, bool) {
		i := slices.IndexFunc(list, func(o LiveOrder) bool { return o.ID == id })
		if i < 0 {
			return LiveOrder{}, false
		}
		return list[i], true
	}

	// What needs Trdin: not accepted after 10 minutes (default when no
	// cancel rule), ready with no rider after 10, a rider still for 15.
	v := live()
	if o, ok := find(v.NotAccepted, oOld); !ok || o.StoreName != "QA Kitchen" || o.StoreType != "restaurant" || o.No != orderNo(oOld) {
		t.Errorf("not accepted: %+v %v", o, ok)
	}
	if _, ok := find(v.NotAccepted, oNew); ok {
		t.Error("an order placed 2 minutes ago is flagged")
	}
	if o, ok := find(v.NoRider, oReady); !ok || o.StoreName != "QA Mart" || o.StoreType != "grocery" {
		t.Errorf("no rider: %+v %v", o, ok)
	}
	if _, ok := find(v.NoRider, oTrip); ok {
		t.Error("an order ready a minute ago is flagged")
	}
	if o, ok := find(v.RiderStill, oHeld); !ok || o.RiderName != "Rider A" || o.FleetName != "QA Fleet" || o.LastMovedOn == nil {
		t.Errorf("rider still: %+v %v", o, ok)
	}
	if _, ok := find(v.RiderStill, oFleet); ok {
		t.Error("a rider given the order 10 minutes ago is flagged")
	}
	if o, ok := find(v.Open, oCOD); !ok || o.Stuck != "" {
		t.Errorf("open order: %+v %v", o, ok)
	}

	// One order.
	oc, err := repo.Order(ctx, oReady, now)
	if err != nil {
		t.Fatal(err)
	}
	if !oc.Can.Assign || !oc.Can.Reoffer || oc.Can.Release || !oc.Can.Cancel || oc.Store.UserID != grocer || oc.Store.ID != store ||
		oc.Customer.Name != "Asha K" || oc.PaidOnline != 0 || oc.Rider != nil || len(oc.History) == 0 || oc.History[0].Kind != "placed" ||
		!oc.Now.Equal(now) {
		t.Errorf("ready order: %+v", oc)
	}
	// The customer app sends the address label as customer_name; it isn't a name.
	exec(`UPDATE users SET first_name = NULL, last_name = NULL WHERE id = $1`, customer)
	exec(`UPDATE orders SET customer_name = 'Home' WHERE id = $1`, oReady)
	if oc2, err := repo.Order(ctx, oReady, now); err != nil || oc2.Customer.Name != "" {
		t.Errorf("customer without a name: %q, %v", oc2.Customer.Name, err)
	}
	exec(`UPDATE users SET first_name = 'Asha', last_name = 'K' WHERE id = $1`, customer)
	if _, err := repo.Order(ctx, "NO-SUCH-ORDER", now); !errors.Is(err, ErrOrderNotFound) {
		t.Errorf("missing order: %v", err)
	}

	// A store asks Trdin for a rider: only its own ready order without one.
	if err := repo.AskForRider(ctx, cook, oReady); !errors.Is(err, ErrNotYourOrder) {
		t.Errorf("another store asks: %v", err)
	}
	if err := repo.AskForRider(ctx, cook, oCOD); !errors.Is(err, ErrOrderNotReady) {
		t.Errorf("asking before ready: %v", err)
	}
	if err := repo.AskForRider(ctx, cook, oHeld); !errors.Is(err, ErrOrderHasRider) {
		t.Errorf("asking with a rider: %v", err)
	}
	for range 2 {
		if err := repo.AskForRider(ctx, grocer, oReady); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.AskForRider(ctx, cook, oTrip); err != nil {
		t.Fatal(err)
	}
	v = live()
	if o, ok := find(v.NoRider, oTrip); !ok || !o.AskedTrdin {
		t.Errorf("asked for a rider shows at once: %+v %v", o, ok)
	}
	oc, _ = repo.Order(ctx, oReady, now)
	if n := countKind(oc.History, "store_asked_rider"); n != 1 || oc.History[len(oc.History)-1].Actor != "grocery" {
		t.Errorf("asked for a rider: %d lines, %+v", n, oc.History)
	}

	// Offer again: riders who skipped it see it again, on top.
	if err := delivery.LogRequest(ctx, ub, oReady, "skipped"); err != nil {
		t.Fatal(err)
	}
	if offered(t, delivery, ub, oReady) >= 0 {
		t.Fatal("a skipped order is still offered")
	}
	if err := repo.Reoffer(ctx, admin, oReady); err != nil {
		t.Fatal(err)
	}
	if i := offered(t, delivery, ub, oReady); i != 0 {
		t.Errorf("offered again at %d, want first", i)
	}
	if err := repo.Reoffer(ctx, admin, oHeld); !errors.Is(err, ErrOrderHasRider) {
		t.Errorf("offer again with a rider: %v", err)
	}
	if err := repo.Reoffer(ctx, admin, oCOD); !errors.Is(err, ErrOrderNotReady) {
		t.Errorf("offer again before ready: %v", err)
	}

	// Give to a rider: not to an inactive rider or one whose fleet Trdin
	// suspended.
	if err := repo.Assign(ctx, admin, oReady, ud); !errors.Is(err, ErrRiderNotAvailable) {
		t.Errorf("inactive rider: %v", err)
	}
	if err := repo.Assign(ctx, admin, oReady, "NO-SUCH-RIDER"); !errors.Is(err, ErrRiderNotAvailable) {
		t.Errorf("unknown rider: %v", err)
	}
	exec(`INSERT INTO partner_actions (id, partner_type, partner_id, action, by_role, by_user, reason)
VALUES ($1, 'fleet', $2, 'suspend', 'trdin', $3, 'test')`, id("PACT"), fleet, admin)
	if err := repo.Assign(ctx, admin, oReady, ua); !errors.Is(err, ErrRiderNotAvailable) {
		t.Errorf("rider of a suspended fleet: %v", err)
	}
	riders, err := repo.OnlineRiders(ctx, oReady)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(riders, func(r OnlineRider) bool { return r.UserID == ua || r.UserID == ud }) ||
		!slices.ContainsFunc(riders, func(r OnlineRider) bool { return r.UserID == uc }) {
		t.Errorf("online riders with the fleet suspended: %+v", riders)
	}
	exec(`DELETE FROM partner_actions WHERE partner_id = $1`, fleet)
	riders, _ = repo.OnlineRiders(ctx, oReady)
	ia := slices.IndexFunc(riders, func(r OnlineRider) bool { return r.UserID == ua })
	ic := slices.IndexFunc(riders, func(r OnlineRider) bool { return r.UserID == uc })
	if ia < 0 || ic < 0 || !riders[ia].OnTrip || riders[ic].OnTrip || ic > ia {
		t.Errorf("free riders first: %+v", riders)
	}
	pushes.to(uc)
	if err := repo.Assign(ctx, admin, oReady, uc); err != nil {
		t.Fatal(err)
	}
	if got := pushes.to(uc); len(got) != 1 || !strings.Contains(got[0], orderNo(oReady)) {
		t.Errorf("rider told: %v", got)
	}
	if err := repo.Assign(ctx, admin, oReady, ub); !errors.Is(err, ErrOrderHasRider) {
		t.Errorf("assign twice: %v", err)
	}
	oc, _ = repo.Order(ctx, oReady, now)
	if oc.Rider == nil || oc.Rider.Name != "Rider C" || oc.AskedTrdin || oc.Can.Assign || !oc.Can.Release {
		t.Errorf("after assign: %+v", oc)
	}
	// The rider Trdin gave it to may move it on.
	if _, _, isRider, err := NewStorefrontRepository(pool).OrderActor(ctx, oReady, uc); err != nil || !isRider {
		t.Errorf("assigned rider can't update the order: %v %v", isRider, err)
	}

	// Trdin takes it off: back to ready, offered to others but not to them.
	if err := repo.Release(ctx, admin, oReady); err != nil {
		t.Fatal(err)
	}
	if offered(t, delivery, uc, oReady) >= 0 || offered(t, delivery, ub, oReady) < 0 {
		t.Error("released order: offered to the wrong riders")
	}
	if _, _, isRider, _ := NewStorefrontRepository(pool).OrderActor(ctx, oReady, uc); isRider {
		t.Error("the rider it was taken off can still update it")
	}
	if err := repo.Release(ctx, admin, oReady); !errors.Is(err, ErrOrderNoRider) {
		t.Errorf("release with no rider: %v", err)
	}
	// A picked-up order goes back to ready; the rider and their fleet owner
	// are told; the history says Trdin did it, once.
	pushes.to(ua)
	pushes.to(owner)
	if err := repo.Release(ctx, admin, oHeld); err != nil {
		t.Fatal(err)
	}
	oc, _ = repo.Order(ctx, oHeld, now)
	if oc.Status != "ready" || oc.RiderID != "" || oc.Rider != nil {
		t.Errorf("released picked-up order: %+v", oc.LiveOrder)
	}
	if n := countKind(oc.History, "trdin_released"); n != 1 || countKind(oc.History, "ready") != 0 {
		t.Errorf("history after release: %+v", oc.History)
	}
	if len(pushes.to(ua)) != 1 || len(pushes.to(owner)) != 1 {
		t.Error("rider and fleet owner not told")
	}

	// The fleet takes the order off its own rider.
	if err := repo.Assign(ctx, admin, oHeld, ua); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.FleetRelease(ctx, other, pa); !errors.Is(err, ErrNotYourRider) {
		t.Errorf("another fleet: %v", err)
	}
	got, err := repo.FleetRelease(ctx, owner, pa)
	if err != nil || got != oHeld {
		t.Fatalf("fleet release: %q %v", got, err)
	}
	if _, err := repo.FleetRelease(ctx, owner, pa); !errors.Is(err, ErrOrderNoRider) {
		t.Errorf("fleet release with no order: %v", err)
	}
	oc, _ = repo.Order(ctx, oHeld, now)
	if n := countKind(oc.History, "fleet_released"); n != 1 {
		t.Errorf("fleet release history: %+v", oc.History)
	}

	// A rider's step is one line in the history, by the rider.
	if ok, err := delivery.ClaimOrder(ctx, oTrip, uc); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	var stamped bool
	if err := pool.QueryRow(ctx, `SELECT rider_assigned_on IS NOT NULL FROM orders WHERE id = $1`, oTrip).Scan(&stamped); err != nil || !stamped {
		t.Errorf("claim doesn't stamp when the rider took it: %v", err)
	}
	if _, _, isRider, _ := NewStorefrontRepository(pool).OrderActor(ctx, oTrip, uc); !isRider {
		t.Error("a rider who claimed the order can't update it")
	}
	if err := NewStorefrontRepository(pool).UpdateOrderStatus(ctx, oTrip, "", "picked_up"); err != nil {
		t.Fatal(err)
	}
	oc, _ = repo.Order(ctx, oTrip, now)
	if i := slices.IndexFunc(oc.History, func(e OrderEvent) bool { return e.Kind == "picked_up" }); i < 0 ||
		countKind(oc.History, "picked_up") != 1 || oc.History[i].Actor != "delivery_partner" || countKind(oc.History, "rider_accepted") != 1 {
		t.Errorf("rider steps in history: %+v", oc.History)
	}

	// Cancel and refund.
	payout := NewAnalyticsRepository(pool)
	before, err := payout.PayoutSummary(ctx, "restaurant", cook)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Cancel(ctx, admin, oOld, CancelInput{Reason: "nope"}); !errors.Is(err, ErrBadCancel) {
		t.Errorf("no reason: %v", err)
	}
	for _, bad := range []CancelInput{
		{Reason: "store_cannot_make", Refund: "part", Amount: 150, Payer: "store"},
		{Reason: "store_cannot_make", Refund: "part", Amount: 0, Payer: "store"},
		{Reason: "store_cannot_make", Refund: "", Payer: "store"},
		{Reason: "store_cannot_make", Refund: "full", Payer: ""},
		{Reason: "store_cannot_make", Refund: "full", Payer: "fleet"}, // no rider on it
		{Reason: "other", Refund: "full", Payer: "trdin", Message: strings.Repeat("x", 501)},
	} {
		if err := repo.Cancel(ctx, admin, oOld, bad); !errors.Is(err, ErrBadCancel) {
			t.Errorf("bad cancel %+v: %v", bad, err)
		}
	}
	pushes.to(customer)
	if err := repo.Cancel(ctx, admin, oOld, CancelInput{Reason: "store_cannot_make", Refund: "part", Amount: 40, Payer: "store",
		Message: " Sorry, the kitchen closed. "}); err != nil {
		t.Fatal(err)
	}
	if got := pushes.to(customer); len(got) != 1 || !strings.Contains(got[0], "Sorry, the kitchen closed.") {
		t.Errorf("customer told: %v", got)
	}
	if len(pushes.to(cook)) != 1 {
		t.Error("store not told")
	}
	oc, _ = repo.Order(ctx, oOld, now)
	if oc.Status != "cancelled" || oc.RefundAmount != 40 || oc.RefundPaidBy != "restaurant" || oc.CancelReason != "store_cannot_make" ||
		oc.Can.Cancel || countKind(oc.History, "trdin_cancelled") != 1 || countKind(oc.History, "cancelled") != 0 {
		t.Errorf("cancelled order: %+v", oc)
	}
	var refunded float64
	var payer string
	if err := pool.QueryRow(ctx, `SELECT (SELECT sum(amount)::float8 FROM refunds WHERE order_id = $1), refund_payer_id FROM orders WHERE id = $1`,
		oOld).Scan(&refunded, &payer); err != nil || refunded != 40 || payer != rest {
		t.Errorf("refund row %v payer %q: %v", refunded, payer, err)
	}
	after, err := payout.PayoutSummary(ctx, "restaurant", cook)
	if err != nil || math.Abs((before.Amount-after.Amount)-40) > 0.001 {
		t.Errorf("store payout: %.2f -> %.2f (%v), want 40 less", before.Amount, after.Amount, err)
	}
	if oc.PaidOnline != 60 {
		t.Errorf("paid online after a 40 refund of 100 = %v", oc.PaidOnline)
	}
	if err := repo.Cancel(ctx, admin, oOld, CancelInput{Reason: "other"}); !errors.Is(err, ErrOrderClosed) {
		t.Errorf("cancel twice: %v", err)
	}
	// Cash on delivery: nothing to refund, whatever the form says.
	if err := repo.Cancel(ctx, admin, oCOD, CancelInput{Reason: "customer_asked", Refund: "full", Payer: "store"}); err != nil {
		t.Fatal(err)
	}
	oc, _ = repo.Order(ctx, oCOD, now)
	if oc.RefundAmount != 0 || oc.RefundPaidBy != "" || oc.PaidOnline != 0 {
		t.Errorf("COD cancel: %+v", oc)
	}
	// A grocery store pays from its own payout. 10 of its 30 was already
	// given back on a complaint, so the full refund is 20.
	exec(`INSERT INTO refunds (id, user_id, amount, reason, status, order_id) VALUES ($1, $2, 10, 'Complaint', 'approved', $3)`,
		id("RFND"), customer, oGro)
	if err := repo.Cancel(ctx, admin, oGro, CancelInput{Reason: "store_cannot_make", Refund: "part", Amount: 25, Payer: "store"}); !errors.Is(err, ErrBadCancel) {
		t.Errorf("refund more than is left: %v", err)
	}
	if err := repo.Cancel(ctx, admin, oGro, CancelInput{Reason: "store_cannot_make", Refund: "full", Payer: "store"}); err != nil {
		t.Fatal(err)
	}
	if oc, _ = repo.Order(ctx, oGro, now); oc.RefundAmount != 20 {
		t.Errorf("full refund after a complaint refund = %v, want 20", oc.RefundAmount)
	}
	if err := pool.QueryRow(ctx, `SELECT refund_paid_by || ':' || refund_payer_id FROM orders WHERE id = $1`, oGro).Scan(&payer); err != nil ||
		payer != "grocery:"+store {
		t.Errorf("grocery refund payer %q: %v", payer, err)
	}
	// The rider's fleet pays.
	fleets := NewDeliveryVendorRepository(pool)
	fBefore, err := fleets.GetFleetPayoutSummary(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Cancel(ctx, admin, oFleet, CancelInput{Reason: "rider_problem", Refund: "full", Payer: "fleet"}); err != nil {
		t.Fatal(err)
	}
	fAfter, err := fleets.GetFleetPayoutSummary(ctx, owner)
	if err != nil || fAfter.Refunds-fBefore.Refunds != 60 || math.Abs((fBefore.Amount-fAfter.Amount)-60) > 0.001 {
		t.Errorf("fleet payout: %+v -> %+v (%v)", fBefore, fAfter, err)
	}
	// Held payouts.
	if after.Status == "on_hold" || fAfter.Status == "on_hold" {
		t.Error("on hold before any hold")
	}
	exec(`INSERT INTO partner_actions (id, partner_type, partner_id, action, by_role, by_user, reason) VALUES
  ($1, 'restaurant', $2, 'hold_payouts', 'trdin', $4, 'test'), ($3, 'fleet', $5, 'hold_payouts', 'trdin', $4, 'test')`,
		id("PACT"), rest, id("PACT"), admin, fleet)
	if s, _ := payout.PayoutSummary(ctx, "restaurant", cook); s.Status != "on_hold" {
		t.Errorf("store payout held: %+v", s)
	}
	if s, _ := fleets.GetFleetPayoutSummary(ctx, owner); s.Status != "on_hold" {
		t.Errorf("fleet payout held: %+v", s)
	}
	exec(`UPDATE partner_actions SET lifted_on = localtimestamp WHERE partner_id = ANY($1)`, []string{rest, fleet})
	if s, _ := payout.PayoutSummary(ctx, "restaurant", cook); s.Status == "on_hold" {
		t.Errorf("lifted hold still holds: %+v", s)
	}

	// Rider location: the first fix and real moves count; GPS jitter doesn't.
	const longAgo = "2000-01-01 00:00:00"
	moved := func() string {
		var v *string
		if err := pool.QueryRow(ctx, `SELECT last_moved_on::text FROM delivery_profiles WHERE id = $1`, pc).Scan(&v); err != nil {
			t.Fatal(err)
		}
		if v == nil {
			return ""
		}
		return *v
	}
	exec(`UPDATE delivery_profiles SET current_lat = NULL, current_lng = NULL, last_moved_on = NULL WHERE id = $1`, pc)
	if err := delivery.UpdateLocation(ctx, uc, 19.0760, 72.8777); err != nil {
		t.Fatal(err)
	}
	if moved() == "" {
		t.Fatal("first fix not stamped")
	}
	exec(`UPDATE delivery_profiles SET last_moved_on = '2000-01-01' WHERE id = $1`, pc)
	if err := delivery.UpdateLocation(ctx, uc, 19.0761, 72.8777); err != nil { // about 11 m
		t.Fatal(err)
	}
	if m := moved(); m != longAgo {
		t.Errorf("an 11 m drift counted as a move: %q", m)
	}
	if err := delivery.UpdateLocation(ctx, uc, 19.0770, 72.8777); err != nil { // about 110 m
		t.Fatal(err)
	}
	if m := moved(); m == longAgo || m == "" {
		t.Error("a 110 m move not counted")
	}

	// The rules runner, limited to its own orders.
	exec(`INSERT INTO orders (id, user_id, restaurant_id, status, total_amount, order_date, delivery_person_id, rider_assigned_on,
  accepted_at, status_changed_on) VALUES
  ($1, $4, $5, 'pending', 20, localtimestamp - interval '6 minutes', NULL, NULL, NULL, NULL),
  ($2, $4, $5, 'pending', 50, localtimestamp - interval '12 minutes', NULL, NULL, NULL, NULL),
  ($3, $4, $5, 'picked_up', 30, localtimestamp - interval '40 minutes', $6, localtimestamp - interval '20 minutes',
       localtimestamp - interval '35 minutes', localtimestamp - interval '20 minutes')`, rWarn, rCancel, rStill, customer, rest, ub)
	exec(`UPDATE delivery_profiles SET last_moved_on = localtimestamp - interval '20 minutes' WHERE id = $1`, pb)
	pay(rCancel, 50, false)
	ten := 10
	if _, err := repo.SaveRules(ctx, admin, OrderRules{CancelUnacceptedMinutes: &ten, NoRiderMinutes: 10, RiderStillMinutes: 15,
		WarnStoreFirst: true, WarnFleetFirst: true}); err != nil {
		t.Fatal(err)
	}
	repo.only = []string{rWarn, rCancel, rStill}
	pushes.to(cook)
	pushes.to(owner)
	pushes.to(customer)
	if err := repo.RunRules(ctx); err != nil {
		t.Fatal(err)
	}
	status := func(id string) (st string, warned bool) {
		if err := pool.QueryRow(ctx, `SELECT status, store_warned_on IS NOT NULL OR fleet_warned_on IS NOT NULL FROM orders WHERE id = $1`, id).
			Scan(&st, &warned); err != nil {
			t.Fatal(err)
		}
		return
	}
	if st, w := status(rWarn); st != "pending" || !w {
		t.Errorf("store warned at half the time: %s %v", st, w)
	}
	if st, w := status(rCancel); st != "cancelled" || !w {
		t.Errorf("not accepted in time: %s %v", st, w)
	}
	oc, _ = repo.Order(ctx, rCancel, now)
	if oc.RefundAmount != 50 || oc.RefundPaidBy != "trdin" || oc.CancelReason != "store_not_accepted" || countKind(oc.History, "rule_cancelled") != 1 {
		t.Errorf("auto-cancelled: %+v", oc)
	}
	if _, w := status(rStill); !w {
		t.Error("fleet not told about a still rider")
	}
	if got := pushes.to(cook); len(got) != 3 { // warned twice (both orders), told of the cancel
		t.Errorf("store told: %v", got)
	}
	if got := pushes.to(owner); len(got) != 1 || !strings.Contains(got[0], "Rider B") {
		t.Errorf("fleet told: %v", got)
	}
	if len(pushes.to(customer)) != 1 {
		t.Error("customer not told of the cancel")
	}
	// Running again tells nobody twice.
	if err := repo.RunRules(ctx); err != nil {
		t.Fatal(err)
	}
	if len(pushes.to(cook)) != 0 || len(pushes.to(owner)) != 0 {
		t.Error("told twice")
	}
	// Told 10 minutes ago and the rider moved 3 minutes ago: nobody is told.
	exec(`UPDATE orders SET fleet_warned_on = localtimestamp - interval '10 minutes' WHERE id = $1`, rStill)
	exec(`UPDATE delivery_profiles SET last_moved_on = localtimestamp - interval '3 minutes' WHERE id = $1`, pb)
	if err := repo.RunRules(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pushes.to(owner); len(got) != 0 {
		t.Errorf("fleet told though the rider is moving: %v", got)
	}
	// Told 10 minutes ago; the rider moved after that, then stood still
	// again for 9 minutes: the fleet is told again.
	exec(`UPDATE orders SET fleet_warned_on = localtimestamp - interval '10 minutes' WHERE id = $1`, rStill)
	exec(`UPDATE delivery_profiles SET last_moved_on = localtimestamp - interval '9 minutes' WHERE id = $1`, pb)
	if err := repo.RunRules(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pushes.to(owner); len(got) != 1 {
		t.Errorf("fleet told after the rider stopped again: %v", got)
	}
	// Turning the cancel rule off stops automatic cancels.
	exec(`UPDATE orders SET status = 'pending', cancel_reason = NULL WHERE id = $1`, rWarn)
	exec(`UPDATE orders SET order_date = localtimestamp - interval '30 minutes' WHERE id = $1`, rWarn)
	if _, err := repo.SaveRules(ctx, admin, OrderRules{NoRiderMinutes: 10, RiderStillMinutes: 15}); err != nil {
		t.Fatal(err)
	}
	if err := repo.RunRules(ctx); err != nil {
		t.Fatal(err)
	}
	if st, _ := status(rWarn); st != "pending" {
		t.Errorf("cancelled with the rule off: %s", st)
	}
}

func countKind(h []OrderEvent, kind string) int {
	n := 0
	for _, e := range h {
		if e.Kind == kind {
			n++
		}
	}
	return n
}

// offered is where order is in rider's available orders, or -1.
func offered(t *testing.T, d *DeliveryRepository, rider, order string) int {
	t.Helper()
	list, err := d.GetAvailableOrders(context.Background(), rider)
	if err != nil {
		t.Fatal(err)
	}
	return slices.IndexFunc(list, func(x models.DeliveryTask) bool { return x.OrderID == order })
}
