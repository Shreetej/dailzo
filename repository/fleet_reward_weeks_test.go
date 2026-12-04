package repository

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// Finished weeks are saved with the rules in force that week (a change
// waiting for its Monday applies from then on), only once; the fleet's
// payout has every saved week and this week so far taken off, and each
// rider's payout has theirs added.
func TestFleetRewardWeeks(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	rewards := NewFleetRewardsRepository(pool)

	owner, a, b, customer := GetIdToRecord("FWUSR"), GetIdToRecord("FWUSR"), GetIdToRecord("FWUSR"), GetIdToRecord("FWUSR")
	fleet, pa, pb := GetIdToRecord("FWFLT"), GetIdToRecord("FWDP"), GetIdToRecord("FWDP")
	users := []string{owner, a, b, customer}
	var orders []string
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM orders WHERE id = ANY($1)`, orders)
		_, _ = pool.Exec(bg, `DELETE FROM fleet_reward_weeks WHERE fleet_id = $1`, fleet)
		_, _ = pool.Exec(bg, `DELETE FROM fleet_rewards WHERE fleet_id = $1`, fleet)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_profiles WHERE id = ANY($1)`, []string{pa, pb})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_vendor_profiles WHERE id = $1`, fleet)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username) VALUES ($1, $1)`, u)
	}
	exec(`INSERT INTO delivery_vendor_profiles (id, user_id, company_name, phone, invite_code) VALUES ($1, $2, 'Week Fleet', '5550002', 'FW-TEST')`, fleet, owner)
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, vendor_id) VALUES ($1, $3, 'Rider A', '1', $5), ($2, $4, 'Rider B', '2', $5)`, pa, pb, a, b, fleet)

	var thisMonday time.Time
	if err := pool.QueryRow(ctx, `SELECT date_trunc('week', localtimestamp)`).Scan(&thisMonday); err != nil {
		t.Fatal(err)
	}
	twoAgo, lastWeek := thisMonday.AddDate(0, 0, -14), thisMonday.AddDate(0, 0, -7)

	// Rewards started on Tuesday two weeks ago: SAR 10 at 2 trips a day.
	// A change to SAR 25 was waiting for last Monday and nobody looked since.
	var old, next RewardRules
	old.Who, next.Who = "all", "all"
	old.Daily.On, next.Daily.On = true, true
	old.Daily.Steps = []RewardStep{{Trips: 2, Amount: 10}}
	next.Daily.Steps = []RewardStep{{Trips: 2, Amount: 25}}
	oj, _ := json.Marshal(old)
	nj, _ := json.Marshal(next)
	exec(`INSERT INTO fleet_rewards (fleet_id, enabled, rules, next_rules, next_from, active_from)
	      VALUES ($1, true, $2::jsonb, $3::jsonb, $4::date, $5::date)`, fleet, string(oj), string(nj), lastWeek, twoAgo.AddDate(0, 0, 1))

	trip := func(rider string, at time.Time) {
		t.Helper()
		id := GetIdToRecord("ORFW")
		orders = append(orders, id)
		exec(`INSERT INTO orders (id, status, delivery_person_id, total_amount, user_id, actual_delivery_time)
		      VALUES ($1, 'delivered', $2, 0, $3, $4)`, id, rider, customer, at)
	}
	// Rider A: 2 trips the Monday before rewards started (nothing), 2 trips on
	// Wednesday under the old rules (10), 2 last Wednesday under the new
	// rules (25) and 2 today (25).
	for i := 0; i < 2; i++ {
		trip(a, twoAgo.Add(10*time.Hour+time.Duration(i)*time.Minute))
		trip(a, twoAgo.AddDate(0, 0, 2).Add(10*time.Hour+time.Duration(i)*time.Minute))
		trip(a, lastWeek.AddDate(0, 0, 2).Add(10*time.Hour+time.Duration(i)*time.Minute))
	}
	for i := 0; i < 2; i++ {
		id := GetIdToRecord("ORFW")
		orders = append(orders, id)
		exec(`INSERT INTO orders (id, status, delivery_person_id, total_amount, user_id, actual_delivery_time)
		      VALUES ($1, 'delivered', $2, 0, $3, date_trunc('day', localtimestamp) + make_interval(secs => $4))`, id, a, customer, i)
	}
	// Rider B: 1 trip last week, short of the step.
	trip(b, lastWeek.AddDate(0, 0, 3).Add(12*time.Hour))

	total, err := rewards.FleetTotal(ctx, owner)
	if err != nil || total != 60 {
		t.Fatalf("fleet rewards = %v, %v; want 60", total, err)
	}
	type row struct {
		week  time.Time
		rider string
		total float64
	}
	saved := func() []row {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT week_from, rider_id, total::float8 FROM fleet_reward_weeks WHERE fleet_id = $1 ORDER BY week_from`, fleet)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.week, &r.rider, &r.total); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return out
	}
	got := saved()
	if len(got) != 2 || !got[0].week.Equal(twoAgo) || got[0].rider != pa || got[0].total != 10 ||
		!got[1].week.Equal(lastWeek) || got[1].rider != pa || got[1].total != 25 {
		t.Fatalf("saved weeks = %+v", got)
	}
	var closed time.Time
	if err := pool.QueryRow(ctx, `SELECT closed_until FROM fleet_rewards WHERE fleet_id = $1`, fleet).Scan(&closed); err != nil || !closed.Equal(thisMonday) {
		t.Errorf("closed until %v, %v; want %v", closed, err, thisMonday)
	}

	// The waiting change is now in force, and reading again saves nothing twice.
	fr, err := rewards.Get(ctx, owner)
	if err != nil || fr.NextRules != nil || fr.Rules.Daily.Steps[0].Amount != 25 {
		t.Errorf("after the change: %+v, %v", fr, err)
	}
	if total, err := rewards.FleetTotal(ctx, owner); err != nil || total != 60 || len(saved()) != 2 {
		t.Errorf("read again: %v, %v, %d rows", total, err, len(saved()))
	}

	if v, err := rewards.RiderTotal(ctx, a); err != nil || v != 60 {
		t.Errorf("rider A rewards = %v, %v; want 60", v, err)
	}
	if v, err := rewards.RiderTotal(ctx, b); err != nil || v != 0 {
		t.Errorf("rider B rewards = %v, %v; want 0", v, err)
	}
	if v, err := rewards.FleetTotal(ctx, customer); err != nil || v != 0 {
		t.Errorf("not a fleet: %v, %v", v, err)
	}

	// The fleet is paid its 9 trips less the rewards; riders get theirs on top.
	p, err := NewDeliveryVendorRepository(pool).GetFleetPayoutSummary(ctx, owner)
	if err != nil || p.TripsAmount != 9*deliveryFeePerTrip || p.Rewards != 60 || p.Amount != 9*deliveryFeePerTrip-60 {
		t.Errorf("fleet payout = %+v, %v", p, err)
	}
	da := NewDeliveryAnalyticsRepository(pool)
	if p, err := da.PayoutSummary(ctx, a); err != nil || p.TripsAmount != 8*deliveryFeePerTrip || p.Rewards != 60 || p.Amount != 8*deliveryFeePerTrip+60 {
		t.Errorf("rider A payout = %+v, %v", p, err)
	}
	if p, err := da.PayoutSummary(ctx, b); err != nil || p.Rewards != 0 || p.Amount != deliveryFeePerTrip {
		t.Errorf("rider B payout = %+v, %v", p, err)
	}
}
