package repository

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// Trdin acts on any partner (warn, suspend, stop orders, hold payouts,
// remove a rider from a fleet); timed actions end by themselves; partners
// see notices, acknowledge warnings and appeal once; Trdin decides. A fleet
// suspends and reinstates its riders within Trdin's decisions, and what's in
// force stops checkout, going online and taking orders.
func TestPartnerActions(t *testing.T) {
	pool := testDB(t)
	repo := NewPartnerActionsRepository(pool)
	orders := NewOrderControlRepository(pool)
	online := NewDeliveryAnalyticsRepository(pool)
	ctx := context.Background()
	pushes := capturePushes(t)

	id := func(p string) string { return GetIdToRecord(p) }
	admin, customer, cook, grocer, owner, other := id("PTUSR"), id("PTUSR"), id("PTUSR"), id("PTUSR"), id("PTUSR"), id("PTUSR")
	ua, ub, uc, ue := id("PTUSR"), id("PTUSR"), id("PTUSR"), id("PTUSR")
	users := []string{admin, customer, cook, grocer, owner, other, ua, ub, uc, ue}
	rest, store, fleet, otherFleet := id("PTRST"), id("PTGRO"), id("PTFLT"), id("PTFLT")
	pa, pb, pc, pe := id("PTDP"), id("PTDP"), id("PTDP"), id("PTDP")
	oA, oB := id("PTORD"), id("PTORD")
	dish := id("PTPRD")
	partners := []string{rest, store, fleet, otherFleet, pa, pb, pc, pe}

	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM partner_actions WHERE partner_id = ANY($1)`, partners)
		_, _ = pool.Exec(bg, `DELETE FROM partner_suspensions WHERE partner_id = ANY($1)`, partners)
		_, _ = pool.Exec(bg, `DELETE FROM rider_online_sessions WHERE rider_id = ANY($1)`, []string{ua, ub, uc, ue})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_shift_bookings WHERE delivery_person_id = ANY($1)`, []string{pa, pb, pc, pe})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_shifts WHERE created_by = $1`, admin)
		_, _ = pool.Exec(bg, `DELETE FROM cart_items WHERE user_id = $1`, customer)
		_, _ = pool.Exec(bg, `DELETE FROM payments WHERE user_id = $1`, customer)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_trace_events WHERE order_id IN (SELECT id FROM orders WHERE user_id = $1)`, customer)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE user_id = $1`, customer)
		_, _ = pool.Exec(bg, `DELETE FROM food_products WHERE id = $1`, dish)
		_, _ = pool.Exec(bg, `DELETE FROM rider_request_log WHERE order_id = ANY($1)`, []string{oA, oB})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_trace_events WHERE order_id = ANY($1)`, []string{oA, oB})
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, []string{oA, oB})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_profiles WHERE id = ANY($1)`, []string{pa, pb, pc, pe})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_vendor_profiles WHERE id = ANY($1)`, []string{fleet, otherFleet})
		_, _ = pool.Exec(bg, `DELETE FROM grocery_profiles WHERE id = $1`, store)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username, fcm_token) VALUES ($1, $1, $1)`, u)
	}
	exec(`UPDATE users SET first_name = 'Trdin', last_name = 'Admin' WHERE id = $1`, admin)
	exec(`INSERT INTO restaurants (id, name, address, created_by, is_active) VALUES ($1, 'QA Kitchen', 'Mumbai', $2, true)`, rest, cook)
	exec(`INSERT INTO grocery_profiles (id, user_id, store_name, owner_name, phone, is_active) VALUES ($1, $2, 'QA Mart', 'Owner', '5550020', true)`, store, grocer)
	exec(`INSERT INTO delivery_vendor_profiles (id, user_id, company_name, phone, invite_code, is_active) VALUES
  ($1, $2, 'QA Fleet', '5550021', 'PT-1', true), ($3, $4, 'Other Fleet', '5550022', 'PT-2', true)`, fleet, owner, otherFleet, other)
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, vendor_id, is_active, is_online, kyc_status) VALUES
  ($1, $2, 'Rider A', '1', $9, true, true, 'verified'), ($3, $4, 'Rider B', '2', $9, true, true, 'verified'),
  ($5, $6, 'Rider C', '3', $9, false, false, 'verified'), ($7, $8, 'Rider E', '4', NULL, true, false, 'verified')`,
		pa, ua, pb, ub, pc, uc, pe, ue, fleet)
	exec(`INSERT INTO food_products (id, name, type, price, kind, restaurant_id, created_by, is_active) VALUES ($1, 'QA Dal', 'veg', 10, 'food', $2, $3, true)`,
		dish, rest, cook)
	exec(`INSERT INTO orders (id, user_id, restaurant_id, status, total_amount, delivery_person_id, rider_assigned_on) VALUES
  ($1, $3, $4, 'picked_up', 50, $5, localtimestamp), ($2, $3, $4, 'ready', 40, $6, localtimestamp)`, oA, oB, customer, rest, ua, ub)

	act := func(typ, pid string, in ActInput) PartnerAction {
		t.Helper()
		a, err := repo.Act(ctx, admin, typ, pid, in)
		if err != nil {
			t.Fatalf("%s %s: %v", in.Action, typ, err)
		}
		return a
	}
	notices := func(user string) []PartnerAction {
		t.Helper()
		list, err := repo.Notices(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	isActive := func(table, pid string) bool {
		t.Helper()
		var on bool
		if err := pool.QueryRow(ctx, `SELECT is_active FROM `+table+` WHERE id = $1`, pid).Scan(&on); err != nil {
			t.Fatal(err)
		}
		return on
	}

	// Admin's page for one partner: profile, numbers and history.
	oDone := id("PTORD")
	exec(`INSERT INTO orders (id, user_id, restaurant_id, status, total_amount, delivery_person_id, actual_delivery_time) VALUES
  ($1, $2, $3, 'delivered', 30, $4, localtimestamp)`, oDone, customer, rest, ua)
	cmp := id("PTCMP")
	exec(`INSERT INTO complaints (id, order_id, user_id, complaint_type, description, status) VALUES ($1, $2, $3, 'delivery_delay', 'late', 'escalated')`,
		cmp, oDone, customer)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM complaints WHERE id = $1`, cmp) })
	if c, err := repo.Control(ctx, "rider", pa); err != nil || c.Partner.Name != "Rider A" || c.Partner.FleetID != fleet ||
		c.Partner.FleetName != "QA Fleet" || !c.Partner.Online || !c.Partner.Active || c.Partner.TripsWeek != 1 ||
		c.Partner.Complaints != 1 || c.Partner.Payout != nil || len(c.History) != 0 {
		t.Errorf("rider page: %+v, %v", c, err)
	}
	if c, err := repo.Control(ctx, "fleet", fleet); err != nil || c.Partner.Name != "QA Fleet" || c.Partner.Riders != 2 ||
		c.Partner.TripsWeek != 1 || c.Partner.Complaints != 1 || c.Partner.Payout == nil || c.Partner.RewardsOn {
		t.Errorf("fleet page: %+v, %v", c, err)
	}
	if c, err := repo.Control(ctx, "grocery", store); err != nil || c.Partner.Name != "QA Mart" || c.Partner.Payout != nil {
		t.Errorf("store page: %+v, %v", c, err)
	}
	if _, err := repo.Control(ctx, "rider", "NO-SUCH"); !errors.Is(err, ErrPartnerNotFound) {
		t.Errorf("missing rider page: %v", err)
	}
	if _, err := repo.Control(ctx, "shop", rest); !errors.Is(err, ErrBadAction) {
		t.Errorf("unknown type page: %v", err)
	}
	listed := func() map[string]PartnerListItem {
		t.Helper()
		list, err := repo.Partners(ctx)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]PartnerListItem{}
		for _, p := range list {
			if slices.Contains(partners, p.ID) {
				m[p.Type+":"+p.ID] = p
			}
		}
		return m
	}
	if m := listed(); len(m) != len(partners) || m["fleet:"+fleet].Riders != 2 || m["rider:"+pa].Fleet != "QA Fleet" || m["rider:"+pa].FleetID != fleet ||
		m["rider:"+pa].Status != "active" || m["rider:"+pc].Status != "inactive" || m["grocery:"+store].Status != "active" {
		t.Errorf("partners list: %+v", m)
	}

	// Bad forms.
	for _, c := range []struct {
		typ, pid string
		in       ActInput
		want     error
	}{
		{"fleet", fleet, ActInput{Action: "stop_orders", Reason: "x"}, ErrBadAction},
		{"restaurant", rest, ActInput{Action: "remove_from_fleet", Reason: "x"}, ErrBadAction},
		{"restaurant", rest, ActInput{Action: "warn", Reason: "  "}, ErrBadAction},
		{"restaurant", rest, ActInput{Action: "suspend", Reason: "x", Days: 400}, ErrBadAction},
		{"restaurant", rest, ActInput{Action: "suspend", Reason: "x", Days: -1}, ErrBadAction},
		{"shop", rest, ActInput{Action: "warn", Reason: "x"}, ErrBadAction},
		{"restaurant", "NO-SUCH", ActInput{Action: "warn", Reason: "x"}, ErrPartnerNotFound},
		{"rider", pe, ActInput{Action: "remove_from_fleet", Reason: "x"}, ErrBadAction}, // no fleet
	} {
		if _, err := repo.Act(ctx, admin, c.typ, c.pid, c.in); !errors.Is(err, c.want) {
			t.Errorf("%s %s %+v: %v, want %v", c.typ, c.pid, c.in, err, c.want)
		}
	}

	// A restaurant's new orders stopped: hidden from customers, checkout
	// refused; the owner is told; the note for Trdin stays private.
	stop := act("restaurant", rest, ActInput{Action: "stop_orders", Reason: "Too many late orders", Note: "seen by Trdin only"})
	if !stop.Live || stop.ByRole != "trdin" || stop.ByName != "Trdin Admin" || stop.EndsOn != nil || stop.Note != "seen by Trdin only" {
		t.Errorf("stop orders: %+v", stop)
	}
	if st := listed()["restaurant:"+rest].Status; st != "stopped" {
		t.Errorf("stopped store listed as %q", st)
	}
	if got := pushes.to(cook); len(got) != 1 || !strings.Contains(got[0], "Too many late orders") {
		t.Errorf("owner told: %v", got)
	}
	if _, err := repo.Act(ctx, admin, "restaurant", rest, ActInput{Action: "stop_orders", Reason: "again"}); !errors.Is(err, ErrActionLive) {
		t.Errorf("stop twice: %v", err)
	}
	if ok, err := SellerTakingOrders(ctx, pool, rest); err != nil || ok {
		t.Errorf("stopped store takes orders: %v %v", ok, err)
	}
	if list, err := NewStorefrontRepository(pool).GetRestaurants(ctx); err != nil ||
		slices.ContainsFunc(list, func(m map[string]any) bool { return m["id"] == rest }) {
		t.Errorf("stopped restaurant listed: %v", err)
	}
	sf := NewStorefrontRepository(pool)
	if _, err := sf.AddCartItem(ctx, customer, "food", dish, "", 1, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := sf.Checkout(ctx, customer, map[string]any{"cart_type": "food", "delivery_address": "Test street"}); !errors.Is(err, ErrStoreNotAvailable) {
		t.Errorf("checkout from a stopped store: %v", err)
	}
	n := notices(cook)
	if len(n) != 1 || n[0].ID != stop.ID || n[0].Note != "" {
		t.Errorf("owner's notices: %+v", n)
	}
	if h, err := repo.History(ctx, "restaurant", rest); err != nil || len(h) != 1 || h[0].Note == "" {
		t.Errorf("Trdin's history: %+v %v", h, err)
	}

	// Appeal once; only the owner; Trdin keeps it.
	if err := repo.Appeal(ctx, cook, stop.ID, "  "); !errors.Is(err, ErrBadAction) {
		t.Errorf("empty appeal: %v", err)
	}
	if err := repo.Appeal(ctx, grocer, stop.ID, "not mine"); !errors.Is(err, ErrActionNotFound) {
		t.Errorf("someone else's appeal: %v", err)
	}
	if err := repo.Appeal(ctx, cook, stop.ID, "We hired more cooks"); err != nil {
		t.Fatal(err)
	}
	if err := repo.Appeal(ctx, cook, stop.ID, "again"); !errors.Is(err, ErrAlreadyAppealed) {
		t.Errorf("second appeal: %v", err)
	}
	appeals, err := repo.Appeals(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(appeals, func(a PartnerAction) bool { return a.ID == stop.ID }); i < 0 ||
		appeals[i].PartnerName != "QA Kitchen" || appeals[i].Appeal != "We hired more cooks" {
		t.Errorf("appeals: %+v", appeals)
	}
	if err := repo.DecideAppeal(ctx, admin, stop.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := repo.DecideAppeal(ctx, admin, stop.ID, true); !errors.Is(err, ErrNoAppeal) {
		t.Errorf("decide twice: %v", err)
	}
	if got := pushes.to(cook); len(got) != 1 || !strings.Contains(got[0], "turned down") {
		t.Errorf("owner told of the decision: %v", got)
	}
	if n := notices(cook); len(n) != 1 || n[0].AppealDecision != "kept" {
		t.Errorf("kept stop still shows: %+v", n)
	}
	// Trdin lifts it.
	if err := repo.Lift(ctx, admin, stop.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.Lift(ctx, admin, stop.ID); !errors.Is(err, ErrActionClosed) {
		t.Errorf("lift twice: %v", err)
	}
	if ok, _ := SellerTakingOrders(ctx, pool, rest); !ok || len(notices(cook)) != 0 {
		t.Error("lifted stop still stops orders")
	}
	if _, err := sf.Checkout(ctx, customer, map[string]any{"cart_type": "food", "delivery_address": "Test street"}); errors.Is(err, ErrStoreNotAvailable) {
		t.Errorf("checkout after the stop was lifted: %v", err)
	}

	// A timed suspension switches the store off and ends by itself.
	susp := act("restaurant", rest, ActInput{Action: "suspend", Reason: "Hygiene check", Days: 3})
	if now, _ := repo.WallNow(ctx); susp.EndsOn == nil || susp.EndsOn.Sub(now) < 71*time.Hour || susp.EndsOn.Sub(now) > 73*time.Hour {
		t.Errorf("3-day suspension ends %v", susp.EndsOn)
	}
	if isActive("restaurants", rest) {
		t.Error("suspended restaurant still on")
	}
	if ok, _ := SellerTakingOrders(ctx, pool, rest); ok {
		t.Error("suspended store takes orders")
	}
	exec(`UPDATE partner_actions SET ends_on = localtimestamp - interval '1 minute' WHERE id = $1`, susp.ID)
	if err := orders.liftEnded(ctx); err != nil {
		t.Fatal(err)
	}
	if a, _ := repo.action(ctx, susp.ID); a.LiftReason != "ended" || a.Live || !isActive("restaurants", rest) {
		t.Errorf("ended suspension: %+v, on=%v", a, isActive("restaurants", rest))
	}
	var open int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM partner_suspensions WHERE partner_id = $1 AND reinstated_on IS NULL`, rest).Scan(&open); err != nil || open != 0 {
		t.Errorf("old suspension record left open: %d %v", open, err)
	}

	// Grocery: payouts held; a warning until acknowledged; a warning can't
	// be appealed once acknowledged.
	hold := act("grocery", store, ActInput{Action: "hold_payouts", Reason: "Unpaid refunds"})
	if held, err := PayoutsHeld(ctx, pool, "grocery", store); err != nil || !held {
		t.Errorf("payouts held: %v %v", held, err)
	}
	if st := listed()["grocery:"+store].Status; st != "on_hold" {
		t.Errorf("held store listed as %q", st)
	}
	warn := act("grocery", store, ActInput{Action: "warn", Reason: "Expired items sold"})
	if n := notices(grocer); len(n) != 2 {
		t.Errorf("grocer's notices: %+v", n)
	}
	if err := repo.Acknowledge(ctx, grocer, hold.ID); !errors.Is(err, ErrBadAction) {
		t.Errorf("acknowledge a hold: %v", err)
	}
	if err := repo.Acknowledge(ctx, cook, warn.ID); !errors.Is(err, ErrActionNotFound) {
		t.Errorf("acknowledge someone else's: %v", err)
	}
	if err := repo.Acknowledge(ctx, grocer, warn.ID); err != nil {
		t.Fatal(err)
	}
	if n := notices(grocer); len(n) != 1 || n[0].ID != hold.ID {
		t.Errorf("after acknowledging: %+v", n)
	}
	if err := repo.Appeal(ctx, grocer, warn.ID, "unfair"); !errors.Is(err, ErrNotAppealable) {
		t.Errorf("appeal an acknowledged warning: %v", err)
	}

	// A suspended fleet: its riders go offline, can't go online or take
	// orders, and see why on Home.
	fs := act("fleet", fleet, ActInput{Action: "suspend", Reason: "KYC lapsed"})
	if st := listed()["fleet:"+fleet].Status; st != "suspended" {
		t.Errorf("suspended fleet listed as %q", st)
	}
	var anyOnline bool
	if err := pool.QueryRow(ctx, `SELECT bool_or(is_online) FROM delivery_profiles WHERE vendor_id = $1`, fleet).Scan(&anyOnline); err != nil || anyOnline {
		t.Errorf("fleet's riders still online: %v %v", anyOnline, err)
	}
	if err := online.SetOnline(ctx, ua, true); !errors.Is(err, ErrFleetSuspended) {
		t.Errorf("rider of a suspended fleet goes online: %v", err)
	}
	if blocked, _ := RiderFleetSuspended(ctx, pool, ua); !blocked {
		t.Error("claim not blocked")
	}
	if n := notices(ua); len(n) != 1 || n[0].Action != "fleet_suspended" || n[0].Reason != "" {
		t.Errorf("rider's notice of the fleet: %+v", n)
	}
	if err := repo.Lift(ctx, admin, fs.ID); err != nil {
		t.Fatal(err)
	}
	if err := online.SetOnline(ctx, ua, true); err != nil {
		t.Errorf("online after the fleet's suspension lifted: %v", err)
	}

	// Trdin suspends a rider holding an order: it is taken off them.
	pushes.to(ua)
	rs := act("rider", pa, ActInput{Action: "suspend", Reason: "Rude to customers"})
	var status string
	var rider *string
	if err := pool.QueryRow(ctx, `SELECT status, delivery_person_id FROM orders WHERE id = $1`, oA).Scan(&status, &rider); err != nil ||
		status != "ready" || rider != nil {
		t.Errorf("suspended rider's order: %s %v %v", status, rider, err)
	}
	if isActive("delivery_profiles", pa) {
		t.Error("suspended rider still on")
	}
	if err := online.SetOnline(ctx, ua, true); !errors.Is(err, ErrRiderSuspended) {
		t.Errorf("suspended rider goes online: %v", err)
	}
	if got := pushes.to(ua); len(got) != 2 { // order taken off, suspended
		t.Errorf("rider told: %v", got)
	}
	// The fleet can't undo Trdin's suspension.
	if err := repo.FleetReinstateRider(ctx, owner, pa); !errors.Is(err, ErrTrdinDecision) {
		t.Errorf("fleet lifts Trdin's suspension: %v", err)
	}
	// The rider appeals and Trdin reinstates them; the fleet then can't
	// suspend them again.
	if err := repo.Appeal(ctx, ua, rs.ID, "It was a misunderstanding"); err != nil {
		t.Fatal(err)
	}
	if err := repo.DecideAppeal(ctx, admin, rs.ID, true); err != nil {
		t.Fatal(err)
	}
	if a, _ := repo.action(ctx, rs.ID); a.LiftReason != "appeal" || a.AppealDecision != "reinstated" || !isActive("delivery_profiles", pa) {
		t.Errorf("reinstated on appeal: %+v", a)
	}

	// Fleet suspending its own riders.
	if err := repo.FleetSuspendRider(ctx, other, pb, "late"); !errors.Is(err, ErrNotYourRider) {
		t.Errorf("another fleet's rider: %v", err)
	}
	if err := repo.FleetSuspendRider(ctx, owner, pb, " "); !errors.Is(err, ErrBadAction) {
		t.Errorf("no reason: %v", err)
	}
	if err := repo.FleetSuspendRider(ctx, owner, pb, "Late every day"); !errors.Is(err, ErrRiderHoldsOrder) {
		t.Errorf("rider holding an order: %v", err)
	}
	if _, err := orders.FleetRelease(ctx, owner, pb); err != nil {
		t.Fatal(err)
	}
	if err := repo.FleetSuspendRider(ctx, owner, pb, "Late every day"); err != nil {
		t.Fatal(err)
	}
	if err := repo.FleetSuspendRider(ctx, owner, pb, "again"); !errors.Is(err, ErrActionLive) {
		t.Errorf("suspend twice: %v", err)
	}
	if n := notices(ub); len(n) != 1 || n[0].ByRole != "fleet" || n[0].ByName != "QA Fleet" || n[0].Reason != "Late every day" {
		t.Errorf("rider's notice of the fleet's suspension: %+v", n)
	}
	if err := repo.FleetSuspendRider(ctx, owner, pa, "Rude again"); !errors.Is(err, ErrOverruledByTrdin) {
		t.Errorf("fleet suspends a rider Trdin reinstated: %v", err)
	}
	if err := repo.FleetReinstateRider(ctx, other, pb); !errors.Is(err, ErrNotYourRider) {
		t.Errorf("another fleet reinstates: %v", err)
	}
	if err := repo.FleetReinstateRider(ctx, owner, pb); err != nil {
		t.Fatal(err)
	}
	if !isActive("delivery_profiles", pb) || len(notices(ub)) != 0 {
		t.Error("reinstated rider still off")
	}
	if err := repo.FleetReinstateRider(ctx, owner, pb); !errors.Is(err, ErrActionClosed) {
		t.Errorf("reinstate an active rider: %v", err)
	}
	// A rider suspended before actions were recorded.
	exec(`INSERT INTO partner_suspensions (id, partner_id, partner_type, reason, suspended_by, suspended_on)
VALUES ($1, $2, 'delivery', 'old', $3, localtimestamp)`, id("SUSP"), pc, owner)
	if err := repo.FleetReinstateRider(ctx, owner, pc); err != nil || !isActive("delivery_profiles", pc) {
		t.Errorf("reinstate an old suspension: %v", err)
	}

	// The rider appeals the fleet's suspension and Trdin overrules the fleet.
	if err := repo.FleetSuspendRider(ctx, owner, pc, "No-shows"); err != nil {
		t.Fatal(err)
	}
	fsc := notices(uc)
	if len(fsc) != 1 {
		t.Fatalf("rider C's notices: %+v", fsc)
	}
	if err := repo.Appeal(ctx, uc, fsc[0].ID, "I was ill"); err != nil {
		t.Fatal(err)
	}
	if err := repo.DecideAppeal(ctx, admin, fsc[0].ID, true); err != nil {
		t.Fatal(err)
	}
	if !isActive("delivery_profiles", pc) {
		t.Error("Trdin overruled the fleet but the rider is still off")
	}
	if err := repo.FleetSuspendRider(ctx, owner, pc, "No-shows again"); !errors.Is(err, ErrOverruledByTrdin) {
		t.Errorf("fleet suspends a rider Trdin reinstated from its suspension: %v", err)
	}

	// Removed from the fleet: shift bookings cancelled, no fleet, gone from
	// the fleet's riders. Nothing to lift afterwards.
	shifts := NewShiftRepository(pool)
	now, err := shifts.WallNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sh, err := shifts.CreateShift(ctx, admin, "", ShiftInput{Name: "QA lunch", Days: []int{1, 2, 3, 4, 5, 6, 7}, Start: "12:00", End: "15:00", RidersPerFleet: 3, On: true})
	if err != nil {
		t.Fatal(err)
	}
	tomorrow := now.AddDate(0, 0, 1).Format("2006-01-02")
	if err := shifts.Book(ctx, ub, sh.ID, tomorrow, now); err != nil {
		t.Fatal(err)
	}
	rm := act("rider", pb, ActInput{Action: "remove_from_fleet", Reason: "Left the city"})
	var booking, vendor *string
	if err := pool.QueryRow(ctx, `SELECT (SELECT status || ':' || coalesce(cancel_reason, '') FROM delivery_shift_bookings WHERE shift_id = $1 AND delivery_person_id = $2),
  (SELECT vendor_id FROM delivery_profiles WHERE id = $2)`, sh.ID, pb).Scan(&booking, &vendor); err != nil ||
		booking == nil || *booking != "cancelled:left_fleet" || vendor != nil {
		t.Errorf("removed from fleet: booking %v, fleet %v, %v", booking, vendor, err)
	}
	if rm.Live || !strings.Contains(rm.Note, fleet) {
		t.Errorf("removal record: %+v", rm)
	}
	if err := repo.Lift(ctx, admin, rm.ID); !errors.Is(err, ErrActionClosed) {
		t.Errorf("lift a removal: %v", err)
	}
	if err := repo.Appeal(ctx, ub, rm.ID, "please"); !errors.Is(err, ErrNotAppealable) {
		t.Errorf("appeal a removal: %v", err)
	}
	// Two suspensions: lifting one leaves the partner off.
	s1 := act("fleet", fleet, ActInput{Action: "suspend", Reason: "one"})
	exec(`INSERT INTO partner_actions (id, partner_type, partner_id, action, by_role, by_user, reason) VALUES ($1, 'fleet', $2, 'suspend', 'trdin', $3, 'two')`,
		id("PACT"), fleet, admin)
	if err := repo.Lift(ctx, admin, s1.ID); err != nil {
		t.Fatal(err)
	}
	if isActive("delivery_vendor_profiles", fleet) {
		t.Error("lifting one of two suspensions switched the fleet on")
	}
}
