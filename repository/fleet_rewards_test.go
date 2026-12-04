package repository

import (
	"context"
	"errors"
	"testing"
)

// A fleet sets rewards (first ones start at once, later changes next Monday);
// trips earn the daily step and rush-hour extra, paid in order up to the
// weekly limit; the rider sees their fleet's rewards and their progress.
func TestFleetRewards(t *testing.T) {
	pool := testDB(t)
	repo := NewFleetRewardsRepository(pool)
	ctx := context.Background()

	owner, a, b, customer := GetIdToRecord("FRUSR"), GetIdToRecord("FRUSR"), GetIdToRecord("FRUSR"), GetIdToRecord("FRUSR")
	fleet, pa, pb := GetIdToRecord("FRFLT"), GetIdToRecord("FRDP"), GetIdToRecord("FRDP")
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
		_, _ = pool.Exec(bg, `DELETE FROM fleet_rewards WHERE fleet_id = $1`, fleet)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_profiles WHERE id = ANY($1)`, []string{pa, pb})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_vendor_profiles WHERE id = $1`, fleet)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username) VALUES ($1, $1)`, u)
	}
	exec(`INSERT INTO delivery_vendor_profiles (id, user_id, company_name, phone, invite_code) VALUES ($1, $2, 'Reward Fleet', '5550001', 'FR-TEST')`, fleet, owner)
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, vendor_id) VALUES ($1, $3, 'Rider A', '1', $5), ($2, $4, 'Rider B', '2', $5)`, pa, pb, a, b, fleet)

	// Off until the fleet sets them.
	fr, err := repo.Get(ctx, owner)
	if err != nil || fr.Enabled || fr.ActiveFrom != nil || fr.FleetName != "Reward Fleet" {
		t.Fatalf("before setting: %+v, %v", fr, err)
	}

	in := FleetRewards{Enabled: true, DisplayName: "Reward Fleet Stars", Color: "#5B3B6F"}
	in.Rules.Who = "all"
	in.Rules.Daily.On = true
	in.Rules.Daily.Steps = []RewardStep{{Trips: 5, Amount: 20}, {Trips: 10, Amount: 50}}
	in.Rules.Rush.On = true
	in.Rules.Rush.Windows = []RushWindow{{From: "19:00", To: "22:00", Extra: 3}}
	in.Rules.WeeklyLimit = 30

	bad := in
	bad.Rules.Daily.Steps = []RewardStep{{Trips: 5, Amount: 20}, {Trips: 5, Amount: 50}}
	if _, err := repo.Save(ctx, owner, bad); !errors.Is(err, ErrInvalidRewards) {
		t.Errorf("steps that don't grow: %v", err)
	}
	fr, err = repo.Save(ctx, owner, in)
	if err != nil || !fr.Enabled || fr.ActiveFrom == nil || fr.NextRules != nil || fr.DisplayName != "Reward Fleet Stars" {
		t.Fatalf("first save: %+v, %v", fr, err)
	}

	// Rider A: 6 trips today at 8 PM, inside the rush hours.
	for i := 0; i < 6; i++ {
		id := GetIdToRecord("ORFR")
		orders = append(orders, id)
		exec(`INSERT INTO orders (id, status, delivery_person_id, total_amount, user_id, actual_delivery_time)
		      VALUES ($1, 'delivered', $2, 0, $3, date_trunc('day', localtimestamp) + interval '20 hours' + make_interval(mins => $4))`, id, a, customer, i)
	}

	_, wk, err := repo.Week(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	var ra RiderReward
	for _, r := range wk.Riders {
		if r.RiderID == pa {
			ra = r
		}
	}
	// 4 rush extras (12), then the SAR 20 step is cut to 18 by the SAR 30 limit.
	if ra.TripsToday != 6 || ra.Rush != 12 || ra.Daily != 18 || ra.Total != 30 || wk.Paid != 30 || !wk.LimitReached || wk.RidersEarned != 1 {
		t.Errorf("week = %+v, rider A = %+v", wk, ra)
	}
	if ra.NextStep == nil || *ra.NextStep != 10 || ra.NextAmount != 50 {
		t.Errorf("next step = %v %v", ra.NextStep, ra.NextAmount)
	}

	// The rider sees their fleet's rewards, branded, and their own progress.
	me, err := repo.ForRider(ctx, a)
	if err != nil || !me.Enabled || me.DisplayName != "Reward Fleet Stars" || me.Me.Total != 30 || !me.LimitReached || me.FleetPhone != "5550001" {
		t.Errorf("rider view = %+v, %v", me, err)
	}
	if _, err := repo.ForRider(ctx, customer); !errors.Is(err, ErrNoFleet) {
		t.Errorf("a rider with no fleet: %v", err)
	}

	// A later change waits for next Monday; the rider still sees today's rules.
	in.Rules.Rush.Windows[0].Extra = 5
	fr, err = repo.Save(ctx, owner, in)
	if err != nil || fr.NextRules == nil || fr.NextFrom == nil || fr.Rules.Rush.Windows[0].Extra != 3 {
		t.Errorf("second save: %+v, %v", fr, err)
	}
	if me, _ := repo.ForRider(ctx, a); me.NextRules != nil || me.Rules.Rush.Windows[0].Extra != 3 {
		t.Errorf("rider sees the waiting change: %+v", me.Rules)
	}
}
