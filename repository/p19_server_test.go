package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"dailzo/models"
)

// A discount that runs only at some hours applies inside them and is
// "invalid" outside, in the market's time.
func TestCouponOnlyInItsHours(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	id := GetIdToRecord("DISCT")
	code := "HRS" + id[len(id)-8:]
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM discount_campaigns WHERE id = $1`, id) })
	if _, err := pool.Exec(ctx, `INSERT INTO discount_campaigns
	  (id, code, type, segment, percent, min_order_value, start_date, status, active_times)
	  VALUES ($1, $2, 'percentage', 'all', 20, 0, '2026-01-01', 'active',
	          '{"slots":[{"from":"15:00","to":"18:00"}],"days":["sun","mon","tue","wed","thu"]}')`, id, code); err != nil {
		t.Fatalf("seed: %v", err)
	}
	loc := models.MarketLocation()
	cases := []struct {
		name string
		at   time.Time
		want float64
	}{
		{"Sunday 4 PM", time.Date(2026, 12, 13, 16, 0, 0, 0, loc), 20},
		{"Sunday 8 PM", time.Date(2026, 12, 13, 20, 0, 0, 0, loc), 0},
		{"Friday 4 PM", time.Date(2026, 12, 11, 16, 0, 0, 0, loc), 0},
	}
	for _, c := range cases {
		got, err := resolveCoupon(ctx, pool, code, nil, 100, c.at)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got.Amount != c.want {
			t.Errorf("%s: discount %v, want %v (%+v)", c.name, got.Amount, c.want, got)
		}
		if c.want == 0 && got.Rejected != CouponRejectedInvalid {
			t.Errorf("%s: rejected %q, want invalid", c.name, got.Rejected)
		}
	}
}

func TestAdEndDate(t *testing.T) {
	cases := []struct {
		start string
		days  int
		want  string
	}{
		{"2026-12-12", 30, "2027-01-10"},
		{"2026-12-12T00:00:00.000", 7, "2026-12-18"},
		{"2026-12-12", 1, "2026-12-12"},
		{"2026-12-12", 0, ""},
		{"soon", 7, ""},
	}
	for _, c := range cases {
		if got := adEndDate(c.start, c.days); got != c.want {
			t.Errorf("adEndDate(%q, %d) = %q, want %q", c.start, c.days, got, c.want)
		}
	}
}

func TestNotifKind(t *testing.T) {
	cases := map[[2]string]string{
		{"Refund approved", "Your refund of 12.00 for order #ABC123 is approved."}: NotifMoney,
		{"Payout sent", "Trdin sent your payout"}:                                  NotifMoney,
		{"Order cancelled by Trdin", "Trdin cancelled order #ABC123."}:             NotifOrders,
		{"Complaint on #ABC123", "A customer reported a problem."}:                 NotifCustomers,
		{"Your appeal was accepted", "Trdin reinstated you."}:                      NotifTrdin,
		{"Suspended by your fleet", "Late twice"}:                                  NotifTrdin,
	}
	for in, want := range cases {
		if got := notifKind(in[0], in[1]); got != want {
			t.Errorf("notifKind(%q) = %q, want %q", in[0], got, want)
		}
	}
}

// Every phone notification is kept in the user's list, even without a phone
// token, and can be marked read.
func TestNotificationsList(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	repo := NewNotificationRepository(pool)
	uid := seedTestUser(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM user_notifications WHERE user_id = $1`, uid)
	})

	notify(ctx, pool, uid, "Order cancelled by Trdin", "Trdin cancelled order #ABC123.")
	notify(ctx, pool, uid, "Payout sent", "Trdin sent your payout of 10.00.")

	list, err := repo.List(ctx, uid, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 2 || list.Unread != 2 {
		t.Fatalf("list = %+v, want 2 unread", list)
	}
	var order Notification
	for _, n := range list.Items {
		if n.Kind == NotifOrders {
			order = n
		}
	}
	if order.OrderNo != "ABC123" || order.Read {
		t.Errorf("order notification = %+v, want order_no ABC123, unread", order)
	}

	if n, err := repo.MarkRead(ctx, uid, []string{order.ID}); err != nil || n != 1 {
		t.Fatalf("mark one read = %d, %v", n, err)
	}
	if n, err := repo.MarkRead(ctx, uid, nil); err != nil || n != 1 {
		t.Fatalf("mark all read = %d, %v; want the one left", n, err)
	}
	if list, err = repo.List(ctx, uid, 0); err != nil || list.Unread != 0 {
		t.Fatalf("after marking read: %+v, %v", list, err)
	}
	other, err := repo.List(ctx, GetIdToRecord("NOBODY"), 0)
	if err != nil || len(other.Items) != 0 {
		t.Fatalf("another user sees %+v, %v", other, err)
	}
}

