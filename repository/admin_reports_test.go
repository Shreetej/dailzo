package repository

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"dailzo/models"
)

// Each period runs over market days and compares with the same stretch
// before it; "This month" compares with the same days of last month.
func TestReportWindow(t *testing.T) {
	loc := models.MarketLocation()
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	cases := []struct {
		period, now, from, to, prevFrom, prevTo string
	}{
		{"today", "2031-03-15", "2031-03-15", "2031-03-15", "2031-03-14", "2031-03-14"},
		{"7d", "2031-03-15", "2031-03-09", "2031-03-15", "2031-03-02", "2031-03-08"},
		{"30d", "2031-03-15", "2031-02-14", "2031-03-15", "2031-01-15", "2031-02-13"},
		{"month", "2031-03-15", "2031-03-01", "2031-03-15", "2031-02-01", "2031-02-15"},
		// Last month is shorter: its comparison stops at its last day.
		{"month", "2031-03-31", "2031-03-01", "2031-03-31", "2031-02-01", "2031-02-28"},
	}
	for _, c := range cases {
		now, err := time.ParseInLocation("2006-01-02 15:04", c.now+" 23:30", loc)
		if err != nil {
			t.Fatal(err)
		}
		from, to, pf, pt := reportWindow(c.period, now)
		got := []string{day(from), day(to), day(pf), day(pt)}
		want := []string{c.from, c.to, c.prevFrom, c.prevTo}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s on %s = %v, want %v", c.period, c.now, got, want)
		}
	}
}

