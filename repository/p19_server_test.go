package repository

import (
	"context"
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