// Admin finds any order, finished ones too, by number or customer, and by
// filter; refunds show on the row and on the one-order page.
func TestAdminOrderSearch(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	repo := NewOrderControlRepository(pool)
	customer := GetIdToRecord("AOUSR")
	done, gone := GetIdToRecord("ORAO"), GetIdToRecord("ORAO")
	refund := GetIdToRecord("RFAO")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM refunds WHERE id = $1`, refund)
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, []string{done, gone})
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, customer)
	})
	exec(`INSERT INTO users (id, username, first_name, last_name, mobileno, user_type) VALUES ($1, $1, 'Zubair', 'Testcase', '+966 55 987 6543', 'customer')`, customer)
	exec(`INSERT INTO orders (id, status, total_amount, user_id, restaurant_name, delivery_address, order_date,
	        cancelled_by, cancel_reason, cancelled_on) VALUES
	      ($1, 'delivered', 80, $3, 'Shop', 'Home', localtimestamp - interval '1 hour', NULL, NULL, NULL),
	      ($2, 'cancelled', 60, $3, 'Shop', 'Home', localtimestamp - interval '2 hour', 'order_rules', 'store_cannot_make', localtimestamp)`,
		done, gone, customer)
	exec(`INSERT INTO refunds (id, order_id, user_id, amount, status, origin, paid_by) VALUES ($1, $2, $3, 60, 'approved', 'cancel', 'restaurant')`,
		refund, gone, customer)

	now, err := repo.WallNow(ctx)
	if err != nil {
		t.Fatal(err)
	}
	find := func(in AdminOrderSearch) []string {
		t.Helper()
		page, err := repo.SearchOrders(ctx, in, now)
		if err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, o := range page.Items {
			ids = append(ids, o.ID)
		}
		return ids
	}
	if ids := find(AdminOrderSearch{Query: "Zubair Testcase"}); len(ids) != 2 || ids[0] != done {
		t.Errorf("by name = %v, want both, newest first", ids)
	}
	if ids := find(AdminOrderSearch{Query: "559876543"}); len(ids) != 2 {
		t.Errorf("by phone digits = %v, want both", ids)
	}
	if ids := find(AdminOrderSearch{Query: "#" + orderNo(gone)}); len(ids) != 1 || ids[0] != gone {
		t.Errorf("by number = %v, want the cancelled one", ids)
	}
	if ids := find(AdminOrderSearch{Query: "Zubair Testcase", Filter: AdminOrdersRefunds}); len(ids) != 1 || ids[0] != gone {
		t.Errorf("refunds = %v, want the cancelled one", ids)
	}
	if ids := find(AdminOrderSearch{Query: "Zubair Testcase", Filter: AdminOrdersDelivered}); len(ids) != 1 || ids[0] != done {
		t.Errorf("delivered = %v", ids)
	}
	if ids := find(AdminOrderSearch{Query: "Zubair Testcase", Limit: 1}); len(ids) != 1 {
		t.Errorf("limit 1 = %v", ids)
	}
	if _, err := repo.SearchOrders(ctx, AdminOrderSearch{Filter: "nope"}, now); err != ErrBadOrderFilter {
		t.Errorf("bad filter err = %v", err)
	}

	page, err := repo.SearchOrders(ctx, AdminOrderSearch{Query: orderNo(gone)}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) == 0 || page.Items[0].Refund == nil || page.Items[0].Refund.Amount != 60 || page.Items[0].CancelledRole != "rules" {
		t.Errorf("cancelled row = %+v", page.Items)
	}

	one, err := repo.Order(ctx, gone, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(one.Refunds) != 1 || one.Refunds[0].Origin != "cancel" || one.CancelledRole != "rules" || one.CancelledOn == nil {
		t.Errorf("one order = refunds %+v, cancelled by %q on %v", one.Refunds, one.CancelledRole, one.CancelledOn)
	}
}

// A partner's Add-ons tab lists only their own dishes' choices.
func TestOwnerOptionGroupsScoped(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	got, err := repo.OwnerOptionGroups(context.Background(), GetIdToRecord("NOBODY"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("a stranger sees %d choice groups", len(got))
	}
}

// A grocery store's business profile comes back, and saves, like a
// restaurant's.
func TestGroceryBusinessProfile(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	repo := NewRegistrationRepository(pool)
	uid, gid := GetIdToRecord("GBUSR"), GetIdToRecord("GROCT")
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM grocery_profiles WHERE id = $1`, gid)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = $1`, uid)
	})
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, user_type) VALUES ($1, $1, 'grocery')`, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO grocery_profiles (id, user_id, store_name, owner_name, phone, store_type, store_size, service_area,
	  city, bank_details, created_on) VALUES ($1, $2, 'Test Mart', 'Test Owner', '+966500000000', 'supermarket', 'small', '3 km', 'Riyadh',
	  '{"bank_name":"Al Rajhi","iban":"SA0380000000608010167519"}', now())`, gid, uid); err != nil {
		t.Fatal(err)
	}
	b, err := repo.MyBusiness(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	if b.Kind != "grocery" || b.Name != "Test Mart" || b.BankLast4 != "7519" || b.ServiceArea != "3 km" {
		t.Fatalf("profile = %+v", b)
	}
	size, area, bad := "large", "7", "cafe"
	if err := repo.UpdateMyBusiness(ctx, uid, BusinessChanges{StoreSize: &size, ServiceArea: &area}); err != nil {
		t.Fatal(err)
	}
	if b, _ = repo.MyBusiness(ctx, uid); b.StoreSize != "large" || b.ServiceArea != "7 km" {
		t.Fatalf("after save = %+v", b)
	}
	if err := repo.UpdateMyBusiness(ctx, uid, BusinessChanges{Type: &bad}); !errors.Is(err, ErrInvalidBusiness) {
		t.Fatalf("a restaurant type on a grocery store: %v", err)
	}
}

func TestAdRunsOn(t *testing.T) {
	a := models.AdCampaign{StartDate: "2026-12-12", EndDate: "2027-01-10"}
	for day, want := range map[string]bool{"2026-12-11": false, "2026-12-12": true, "2027-01-10": true, "2027-01-11": false} {
		if got := AdRunsOn(a, day); got != want {
			t.Errorf("AdRunsOn(%s) = %v, want %v", day, got, want)
		}
	}
	if !AdRunsOn(models.AdCampaign{StartDate: "12/12/2026"}, "2026-01-01") {
		t.Error("an ad whose dates can't be read should run")
	}
}

// A running ad can be paused and resumed; a stopped one can't come back.
func TestAdPauseResume(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	repo := NewMarketingRepository(pool)
	a, err := repo.CreateAdCampaign(ctx, models.AdCampaign{Kind: "custom", Name: "Test ad", StartDate: "2026-12-12", DurationDays: 7})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM ad_campaigns WHERE id = $1`, a.ID) })
	if a.Status != "active" || a.EndDate != "2026-12-18" {
		t.Fatalf("new ad = %s ending %s, want active ending 2026-12-18", a.Status, a.EndDate)
	}
	if err := repo.PauseAdCampaign(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.PauseAdCampaign(ctx, a.ID); !errors.Is(err, ErrAdState) {
		t.Fatalf("pausing twice: %v", err)
	}
	if err := repo.ResumeAdCampaign(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.StopAdCampaign(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.ResumeAdCampaign(ctx, a.ID); !errors.Is(err, ErrAdState) {
		t.Fatalf("resuming a stopped ad: %v", err)
	}
}
