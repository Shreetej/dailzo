package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrInvalidRewards: the rewards a fleet tried to save don't make sense.
var ErrInvalidRewards = errors.New("invalid rewards")

// ErrNoFleet: the caller has no fleet (or the rider belongs to none).
var ErrNoFleet = errors.New("no fleet")

// RewardStep pays Amount once a rider reaches Trips delivered trips in a day.
type RewardStep struct {
	Trips  int     `json:"trips"`
	Amount float64 `json:"amount"`
}

// RushWindow pays Extra on each trip delivered between From and To ("19:00").
type RushWindow struct {
	From  string  `json:"from"`
	To    string  `json:"to"`
	Extra float64 `json:"extra"`
}

// RewardRules are the rewards a fleet offers. Each kind can be off.
type RewardRules struct {
	Daily struct {
		On    bool         `json:"on"`
		Steps []RewardStep `json:"steps"`
	} `json:"daily"`
	Rush struct {
		On      bool         `json:"on"`
		Windows []RushWindow `json:"windows"`
	} `json:"rush"`
	Best struct {
		On    bool    `json:"on"`
		Top   int     `json:"top"`
		Prize float64 `json:"prize"`
	} `json:"best"`
	Streak struct {
		On     bool    `json:"on"`
		Days   int     `json:"days"`
		Amount float64 `json:"amount"`
	} `json:"streak"`
	Who         string   `json:"who"`    // all | chosen
	Riders      []string `json:"riders"` // delivery_profiles ids, when chosen
	WeeklyLimit float64  `json:"weekly_limit"`
}

// FleetRewards is a fleet's reward settings: the rules in force, any change
// waiting for next Monday, and how riders see them.
type FleetRewards struct {
	FleetID     string       `json:"fleet_id"`
	FleetName   string       `json:"fleet_name"`
	Enabled     bool         `json:"enabled"`
	DisplayName string       `json:"display_name"`
	LogoPath    string       `json:"logo_path"`
	Color       string       `json:"color"`
	Rules       RewardRules  `json:"rules"`
	NextRules   *RewardRules `json:"next_rules,omitempty"`
	NextFrom    *time.Time   `json:"next_from,omitempty"`
	ActiveFrom  *time.Time   `json:"active_from,omitempty"`
}

var (
	hhmmRe  = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)
	colorRe = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
)

func (rr RewardRules) validate() error {
	bad := func(what string) error { return fmt.Errorf("%w: %s", ErrInvalidRewards, what) }
	if rr.Daily.On {
		if len(rr.Daily.Steps) == 0 || len(rr.Daily.Steps) > 5 {
			return bad("1 to 5 trip-bonus steps")
		}
		last := 0
		for _, s := range rr.Daily.Steps {
			if s.Trips <= last || s.Trips > 100 || s.Amount <= 0 || s.Amount > 10000 {
				return bad("each step needs more trips than the last and an amount")
			}
			last = s.Trips
		}
	}
	if rr.Rush.On {
		if len(rr.Rush.Windows) == 0 || len(rr.Rush.Windows) > 4 {
			return bad("1 to 4 rush hours")
		}
		for _, w := range rr.Rush.Windows {
			if !hhmmRe.MatchString(w.From) || !hhmmRe.MatchString(w.To) || w.From >= w.To || w.Extra <= 0 || w.Extra > 1000 {
				return bad("rush hours need a start before the end and an extra amount")
			}
		}
	}
	if rr.Best.On && (rr.Best.Top < 1 || rr.Best.Top > 50 || rr.Best.Prize <= 0 || rr.Best.Prize > 100000) {
		return bad("best riders needs how many and a prize")
	}
	if rr.Streak.On && (rr.Streak.Days < 2 || rr.Streak.Days > 30 || rr.Streak.Amount <= 0 || rr.Streak.Amount > 10000) {
		return bad("a streak needs 2 to 30 days and an amount")
	}
	if rr.Who != "all" && rr.Who != "chosen" {
		return bad("who gets them")
	}
	if rr.Who == "chosen" && len(rr.Riders) == 0 {
		return bad("choose at least one rider")
	}
	if rr.WeeklyLimit < 0 {
		return bad("weekly limit")
	}
	return nil
}

func (rr RewardRules) any() bool {
	return rr.Daily.On || rr.Rush.On || rr.Best.On || rr.Streak.On
}