// Admin's Reports count every order of the period once, split stores'
// sales by their own items, time each step from the order's status history,
// and work money out the way payouts are.
func TestAdminReport(t *testing.T) {
	pool := testDB(t)
	repo := NewAdminReportsRepository(pool)
	ctx := context.Background()
	loc := models.MarketLocation()

	// Far in the future so no other order falls in these weeks.
	adminReportsNow = func() time.Time { return time.Date(2031, 3, 15, 12, 0, 0, 0, loc) }
	tag := strings.ToLower(GetIdToRecord("zr"))
	custA, custB, restOwner, grocer, fleetOwner, riderUser := GetIdToRecord("RPAU"), GetIdToRecord("RPAU"),
		GetIdToRecord("RPAU"), GetIdToRecord("RPAU"), GetIdToRecord("RPAU"), GetIdToRecord("RPAU")
	users := []string{custA, custB, restOwner, grocer, fleetOwner, riderUser}
	rest, groc, fleet, rider := GetIdToRecord("RPAR"), GetIdToRecord("RPAG"), GetIdToRecord("RPAF"), GetIdToRecord("RPAD")
	burger, atta := GetIdToRecord("PFRPA"), GetIdToRecord("PGRPA")
	o1, o2, o3, o4, old := GetIdToRecord("ORRPA"), GetIdToRecord("ORRPA"), GetIdToRecord("ORRPA"),
		GetIdToRecord("ORRPA"), GetIdToRecord("ORRPA")
	orders := []string{o1, o2, o3, o4, old}
	cmp, rt1, rt2 := GetIdToRecord("CMPRPA"), GetIdToRecord("RTRPA"), GetIdToRecord("RTRPA")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM search_logs WHERE query LIKE $1`, tag+"%")
		_, _ = pool.Exec(bg, `DELETE FROM ratings WHERE id = ANY($1)`, []string{rt1, rt2})
		_, _ = pool.Exec(bg, `DELETE FROM complaints WHERE id = $1`, cmp)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_trace_events WHERE order_id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM food_products WHERE id = ANY($1)`, []string{burger, atta})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_profiles WHERE id = $1`, rider)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_vendor_profiles WHERE id = $1`, fleet)
		_, _ = pool.Exec(bg, `DELETE FROM grocery_profiles WHERE id = $1`, groc)
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = $1`, rest)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
		adminReportsNow = time.Now
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username) VALUES ($1, $1)`, u)
	}
	exec(`INSERT INTO restaurants (id, name, address, created_by, commission_rate) VALUES ($1, 'Report Grill', 'x', $2, 20)`, rest, restOwner)
	// No rate set: Trdin's default 15%.
	exec(`INSERT INTO grocery_profiles (id, user_id, store_name, owner_name, phone) VALUES ($1, $2, 'Report Mart', 'Owner', '5550030')`, groc, grocer)
	exec(`INSERT INTO delivery_vendor_profiles (id, user_id, company_name, phone, invite_code) VALUES ($1, $2, 'Report Fleet', '1', 'RP-TEST')`, fleet, fleetOwner)
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, vendor_id) VALUES ($1, $2, 'Report Rider', '1', $3)`, rider, riderUser, fleet)
	exec(`INSERT INTO food_products (id, name, type, price, kind, restaurant_id) VALUES ($1, 'Grill burger', 'veg', 100, 'food', $2)`, burger, rest)
	exec(`INSERT INTO food_products (id, name, type, price, kind, outlet_id) VALUES ($1, 'Mart atta', 'veg', 50, 'grocery', $2)`, atta, groc)

	line := func(pid string, qty, price int) string {
		return `{"product_id":"` + pid + `","quantity":` + strconv.Itoa(qty) + `,"price":` + strconv.Itoa(price) + `}`
	}
	// at is a market time, stored the way the app stores created_on.
	const at = `(($1::timestamp AT TIME ZONE $2) AT TIME ZONE current_setting('TimeZone'))`
	order := func(id, placed, status, user, items string, total, fee float64, riderID, method string) {
		t.Helper()
		var r any
		if riderID != "" {
			r = riderID
		}
		exec(`INSERT INTO orders (id, created_on, status, user_id, items, total_amount, delivery_fee, delivery_person_id,
		      payment_method, restaurant_id, estimated_delivery_time)
		      VALUES ($3, `+at+`, $4, $5, $6::jsonb, $7, $8, $9, $10, $11, `+at+` + interval '60 minutes')`,
			placed, loc.String(), id, status, user, "["+items+"]", total, fee, r, method, rest)
	}
	step := func(id, placed string, mins int, status string) {
		t.Helper()
		exec(`INSERT INTO delivery_trace_events (id, order_id, status, timestamp, actor_type, notes)
		      VALUES ($3, $4, $5, `+at+` + make_interval(mins => $6), 'system', 'status')`,
			placed, loc.String(), GetIdToRecord("DTRC"), id, status, mins)
	}

	// Last week: A's first order, so A comes back this week.
	order(old, "2031-03-05 10:00", "pending", custA, line(burger, 1, 100), 100, 0, "", "Card")
	// Delivered, mixed: 200 of the grill's, 50 of the mart's; on time.
	order(o1, "2031-03-14 10:05", "delivered", custA, line(burger, 2, 100)+","+line(atta, 1, 50), 270, 10, riderUser, "Cash On Delivery")
	for _, s := range []struct {
		m  int
		st string
	}{{5, "confirmed"}, {20, "ready"}, {30, "picked_up"}, {50, "delivered"}} {
		step(o1, "2031-03-14 10:05", s.m, s.st)
	}
	// Still waiting for the store.
	order(o2, "2031-03-15 09:00", "pending", custB, line(burger, 1, 100), 100, 0, "", "Card")
	// Cancelled; the mart pays the refund.
	order(o3, "2031-03-13 23:30", "cancelled", custB, line(atta, 2, 50), 100, 0, "", "Card")
	exec(`UPDATE orders SET refund_amount = 100, refund_paid_by = 'grocery', refund_payer_id = $2 WHERE id = $1`, o3, groc)
	// Delivered late with a coupon; Trdin gave it to the rider.
	order(o4, "2031-03-15 11:00", "delivered", custB, line(burger, 1, 100), 110, 10, riderUser, "card")
	exec(`UPDATE orders SET discount_amount = 5, coupon_code = 'SAVE5' WHERE id = $1`, o4)
	for _, s := range []struct {
		m  int
		st string
	}{{15, "preparing"}, {25, "ready"}, {35, "picked_up"}, {75, "delivered"}} {
		step(o4, "2031-03-15 11:00", s.m, s.st)
	}
	exec(`INSERT INTO delivery_trace_events (id, order_id, status, timestamp, actor_type, notes)
	      VALUES ($1, $2, 'trdin_assigned', localtimestamp, 'admin', 'Report Rider')`, GetIdToRecord("DTRC"), o4)
	// The rider's fault; Trdin refunded 20.
	exec(`INSERT INTO complaints (id, order_id, user_id, complaint_type, description, status, culprit, refund_amount, refund_paid_by, created_on)
	      VALUES ($1, $2, $3, 'delivery_delay', 'Late', 'resolved', 'rider', 20, 'trdin', `+strings.ReplaceAll(strings.ReplaceAll(at, "$1", "$4"), "$2", "$5")+`)`,
		cmp, o4, custB, "2031-03-15 12:00", loc.String())
	exec(`INSERT INTO ratings (id, rating, user_id, entity_type, entity_id) VALUES ($1, 4, $3, 'restaurant', $4), ($2, 5, $3, 'delivery', $5)`,
		rt1, rt2, custA, rest, riderUser)
	// Searches: one thing nobody sells, searched three times.
	for _, s := range []struct {
		q    string
		n    int
		when string
	}{{"x", 0, "2031-03-11 10:00"}, {"x", 0, "2031-03-12 10:00"}, {"x", 0, "2031-03-14 10:00"}, {"y", 5, "2031-03-14 11:00"}} {
		exec(`INSERT INTO search_logs (id, query, result_count, created_on) VALUES ($3, $4, $5, `+at+`)`,
			s.when, loc.String(), GetIdToRecord("SLRPA"), tag+s.q, s.n)
	}

	got, err := repo.Report(ctx, "7d")
	if err != nil {
		t.Fatal(err)
	}
	if got.From != "2031-03-09" || got.To != "2031-03-15" || got.PrevFrom != "2031-03-02" {
		t.Errorf("window %s – %s, before from %s", got.From, got.To, got.PrevFrom)
	}

	ov := got.Overview
	if ov.Now != (ReportTotals{Paid: 480, Orders: 4, Kept: 3, Delivered: 2, Customers: 2}) {
		t.Errorf("now = %+v", ov.Now)
	}
	if ov.Prev != (ReportTotals{Paid: 100, Orders: 1, Kept: 1, Delivered: 0, Customers: 1}) {
		t.Errorf("before = %+v", ov.Prev)
	}
	if ov.AverageOrder != 160 || ov.Delivered != 2 || ov.InProgress != 0 || ov.NeverAccepted != 1 || ov.Cancelled != 1 {
		t.Errorf("average %v, outcome %d/%d/%d/%d", ov.AverageOrder, ov.Delivered, ov.InProgress, ov.NeverAccepted, ov.Cancelled)
	}
	if len(ov.Days) != 7 || ov.Days[5] != (ReportDayTotal{Date: "2031-03-14", Paid: 270, Orders: 1}) ||
		ov.Days[6] != (ReportDayTotal{Date: "2031-03-15", Paid: 210, Orders: 2}) || ov.Days[4].Orders != 0 {
		t.Errorf("days = %+v", ov.Days)
	}
	// Hours are market hours; the cancelled order still counts as placed.
	if ov.Hours[9] != 1 || ov.Hours[10] != 1 || ov.Hours[11] != 1 || ov.Hours[23] != 1 {
		t.Errorf("hours = %v", ov.Hours)
	}
	wantStages := []ReportStage{
		{"accept", 2, 10, 14}, {"prepare", 2, 12.5, 14.5}, {"pickup", 2, 10, 10},
		{"deliver", 2, 30, 38}, {"total", 2, 62.5, 72.5},
	}
	for i, w := range wantStages {
		if ov.Stages[i] != w {
			t.Errorf("stage %d = %+v, want %+v", i, ov.Stages[i], w)
		}
	}

	var grill, mart *ReportStore
	for i := range got.Stores.Stores {
		switch got.Stores.Stores[i].ID {
		case rest:
			grill = &got.Stores.Stores[i]
		case groc:
			mart = &got.Stores.Stores[i]
		}
	}
	if grill == nil || mart == nil {
		t.Fatal("stores missing")
	}
	if *grill != (ReportStore{ID: rest, Type: "restaurant", Name: "Report Grill", Sales: 400, Orders: 3, NeverAccepted: 1,
		AcceptCount: 2, AcceptMedian: 10, Rating: 4, Ratings: 1}) {
		t.Errorf("grill = %+v", *grill)
	}
	if *mart != (ReportStore{ID: groc, Type: "grocery", Name: "Report Mart", Sales: 50, Orders: 1, Cancelled: 1,
		AcceptCount: 1, AcceptMedian: 5}) {
		t.Errorf("mart = %+v", *mart)
	}
	if len(got.Stores.BestSellers) < 2 || got.Stores.BestSellers[0].ID != burger || got.Stores.BestSellers[0].Units != 4 ||
		got.Stores.BestSellers[0].Store != "Report Grill" {
		t.Errorf("best sellers = %+v", got.Stores.BestSellers)
	}

	rd := got.Riders
	if rd.Deliveries != 2 || rd.SteppedIn != 1 || rd.OnTime != 1 || rd.OnTimeOf != 2 {
		t.Errorf("riders: deliveries %d, stepped in %d, on time %d of %d", rd.Deliveries, rd.SteppedIn, rd.OnTime, rd.OnTimeOf)
	}
	if len(rd.Stages) != 2 || rd.Stages[0] != (ReportStage{"pickup", 2, 10, 10}) || rd.Stages[1] != (ReportStage{"deliver", 2, 30, 38}) {
		t.Errorf("rider stages = %+v", rd.Stages)
	}
	foundFleet, foundRider := false, false
	for _, f := range rd.Fleets {
		if f.ID == fleet {
			foundFleet = true
			if f != (ReportFleet{ID: fleet, Name: "Report Fleet", Riders: 1, Deliveries: 2, Complaints: 1}) {
				t.Errorf("fleet = %+v", f)
			}
		}
	}
	for _, d := range rd.List {
		if d.ID == rider {
			foundRider = true
			if d != (ReportRider{ID: rider, Name: "Report Rider", Fleet: "Report Fleet", Deliveries: 2, DoorCount: 2,
				DoorMedian: 30, Rating: 5, Ratings: 1, Complaints: 1}) {
				t.Errorf("rider = %+v", d)
			}
		}
	}
	if !foundFleet || !foundRider {
		t.Errorf("fleet listed %v, rider listed %v", foundFleet, foundRider)
	}

	m := got.Money
	// Delivered: 270 + 110 paid, 20 delivery fees, 2 trips at SAR 12.
	// Store items 300 (grill, 20%) + 50 (mart, 15%) = commission 67.50.
	if m.Paid != 380 || m.StoreItems != 350 || m.Commission != 67.5 || m.DeliveryFees != 20 || m.Trips != 2 || m.RiderPay != 24 {
		t.Errorf("money = %+v", m)
	}
	if m.RefundsStores != 100 || m.RefundsTrdin != 20 || m.RefundsFleets != 0 || m.Refunds != 120 {
		t.Errorf("refunds = %v / %v / %v", m.RefundsTrdin, m.RefundsStores, m.RefundsFleets)
	}
	// 67.50 + 20 − 24 − 20.
	if m.TrdinKeeps != 43.5 || m.CommissionPct != 19.3 {
		t.Errorf("Trdin keeps %v at %v%%", m.TrdinKeeps, m.CommissionPct)
	}
	pay := map[string]ReportPayout{}
	for _, p := range m.Payouts {
		pay[p.ID] = p
	}
	// The mart's refund comes off its payout.
	if pay[rest].Amount != 240 || pay[rest].Orders != 2 || pay[groc].Amount != -57.5 || pay[fleet].Amount != 24 || pay[fleet].Orders != 2 {
		t.Errorf("payouts = %+v", m.Payouts)
	}
	if m.PartnersEarned != 206.5 {
		t.Errorf("partners earned %v", m.PartnersEarned)
	}
	if len(m.Methods) != 2 || m.Methods[0] != (ReportMethod{"card", 2, 210}) || m.Methods[1] != (ReportMethod{"cash", 1, 270}) {
		t.Errorf("methods = %+v", m.Methods)
	}
	if m.Discounts != 5 || m.CouponOrders != 1 {
		t.Errorf("discounts %v on %d orders", m.Discounts, m.CouponOrders)
	}

	cu := got.Customers
	if cu.Customers != 2 || cu.New != 1 || cu.Returning != 1 || cu.OrdersPerCustomer != 2 || cu.AverageOrder != 160 {
		t.Errorf("customers = %+v", cu)
	}
	if cu.Searches != 4 || cu.NoResults != 3 {
		t.Errorf("searches %d, no results %d", cu.Searches, cu.NoResults)
	}
	if len(cu.Unfound) != 1 || cu.Unfound[0].Query != tag+"x" || cu.Unfound[0].Count != 3 ||
		cu.Unfound[0].LastSeen != "2031-03-14T10:00:00" {
		t.Errorf("unfound = %+v", cu.Unfound)
	}
	if len(cu.TopSearches) != 2 || cu.TopSearches[0].Query != tag+"x" || cu.TopSearches[1].Results != 5 {
		t.Errorf("top searches = %+v", cu.TopSearches)
	}

	// Today only has the two orders placed today.
	today, err := repo.Report(ctx, "today")
	if err != nil {
		t.Fatal(err)
	}
	if today.Overview.Now.Orders != 2 || today.Overview.Prev.Orders != 1 || len(today.Overview.Days) != 1 {
		t.Errorf("today = %+v, before %+v", today.Overview.Now, today.Overview.Prev)
	}
	if _, err := repo.Report(ctx, "year"); err == nil {
		t.Error("an unknown period was accepted")
	}
}

// The old admin summary counts today's orders in market days, counts
// restaurants among active stores and reports a database error.
func TestPlatformKpis(t *testing.T) {
	pool := testDB(t)
	repo := NewAdminRepository(pool)
	ctx := context.Background()
	order := GetIdToRecord("ORKPI")
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM orders WHERE id = $1`, order) })

	before, err := repo.GetPlatformKpis(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO orders (id, status, total_amount, created_on) VALUES ($1, 'pending', 50, localtimestamp)`, order); err != nil {
		t.Fatal(err)
	}
	after, err := repo.GetPlatformKpis(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var restaurants int
	if err := pool.QueryRow(ctx, `SELECT count(*)::int FROM restaurants WHERE is_active`).Scan(&restaurants); err != nil {
		t.Fatal(err)
	}
	if after.TotalOrdersToday != before.TotalOrdersToday+1 || after.TotalRevenueToday != before.TotalRevenueToday+50 ||
		after.ActiveRestaurants != restaurants {
		t.Errorf("before %+v after %+v, restaurants %d", before, after, restaurants)
	}
}
