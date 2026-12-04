package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrRiderNotInFleet: the rider isn't one of the caller's riders.
var ErrRiderNotInFleet = errors.New("rider not in your fleet")

// Score weights (out of 100), as the fleet's Best riders screen explains them.
const (
	scoreTrips      = 30.0
	scoreOnTime     = 25.0
	scoreAccepted   = 15.0
	scoreHours      = 15.0
	scoreRating     = 10.0
	scoreComplaints = 5.0
)

// RiderScore is one rider's numbers for a period and the score they make.
type RiderScore struct {
	RiderID       string     `json:"rider_id"` // delivery_profiles.id
	UserID        string     `json:"user_id"`
	Name          string     `json:"name"`
	Phone         string     `json:"phone"`
	VehicleType   string     `json:"vehicle_type"`
	VehicleNumber string     `json:"vehicle_number"`
	LicenseNumber string     `json:"license_number"`
	KYCStatus     string     `json:"kyc_status"`
	IsOnline      bool       `json:"is_online"`
	IsActive      bool       `json:"is_active"`
	Joined        time.Time  `json:"joined"`
	Trips         int        `json:"trips"`
	OnTimePct     *float64   `json:"on_time_pct"` // nil until a trip with a promised time
	AcceptedPct   float64    `json:"accepted_pct"`
	HoursOnline   float64    `json:"hours_online"`
	Rating        *float64   `json:"rating"`
	RatingCount   int        `json:"rating_count"`
	Complaints    int        `json:"complaints"` // found to be the rider's fault
	Score         *int       `json:"score"`      // nil until the rider finishes a trip
	Rank          int        `json:"rank"`       // 0 = not ranked
	EarningsWeek  float64    `json:"earnings_week"`
	EarningsAll   float64    `json:"earnings_all"`
	LastOnline    *time.Time `json:"last_online,omitempty"`
}

// FleetScoreRepository ranks a fleet's riders on what they did: trips, on
// time, requests taken (rider_request_log), hours online
// (rider_online_sessions), rating and complaints.
type FleetScoreRepository struct {
	db *pgxpool.Pool
}

func NewFleetScoreRepository(db *pgxpool.Pool) *FleetScoreRepository {
	return &FleetScoreRepository{db: db}
}

// periodBounds is where week (Monday), month and all-time periods begin, by
// the database's own clock. $3 and $4, when set, give the bounds instead.
const periodBounds = `bounds AS (
  SELECT coalesce($3::timestamp, CASE $2 WHEN 'month' THEN date_trunc('month', localtimestamp)
                 WHEN 'all' THEN timestamp '2000-01-01'
                 WHEN 'last_week' THEN date_trunc('week', localtimestamp) - interval '7 days'
                 ELSE date_trunc('week', localtimestamp) END) AS f,
         coalesce($4::timestamp, CASE $2 WHEN 'last_week' THEN date_trunc('week', localtimestamp) ELSE localtimestamp END) AS t)`

// FleetScores ranks the fleet's riders for a period: week, last_week, month
// or all.
func (r *FleetScoreRepository) FleetScores(ctx context.Context, fleetUserID, period string) ([]RiderScore, error) {
	return r.scores(ctx, fleetUserID, period, nil, nil)
}

// ScoresBetween ranks the fleet's riders on what they did from from up to
// (not including) to.
func (r *FleetScoreRepository) ScoresBetween(ctx context.Context, fleetUserID string, from, to time.Time) ([]RiderScore, error) {
	t := to.Add(-time.Microsecond)
	return r.scores(ctx, fleetUserID, "", &from, &t)
}

// RiderScorecard is one of the fleet's riders, ranked against the rest.
func (r *FleetScoreRepository) RiderScorecard(ctx context.Context, fleetUserID, riderID, period string) (RiderScore, error) {
	all, err := r.scores(ctx, fleetUserID, period, nil, nil)
	if err != nil {
		return RiderScore{}, err
	}
	for _, s := range all {
		if s.RiderID == riderID {
			return s, nil
		}
	}
	return RiderScore{}, ErrRiderNotInFleet
}