// FleetRewardsRepository keeps fleets' reward settings and works out what
// each rider has earned from their delivered trips.
type FleetRewardsRepository struct {
	db     *pgxpool.Pool
	scores *FleetScoreRepository
}

func NewFleetRewardsRepository(db *pgxpool.Pool) *FleetRewardsRepository {
	return &FleetRewardsRepository{db: db, scores: NewFleetScoreRepository(db)}
}

// fleetOf finds the caller's fleet (as owner).
func (r *FleetRewardsRepository) fleetOf(ctx context.Context, fleetUserID string) (id, name string, err error) {
	err = r.db.QueryRow(ctx, `SELECT id, coalesce(company_name,'') FROM delivery_vendor_profiles WHERE user_id = $1`, fleetUserID).Scan(&id, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrNoFleet
	}
	return id, name, err
}

// Get returns the fleet's reward settings, putting any change that has
// reached its Monday into force first. A fleet that never set rewards has
// them off.
func (r *FleetRewardsRepository) Get(ctx context.Context, fleetUserID string) (FleetRewards, error) {
	id, name, err := r.fleetOf(ctx, fleetUserID)
	if err != nil {
		return FleetRewards{}, err
	}
	return r.byFleet(ctx, fleetUserID, id, name)
}

// byFleet reads the fleet's settings. Finished weeks are saved first, with
// the rules that were in force then, and a change that has reached its
// Monday is then put into force.
func (r *FleetRewardsRepository) byFleet(ctx context.Context, fleetUserID, fleetID, fleetName string) (FleetRewards, error) {
	fr, closedUntil, err := r.load(ctx, fleetID, fleetName)
	if err != nil || fr.ActiveFrom == nil {
		return fr, err
	}
	if err := r.closeWeeks(ctx, fleetUserID, fr, closedUntil); err != nil {
		return fr, err
	}
	// Changes start on their Monday.
	tag, err := r.db.Exec(ctx, `UPDATE fleet_rewards SET rules = next_rules, active_from = next_from, next_rules = NULL, next_from = NULL
WHERE fleet_id = $1 AND next_rules IS NOT NULL AND next_from <= current_date`, fleetID)
	if err != nil {
		return FleetRewards{}, fmt.Errorf("fleet rewards: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fr, nil
	}
	fr, _, err = r.load(ctx, fleetID, fleetName)
	return fr, err
}

// load reads the fleet's settings as stored, and the Monday before which
// weeks are saved. A fleet that never set rewards has them off.
func (r *FleetRewardsRepository) load(ctx context.Context, fleetID, fleetName string) (FleetRewards, *time.Time, error) {
	fr := FleetRewards{FleetID: fleetID, FleetName: fleetName, Rules: RewardRules{Who: "all"}}
	var rules, next []byte
	var closedUntil *time.Time
	err := r.db.QueryRow(ctx, `SELECT enabled, coalesce(display_name,''), coalesce(logo_path,''), coalesce(color,''), rules, next_rules, next_from, active_from, closed_until
FROM fleet_rewards WHERE fleet_id = $1`, fleetID).Scan(&fr.Enabled, &fr.DisplayName, &fr.LogoPath, &fr.Color, &rules, &next, &fr.NextFrom, &fr.ActiveFrom, &closedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return fr, nil, nil
	}
	if err != nil {
		return fr, nil, fmt.Errorf("fleet rewards: %w", err)
	}
	if len(rules) > 2 {
		_ = json.Unmarshal(rules, &fr.Rules)
	}
	if len(next) > 0 {
		var n RewardRules
		if json.Unmarshal(next, &n) == nil {
			fr.NextRules = &n
		}
	}
	return fr, closedUntil, nil
}

// mondayOf is the Monday starting t's week.
func mondayOf(t time.Time) time.Time {
	d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
}

// closeWeeks saves what each rider earned in every finished week not saved
// yet. A week from the waiting change's Monday on used the waiting rules.
func (r *FleetRewardsRepository) closeWeeks(ctx context.Context, fleetUserID string, fr FleetRewards, closedUntil *time.Time) error {
	var thisMonday time.Time
	if err := r.db.QueryRow(ctx, `SELECT date_trunc('week', localtimestamp)`).Scan(&thisMonday); err != nil {
		return fmt.Errorf("close reward weeks: %w", err)
	}
	w := mondayOf(*fr.ActiveFrom)
	if closedUntil != nil && closedUntil.After(w) {
		w = *closedUntil
	}
	if !w.Before(thisMonday) && closedUntil != nil {
		return nil
	}
	type saved struct {
		from time.Time
		r    RiderReward
	}
	var rows []saved
	for ; w.Before(thisMonday); w = w.AddDate(0, 0, 7) {
		f := fr
		if fr.NextRules != nil && fr.NextFrom != nil && !w.Before(*fr.NextFrom) {
			f.Rules, f.ActiveFrom = *fr.NextRules, fr.NextFrom
		}
		wk, err := r.week(ctx, fleetUserID, f, w, w.AddDate(0, 0, 7).Add(-time.Second))
		if err != nil {
			return fmt.Errorf("close reward weeks: %w", err)
		}
		for _, rr := range wk.Riders {
			if rr.Total > 0 {
				rows = append(rows, saved{w, rr})
			}
		}
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("close reward weeks: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, s := range rows {
		if _, err := tx.Exec(ctx, `INSERT INTO fleet_reward_weeks (fleet_id, week_from, rider_id, rider_user_id, daily, rush, streak, best, total)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9) ON CONFLICT DO NOTHING`,
			fr.FleetID, s.from, s.r.RiderID, s.r.UserID, s.r.Daily, s.r.Rush, s.r.Streak, s.r.Best, s.r.Total); err != nil {
			return fmt.Errorf("close reward weeks: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE fleet_rewards SET closed_until = $2::date
WHERE fleet_id = $1 AND (closed_until IS NULL OR closed_until < $2::date)`, fr.FleetID, thisMonday); err != nil {
		return fmt.Errorf("close reward weeks: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("close reward weeks: %w", err)
	}
	return nil
}

// Save stores the fleet's rewards. The first rules a fleet sets start at
// once; later changes start next Monday so riders aren't caught out. The
// name, logo, colour and on/off switch apply straight away.
func (r *FleetRewardsRepository) Save(ctx context.Context, fleetUserID string, in FleetRewards) (FleetRewards, error) {
	id, name, err := r.fleetOf(ctx, fleetUserID)
	if err != nil {
		return FleetRewards{}, err
	}
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	if len(in.DisplayName) > 80 || len(in.LogoPath) > 300 || (in.Color != "" && !colorRe.MatchString(in.Color)) {
		return FleetRewards{}, fmt.Errorf("%w: name, logo or colour", ErrInvalidRewards)
	}
	if err := in.Rules.validate(); err != nil {
		return FleetRewards{}, err
	}
	if in.Enabled && !in.Rules.any() {
		return FleetRewards{}, fmt.Errorf("%w: turn on at least one reward", ErrInvalidRewards)
	}
	cur, err := r.byFleet(ctx, fleetUserID, id, name)
	if err != nil {
		return FleetRewards{}, err
	}
	rj, _ := json.Marshal(in.Rules)
	if cur.ActiveFrom == nil {
		_, err = r.db.Exec(ctx, `
INSERT INTO fleet_rewards (fleet_id, enabled, display_name, logo_path, color, rules, active_from, updated_on, updated_by)
VALUES ($1, $2, nullif($3,''), nullif($4,''), nullif($5,''), $6::jsonb, current_date, localtimestamp, $7)
ON CONFLICT (fleet_id) DO UPDATE SET enabled = $2, display_name = nullif($3,''), logo_path = nullif($4,''), color = nullif($5,''),
  rules = $6::jsonb, active_from = current_date, next_rules = NULL, next_from = NULL, updated_on = localtimestamp, updated_by = $7`,
			id, in.Enabled, in.DisplayName, in.LogoPath, in.Color, string(rj), fleetUserID)
	} else {
		same, _ := json.Marshal(cur.Rules)
		if string(same) == string(rj) {
			// Nothing about the rules changed: drop any waiting change.
			_, err = r.db.Exec(ctx, `UPDATE fleet_rewards SET enabled = $2, display_name = nullif($3,''), logo_path = nullif($4,''),
  color = nullif($5,''), next_rules = NULL, next_from = NULL, updated_on = localtimestamp, updated_by = $6 WHERE fleet_id = $1`,
				id, in.Enabled, in.DisplayName, in.LogoPath, in.Color, fleetUserID)
		} else {
			_, err = r.db.Exec(ctx, `UPDATE fleet_rewards SET enabled = $2, display_name = nullif($3,''), logo_path = nullif($4,''),
  color = nullif($5,''), next_rules = $6::jsonb, next_from = (date_trunc('week', current_date) + interval '7 days')::date,
  updated_on = localtimestamp, updated_by = $7 WHERE fleet_id = $1`,
				id, in.Enabled, in.DisplayName, in.LogoPath, in.Color, string(rj), fleetUserID)
		}
	}
	if err != nil {
		return FleetRewards{}, fmt.Errorf("save fleet rewards: %w", err)
	}
	return r.byFleet(ctx, fleetUserID, id, name)
}

// RiderReward is what one rider has earned from the fleet's rewards in a
// week, and how far they are today.
type RiderReward struct {
	RiderID     string  `json:"rider_id"`
	UserID      string  `json:"user_id"`
	Name        string  `json:"name"`
	Eligible    bool    `json:"eligible"`
	TripsToday  int     `json:"trips_today"`
	NextStep    *int    `json:"next_step,omitempty"` // trips for the next daily bonus today
	NextAmount  float64 `json:"next_amount"`
	EarnedToday float64 `json:"earned_today"`
	Daily       float64 `json:"daily"`
	Rush        float64 `json:"rush"`
	Streak      float64 `json:"streak"`
	Best        float64 `json:"best"` // prize for last week, paid this Monday
	Total       float64 `json:"total"`
	Rank        int     `json:"rank"` // in Best riders this week; 0 = not ranked
	StreakDays  int     `json:"streak_days"`
}

// RewardsWeek is the fleet's rewards for the current week.
type RewardsWeek struct {
	From         string        `json:"from"`
	To           string        `json:"to"`
	Paid         float64       `json:"paid"`
	LimitLeft    *float64      `json:"limit_left,omitempty"`
	LimitReached bool          `json:"limit_reached"`
	RidersEarned int           `json:"riders_earned"`
	Daily        float64       `json:"daily"`
	Rush         float64       `json:"rush"`
	Streak       float64       `json:"streak"`
	Best         float64       `json:"best"`
	Riders       []RiderReward `json:"riders"`
}

type rewardEvent struct {
	at     time.Time
	rider  int
	kind   string
	amount float64
}

// Week works out this week's rewards for every rider in the fleet.
func (r *FleetRewardsRepository) Week(ctx context.Context, fleetUserID string) (FleetRewards, RewardsWeek, error) {
	fr, err := r.Get(ctx, fleetUserID)
	if err != nil {
		return fr, RewardsWeek{}, err
	}
	var from, now time.Time
	if err := r.db.QueryRow(ctx, `SELECT date_trunc('week', localtimestamp), localtimestamp`).Scan(&from, &now); err != nil {
		return fr, RewardsWeek{}, fmt.Errorf("rewards week: %w", err)
	}
	wk, err := r.week(ctx, fleetUserID, fr, from, now)
	return fr, wk, err
}

// week works out the rewards for the week starting on from (a Monday), as
// they stand at now. For a finished week, now is its last second.
func (r *FleetRewardsRepository) week(ctx context.Context, fleetUserID string, fr FleetRewards, from, now time.Time) (RewardsWeek, error) {
	to := from.AddDate(0, 0, 7)
	wk := RewardsWeek{From: from.Format("2006-01-02"), To: from.AddDate(0, 0, 6).Format("2006-01-02"), Riders: []RiderReward{}}

	rows, err := r.db.Query(ctx, `
SELECT dp.id, dp.user_id, coalesce(dp.name,''),
  coalesce((SELECT array_agg(coalesce(o.actual_delivery_time, o.last_updated_on) ORDER BY coalesce(o.actual_delivery_time, o.last_updated_on))
     FROM orders o WHERE o.delivery_person_id = dp.user_id AND lower(o.status) = 'delivered'
       AND coalesce(o.actual_delivery_time, o.last_updated_on) >= $2 AND coalesce(o.actual_delivery_time, o.last_updated_on) < $3), '{}'),
  coalesce((SELECT array_agg(DISTINCT s.started_on::date) FROM rider_online_sessions s
     WHERE s.rider_id = dp.user_id AND s.started_on >= $2::timestamp - interval '30 days' AND s.started_on < $3), '{}')
FROM delivery_profiles dp JOIN delivery_vendor_profiles dv ON dp.vendor_id = dv.id
WHERE dv.user_id = $1 ORDER BY dp.name`, fleetUserID, from, to)
	if err != nil {
		return wk, fmt.Errorf("rewards week: %w", err)
	}
	var trips [][]time.Time
	var online [][]time.Time
	for rows.Next() {
		var rr RiderReward
		var t, d []time.Time
		if err := rows.Scan(&rr.RiderID, &rr.UserID, &rr.Name, &t, &d); err != nil {
			rows.Close()
			return wk, fmt.Errorf("rewards week: %w", err)
		}
		rr.Eligible = fr.Rules.Who != "chosen" || slices.Contains(fr.Rules.Riders, rr.RiderID)
		wk.Riders = append(wk.Riders, rr)
		trips = append(trips, t)
		online = append(online, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return wk, err
	}

	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	rules := fr.Rules
	active := fr.Enabled && fr.ActiveFrom != nil
	var start time.Time
	if active {
		start = *fr.ActiveFrom
		if start.Before(from) {
			start = from
		}
	}
	var events []rewardEvent
	for i := range wk.Riders {
		rr := &wk.Riders[i]
		for _, t := range trips[i] {
			if !t.Before(today) {
				rr.TripsToday++
			}
		}
		if !active || !rr.Eligible {
			continue
		}
		// Daily steps, day by day.
		if rules.Daily.On {
			perDay := map[time.Time][]time.Time{}
			for _, t := range trips[i] {
				if t.Before(start) {
					continue
				}
				d := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
				perDay[d] = append(perDay[d], t)
			}
			for _, ts := range perDay {
				for _, s := range rules.Daily.Steps {
					if len(ts) >= s.Trips {
						events = append(events, rewardEvent{ts[s.Trips-1], i, "daily", s.Amount})
					}
				}
			}
			for _, s := range rules.Daily.Steps {
				if rr.TripsToday < s.Trips {
					n := s.Trips
					rr.NextStep, rr.NextAmount = &n, s.Amount
					break
				}
			}
		}
		// Rush-hour extra on each trip delivered in a window.
		if rules.Rush.On {
			for _, t := range trips[i] {
				if t.Before(start) {
					continue
				}
				hm := t.Format("15:04")
				for _, w := range rules.Rush.Windows {
					if hm >= w.From && hm < w.To {
						events = append(events, rewardEvent{t, i, "rush", w.Extra})
						break
					}
				}
			}
		}
		// Streak: every time the run of online days reaches the target.
		if rules.Streak.On {
			days := map[time.Time]bool{}
			for _, d := range online[i] {
				days[time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)] = true
			}
			for d := start; !d.After(today); d = d.AddDate(0, 0, 1) {
				run := 0
				for k := d; days[time.Date(k.Year(), k.Month(), k.Day(), 0, 0, 0, 0, time.UTC)]; k = k.AddDate(0, 0, -1) {
					run++
				}
				if !d.Before(today) {
					rr.StreakDays = run
				}
				if run > 0 && run%rules.Streak.Days == 0 {
					events = append(events, rewardEvent{d.Add(23*time.Hour + 59*time.Minute), i, "streak", rules.Streak.Amount})
				}
			}
		}
	}

	// Best riders: this week's standing, and last week's prizes paid Monday.
	if scores, err := r.scores.ScoresBetween(ctx, fleetUserID, from, now.Add(time.Microsecond)); err == nil {
		for _, s := range scores {
			for i := range wk.Riders {
				if wk.Riders[i].RiderID == s.RiderID {
					wk.Riders[i].Rank = s.Rank
				}
			}
		}
	}
	if active && rules.Best.On && fr.ActiveFrom != nil && fr.ActiveFrom.Before(from) {
		if last, err := r.scores.ScoresBetween(ctx, fleetUserID, from.AddDate(0, 0, -7), from); err == nil {
			for _, s := range last {
				if s.Rank == 0 || s.Rank > rules.Best.Top {
					continue
				}
				for i := range wk.Riders {
					if wk.Riders[i].RiderID == s.RiderID && wk.Riders[i].Eligible {
						events = append(events, rewardEvent{from, i, "best", rules.Best.Prize})
					}
				}
			}
		}
	}

	// Pay in the order they were earned, up to the weekly limit.
	sort.SliceStable(events, func(a, b int) bool { return events[a].at.Before(events[b].at) })
	limit := rules.WeeklyLimit
	for _, e := range events {
		amt := e.amount
		if limit > 0 {
			amt = math.Min(amt, limit-wk.Paid)
			if amt <= 0 {
				wk.LimitReached = true
				break
			}
		}
		rr := &wk.Riders[e.rider]
		switch e.kind {
		case "daily":
			rr.Daily += amt
			wk.Daily += amt
		case "rush":
			rr.Rush += amt
			wk.Rush += amt
		case "streak":
			rr.Streak += amt
			wk.Streak += amt
		case "best":
			rr.Best += amt
			wk.Best += amt
		}
		rr.Total += amt
		if !e.at.Before(today) {
			rr.EarnedToday += amt
		}
		wk.Paid += amt
	}
	if limit > 0 {
		left := math.Max(0, limit-wk.Paid)
		wk.LimitLeft = &left
		if left == 0 && wk.Paid > 0 {
			wk.LimitReached = true
		}
	}
	for _, rr := range wk.Riders {
		if rr.Total > 0 {
			wk.RidersEarned++
		}
	}
	return wk, nil
}

// RiderRewards is what a rider sees of their fleet's rewards.
type RiderRewards struct {
	FleetRewards
	Me           RiderReward `json:"me"`
	LimitReached bool        `json:"limit_reached"`
	FleetPhone   string      `json:"fleet_phone"`
	FleetRiders  int         `json:"fleet_riders"`
}

// ForRider returns the rider's fleet rewards and their own progress. A rider
// with no fleet gets ErrNoFleet.
func (r *FleetRewardsRepository) ForRider(ctx context.Context, riderUserID string) (RiderRewards, error) {
	var fleetUser, fleetPhone string
	err := r.db.QueryRow(ctx, `SELECT dv.user_id, coalesce(dv.phone,'') FROM delivery_profiles dp
JOIN delivery_vendor_profiles dv ON dp.vendor_id = dv.id WHERE dp.user_id = $1`, riderUserID).Scan(&fleetUser, &fleetPhone)
	if errors.Is(err, pgx.ErrNoRows) {
		return RiderRewards{}, ErrNoFleet
	}
	if err != nil {
		return RiderRewards{}, fmt.Errorf("rider rewards: %w", err)
	}
	fr, wk, err := r.Week(ctx, fleetUser)
	if err != nil {
		return RiderRewards{}, err
	}
	out := RiderRewards{FleetRewards: fr, LimitReached: wk.LimitReached, FleetPhone: fleetPhone, FleetRiders: len(wk.Riders)}
	// Riders see only what's in force, not the fleet's waiting change.
	out.NextRules, out.NextFrom = nil, nil
	for _, rr := range wk.Riders {
		if rr.UserID == riderUserID {
			out.Me = rr
		}
	}
	if !out.Me.Eligible {
		out.Enabled = false
	}
	return out, nil
}

// FleetTotal is everything the fleet's riders have earned in rewards: the
// saved weeks and this week so far. It comes off the fleet's payout. A fleet
// that never set rewards owes none.
func (r *FleetRewardsRepository) FleetTotal(ctx context.Context, fleetUserID string) (float64, error) {
	fr, wk, err := r.Week(ctx, fleetUserID)
	if errors.Is(err, ErrNoFleet) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var past float64
	if err := r.db.QueryRow(ctx, `SELECT coalesce(sum(total), 0)::float8 FROM fleet_reward_weeks WHERE fleet_id = $1`, fr.FleetID).Scan(&past); err != nil {
		return 0, fmt.Errorf("fleet rewards total: %w", err)
	}
	return math.Round((past+wk.Paid)*100) / 100, nil
}

// RiderTotal is everything a rider has earned in fleet rewards: saved weeks
// (in any fleet they were in) and this week so far. It is added to the
// rider's payout.
func (r *FleetRewardsRepository) RiderTotal(ctx context.Context, riderUserID string) (float64, error) {
	me, err := r.ForRider(ctx, riderUserID)
	if err != nil && !errors.Is(err, ErrNoFleet) {
		return 0, err
	}
	var past float64
	if err := r.db.QueryRow(ctx, `SELECT coalesce(sum(total), 0)::float8 FROM fleet_reward_weeks WHERE rider_user_id = $1`, riderUserID).Scan(&past); err != nil {
		return 0, fmt.Errorf("rider rewards total: %w", err)
	}
	return math.Round((past+me.Me.Total)*100) / 100, nil
}