func (r *FleetScoreRepository) scores(ctx context.Context, fleetUserID, period string, from, to *time.Time) ([]RiderScore, error) {
	rows, err := r.db.Query(ctx, `
WITH `+periodBounds+`,
riders AS (
  SELECT dp.id, dp.user_id, coalesce(dp.name,''), coalesce(dp.phone,''), coalesce(dp.vehicle_type,''),
         coalesce(dp.vehicle_number,''), coalesce(dp.license_number,''), coalesce(dp.kyc_status,''),
         coalesce(dp.is_online,false), coalesce(dp.is_active,false), dp.created_on
  FROM delivery_profiles dp JOIN delivery_vendor_profiles dv ON dp.vendor_id = dv.id
  WHERE dv.user_id = $1)
SELECT r.*,
  (SELECT count(*) FROM orders o, bounds b WHERE o.delivery_person_id = r.user_id AND lower(o.status) = 'delivered'
     AND coalesce(o.actual_delivery_time, o.last_updated_on) BETWEEN b.f AND b.t)::int,
  (SELECT count(*) FROM orders o, bounds b WHERE o.delivery_person_id = r.user_id AND lower(o.status) = 'delivered'
     AND o.estimated_delivery_time IS NOT NULL AND o.actual_delivery_time IS NOT NULL
     AND o.actual_delivery_time BETWEEN b.f AND b.t)::int,
  (SELECT count(*) FROM orders o, bounds b WHERE o.delivery_person_id = r.user_id AND lower(o.status) = 'delivered'
     AND o.actual_delivery_time <= o.estimated_delivery_time AND o.actual_delivery_time BETWEEN b.f AND b.t)::int,
  (SELECT count(*) FILTER (WHERE action = 'claimed') FROM rider_request_log l, bounds b WHERE l.rider_id = r.user_id AND l.created_on BETWEEN b.f AND b.t)::int,
  (SELECT count(*) FILTER (WHERE action = 'skipped') FROM rider_request_log l, bounds b WHERE l.rider_id = r.user_id AND l.created_on BETWEEN b.f AND b.t)::int,
  (SELECT coalesce(sum(extract(epoch FROM least(coalesce(s.ended_on, localtimestamp), b.t) - greatest(s.started_on, b.f))), 0)
     FROM rider_online_sessions s, bounds b WHERE s.rider_id = r.user_id AND coalesce(s.ended_on, localtimestamp) > b.f AND s.started_on < b.t)::float8,
  (SELECT avg(rating)::float8 FROM ratings WHERE entity_type = 'delivery' AND entity_id = r.user_id),
  (SELECT count(*) FROM ratings WHERE entity_type = 'delivery' AND entity_id = r.user_id)::int,
  (SELECT count(*) FROM complaints c JOIN orders o ON o.id = c.order_id, bounds b
     WHERE o.delivery_person_id = r.user_id AND c.culprit = 'rider' AND c.created_on BETWEEN b.f AND b.t)::int,
  (SELECT count(*) FROM orders o WHERE o.delivery_person_id = r.user_id AND lower(o.status) = 'delivered'
     AND coalesce(o.actual_delivery_time, o.last_updated_on) >= date_trunc('week', localtimestamp))::int,
  (SELECT count(*) FROM orders o WHERE o.delivery_person_id = r.user_id AND lower(o.status) = 'delivered')::int,
  (SELECT max(coalesce(s.ended_on, localtimestamp)) FROM rider_online_sessions s WHERE s.rider_id = r.user_id)
FROM riders r`, fleetUserID, period, from, to)
	if err != nil {
		return nil, fmt.Errorf("fleet scores: %w", err)
	}
	defer rows.Close()
	out := []RiderScore{}
	for rows.Next() {
		var (
			s                               RiderScore
			timed, onTime, claimed, skipped int
			seconds                         float64
			tripsWeek, tripsAll             int
		)
		if err := rows.Scan(&s.RiderID, &s.UserID, &s.Name, &s.Phone, &s.VehicleType, &s.VehicleNumber, &s.LicenseNumber,
			&s.KYCStatus, &s.IsOnline, &s.IsActive, &s.Joined, &s.Trips, &timed, &onTime, &claimed, &skipped, &seconds,
			&s.Rating, &s.RatingCount, &s.Complaints, &tripsWeek, &tripsAll, &s.LastOnline); err != nil {
			return nil, fmt.Errorf("fleet scores: %w", err)
		}
		if timed > 0 {
			p := round1(float64(onTime) / float64(timed) * 100)
			s.OnTimePct = &p
		}
		s.AcceptedPct = 100
		if claimed+skipped > 0 {
			s.AcceptedPct = round1(float64(claimed) / float64(claimed+skipped) * 100)
		}
		s.HoursOnline = round1(seconds / 3600)
		s.EarningsWeek = float64(tripsWeek) * deliveryFeePerTrip
		s.EarningsAll = float64(tripsAll) * deliveryFeePerTrip
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rankRiders(out)
	return out, nil
}

// rankRiders scores riders who finished a trip and ranks them, best first;
// trips and hours count against the fleet's best rider in the period.
func rankRiders(rs []RiderScore) {
	var topTrips int
	var topHours float64
	for _, s := range rs {
		topTrips = max(topTrips, s.Trips)
		topHours = math.Max(topHours, s.HoursOnline)
	}
	for i := range rs {
		s := &rs[i]
		if s.Trips == 0 {
			continue
		}
		v := scoreTrips * float64(s.Trips) / float64(topTrips)
		onTime := 100.0
		if s.OnTimePct != nil {
			onTime = *s.OnTimePct
		}
		v += scoreOnTime * onTime / 100
		v += scoreAccepted * s.AcceptedPct / 100
		if topHours > 0 {
			v += scoreHours * s.HoursOnline / topHours
		}
		rating := 5.0 // no ratings yet counts as no bad ratings
		if s.Rating != nil {
			rating = *s.Rating
		}
		v += scoreRating * rating / 5
		v += scoreComplaints * math.Max(0, 1-float64(s.Complaints)/float64(s.Trips))
		n := int(math.Round(v))
		s.Score = &n
	}
	sort.SliceStable(rs, func(a, b int) bool {
		sa, sb := rs[a].Score, rs[b].Score
		switch {
		case sa != nil && sb != nil:
			return *sa > *sb
		case sa != nil:
			return true
		case sb != nil:
			return false
		}
		return rs[a].Name < rs[b].Name
	})
	rank := 0
	for i := range rs {
		if rs[i].Score != nil {
			rank++
			rs[i].Rank = rank
		}
	}
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }
