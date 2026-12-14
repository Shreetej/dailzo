package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"dailzo/models"
)

// DeliveryAnalyticsRepository powers the delivery-partner intelligence dashboard
// (earnings, SLA, peak-time/zone insights, payout). Everything is derived from
// the orders assigned to the partner (orders.delivery_person_id = user) plus the
// delivery_profiles row. Where the schema has no event stream to derive a metric
// truthfully (shift sessions, offer accept/decline), a transparent heuristic is
// used and noted — the demand signals (peak hours, zones, trips, earnings) are
// all real.
type DeliveryAnalyticsRepository struct {
	db      *pgxpool.Pool
	rewards *FleetRewardsRepository
}

func NewDeliveryAnalyticsRepository(db *pgxpool.Pool) *DeliveryAnalyticsRepository {
	return &DeliveryAnalyticsRepository{db: db, rewards: NewFleetRewardsRepository(db)}
}

const (
	deliveryFeePerTrip = 12.0 // SAR the partner earns per completed delivery
	avgMinutesPerTrip  = 35   // estimate for online-time / hourly derivations
)

// DeliveryKpi mirrors the app's DeliveryKpi model. online_hours is a
// preformatted string ("2h 20m") — the app model types it as String.
type DeliveryKpi struct {
	TodayEarnings     float64 `json:"today_earnings"`
	CompletedTrips    int     `json:"completed_trips"`
	OnlineHours       string  `json:"online_hours"`
	AcceptanceRatePct float64 `json:"acceptance_rate_pct"`
	OnlineMinutes     int     `json:"online_minutes"`
}

// Kpis computes today's earnings + lifetime completion metrics for the partner.
func (r *DeliveryAnalyticsRepository) Kpis(ctx context.Context, partnerID string) (DeliveryKpi, error) {
	var delivered, deliveredToday int
	var tipsToday float64
	// "Today" is the market's day (Riyadh), not the server's: from midnight
	// to 3 am it used to count the day before.
	err := r.db.QueryRow(ctx, `
		SELECT
		  count(*) FILTER (WHERE lower(status) = 'delivered'),
		  count(*) FILTER (WHERE lower(status) = 'delivered' AND `+orderMarketDay+` = (now() AT TIME ZONE $2)::date),
		  coalesce(sum(coalesce(tip, 0)) FILTER (WHERE lower(status) = 'delivered'
		                   AND `+orderMarketDay+` = (now() AT TIME ZONE $2)::date), 0)::float8
		FROM orders o WHERE delivery_person_id = $1`, partnerID, models.MarketLocation().String()).Scan(&delivered, &deliveredToday, &tipsToday)
	if err != nil {
		return DeliveryKpi{}, err
	}
	// Accepted: the requests the rider took, of those they took or skipped.
	// It was delivered / assigned, so an order still on its way counted as
	// one not accepted, and home read 0% right after a first accept.
	var took, skipped int
	if err := r.db.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE action = 'claimed'), count(*) FILTER (WHERE action = 'skipped')
		FROM rider_request_log WHERE rider_id = $1`, partnerID).Scan(&took, &skipped); err != nil {
		return DeliveryKpi{}, fmt.Errorf("rider requests: %w", err)
	}
	acceptance := 100.0
	if took+skipped > 0 {
		acceptance = float64(took) / float64(took+skipped) * 100
	}
	onlineMinutes := delivered * avgMinutesPerTrip
	return DeliveryKpi{
		TodayEarnings:     float64(deliveredToday)*deliveryFeePerTrip + tipsToday,
		CompletedTrips:    delivered,
		OnlineHours:       fmt.Sprintf("%dh %dm", onlineMinutes/60, onlineMinutes%60),
		AcceptanceRatePct: acceptance,
		OnlineMinutes:     onlineMinutes,
	}, nil
}

// DeliveryEarning is one day's earnings for the weekly chart.
type DeliveryEarning struct {
	Day    string  `json:"day"`
	Amount float64 `json:"amount"`
	// Tips customers added to that day's delivered orders.
	Tips float64 `json:"tips"`
}

// orderMarketDay is an order's date in the market's time zone ($2).
const orderMarketDay = `((o.order_date AT TIME ZONE current_setting('TimeZone')) AT TIME ZONE $2)::date`

// WeeklyEarnings returns a dense 7-day series (oldest→newest) so the chart is
// never sparse; each day's amount = delivered trips that day × fee.
func (r *DeliveryAnalyticsRepository) WeeklyEarnings(ctx context.Context, partnerID string) ([]DeliveryEarning, error) {
	loc := models.MarketLocation()
	rows, err := r.db.Query(ctx, `
		SELECT `+orderMarketDay+` AS d, count(*), coalesce(sum(coalesce(o.tip, 0)), 0)::float8
		FROM orders o
		WHERE o.delivery_person_id = $1 AND lower(o.status) = 'delivered'
		  AND `+orderMarketDay+` >= (now() AT TIME ZONE $2)::date - 6
		GROUP BY 1`, partnerID, loc.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byDay := map[string]int{}
	tips := map[string]float64{}
	for rows.Next() {
		var d time.Time
		var n int
		var t float64
		if err := rows.Scan(&d, &n, &t); err != nil {
			return nil, err
		}
		byDay[d.Format("2006-01-02")] = n
		tips[d.Format("2006-01-02")] = t
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	now := time.Now().In(loc)
	out := make([]DeliveryEarning, 0, 7)
	for i := 6; i >= 0; i-- {
		d := now.AddDate(0, 0, -i)
		key := d.Format("2006-01-02")
		out = append(out, DeliveryEarning{
			Day:    d.Format("Mon"),
			Amount: float64(byDay[key]) * deliveryFeePerTrip,
			Tips:   math.Round(tips[key]*100) / 100,
		})
	}
	return out, nil
}

// DeliverySlaKpi mirrors the app's DeliverySlaKpi model.
type DeliverySlaKpi struct {
	AvgPickupDelay   float64 `json:"avg_pickup_delay"`
	AvgDeliveryDelay float64 `json:"avg_delivery_delay"`
	OnTimePct        float64 `json:"on_time_pct"`
	BreachCount      int     `json:"breach_count"`
	IdleTimeMins     int     `json:"idle_time_mins"`
}

// SlaKpis computes on-time performance from estimated vs actual delivery times.
// When timing data is absent (nulls), it honestly reports a clean sheet
// (100% on-time, no breaches) rather than fabricating delays.
func (r *DeliveryAnalyticsRepository) SlaKpis(ctx context.Context, partnerID string) (DeliverySlaKpi, error) {
	var timed, onTime int
	var avgDelay *float64
	err := r.db.QueryRow(ctx, `
		SELECT
		  count(*) FILTER (WHERE estimated_delivery_time IS NOT NULL AND actual_delivery_time IS NOT NULL),
		  count(*) FILTER (WHERE actual_delivery_time IS NOT NULL AND estimated_delivery_time IS NOT NULL
		                   AND actual_delivery_time <= estimated_delivery_time),
		  avg(EXTRACT(EPOCH FROM (actual_delivery_time - estimated_delivery_time)) / 60.0)
		    FILTER (WHERE actual_delivery_time IS NOT NULL AND estimated_delivery_time IS NOT NULL)
		FROM orders
		WHERE delivery_person_id = $1 AND lower(status) = 'delivered'`, partnerID).
		Scan(&timed, &onTime, &avgDelay)
	if err != nil {
		return DeliverySlaKpi{}, err
	}
	sla := DeliverySlaKpi{OnTimePct: 100.0}
	if timed > 0 {
		sla.OnTimePct = float64(onTime) / float64(timed) * 100
		sla.BreachCount = timed - onTime
		if avgDelay != nil && *avgDelay > 0 {
			sla.AvgDeliveryDelay = *avgDelay
		}
	}
	return sla, nil
}

// DeliveryEarningsInsight mirrors the app's model (peak zones/shifts).
type DeliveryEarningsInsight struct {
	BestZones         []string `json:"best_zones"`
	BestShifts        []string `json:"best_shifts"`
	AvgHourly         float64  `json:"avg_hourly"`
	ExpectedUpliftPct float64  `json:"expected_uplift_pct"`
}

// shiftLabel buckets an hour-of-day into a human shift name.
func shiftLabel(hour int) string {
	switch {
	case hour >= 6 && hour < 11:
		return "Breakfast (6–11 AM)"
	case hour >= 11 && hour < 15:
		return "Lunch (11 AM–3 PM)"
	case hour >= 15 && hour < 18:
		return "Afternoon (3–6 PM)"
	case hour >= 18 && hour < 23:
		return "Dinner (6–11 PM)"
	default:
		return "Late night (11 PM–6 AM)"
	}
}

// EarningsInsights derives the partner's best zones (busiest delivery areas) and
// best shifts (busiest hours) from their real order history.
func (r *DeliveryAnalyticsRepository) EarningsInsights(ctx context.Context, partnerID string) (DeliveryEarningsInsight, error) {
	out := DeliveryEarningsInsight{
		BestZones:         []string{},
		BestShifts:        []string{},
		AvgHourly:         deliveryFeePerTrip / (float64(avgMinutesPerTrip) / 60.0),
		ExpectedUpliftPct: 15,
	}
	// Best zones: busiest delivery_address areas.
	zrows, err := r.db.Query(ctx, `
		SELECT trim(delivery_address), count(*) c
		FROM orders
		WHERE delivery_person_id = $1 AND lower(status) = 'delivered'
		  AND delivery_address IS NOT NULL AND trim(delivery_address) <> ''
		GROUP BY 1 ORDER BY c DESC LIMIT 3`, partnerID)
	if err != nil {
		return out, err
	}
	for zrows.Next() {
		var z string
		var c int
		if err := zrows.Scan(&z, &c); err != nil {
			zrows.Close()
			return out, err
		}
		out.BestZones = append(out.BestZones, z)
	}
	zrows.Close()
	// Best shifts: busiest hour buckets.
	hrows, err := r.db.Query(ctx, `
		SELECT EXTRACT(HOUR FROM order_date)::int h, count(*) c
		FROM orders
		WHERE delivery_person_id = $1 AND lower(status) = 'delivered'
		GROUP BY 1 ORDER BY c DESC LIMIT 2`, partnerID)
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for hrows.Next() {
		var h, c int
		if err := hrows.Scan(&h, &c); err != nil {
			hrows.Close()
			return out, err
		}
		lbl := shiftLabel(h)
		if !seen[lbl] {
			seen[lbl] = true
			out.BestShifts = append(out.BestShifts, lbl)
		}
	}
	hrows.Close()
	return out, nil
}

// DeliveryShift mirrors the app's model.
type DeliveryShift struct {
	Label    string  `json:"label"`
	Hours    string  `json:"hours"`
	Trips    int     `json:"trips"`
	Earnings float64 `json:"earnings"`
}

// Shifts buckets the partner's delivered orders into named shifts with trips +
// earnings, so the earnings screen shows real per-shift performance.
func (r *DeliveryAnalyticsRepository) Shifts(ctx context.Context, partnerID string) ([]DeliveryShift, error) {
	buckets := []struct {
		label, hours string
		lo, hi       int
	}{
		{"Breakfast", "6 AM–11 AM", 6, 11},
		{"Lunch", "11 AM–3 PM", 11, 15},
		{"Afternoon", "3 PM–6 PM", 15, 18},
		{"Dinner", "6 PM–11 PM", 18, 23},
	}
	rows, err := r.db.Query(ctx, `
		SELECT EXTRACT(HOUR FROM order_date)::int h, count(*)
		FROM orders
		WHERE delivery_person_id = $1 AND lower(status) = 'delivered'
		GROUP BY 1`, partnerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byHour := map[int]int{}
	for rows.Next() {
		var h, c int
		if err := rows.Scan(&h, &c); err != nil {
			return nil, err
		}
		byHour[h] = c
	}
	out := make([]DeliveryShift, 0, len(buckets))
	for _, b := range buckets {
		trips := 0
		for h := b.lo; h < b.hi; h++ {
			trips += byHour[h]
		}
		out = append(out, DeliveryShift{
			Label:    b.label,
			Hours:    b.hours,
			Trips:    trips,
			Earnings: float64(trips) * deliveryFeePerTrip,
		})
	}
	return out, nil
}

// DeliveryRecommendation mirrors the app's model.
type DeliveryRecommendation struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Message  string `json:"message"`
	Type     string `json:"type"`
	Priority string `json:"priority"`
	CtaRoute string `json:"cta_route"`
}

// Recommendations generates actionable tips from the partner's own data:
// go online, lean into the best shift, and revisit the best zone.
func (r *DeliveryAnalyticsRepository) Recommendations(ctx context.Context, partnerID string) ([]DeliveryRecommendation, error) {
	out := []DeliveryRecommendation{}

	var isOnline *bool
	_ = r.db.QueryRow(ctx, `SELECT is_online FROM delivery_profiles WHERE user_id = $1`, partnerID).Scan(&isOnline)
	if isOnline != nil && !*isOnline {
		out = append(out, DeliveryRecommendation{
			ID: "rec-online", Title: "Go online", Type: "availability", Priority: "high",
			Message:  "You're offline — go online to start receiving delivery requests.",
			CtaRoute: "/delivery",
		})
	}

	ins, _ := r.EarningsInsights(ctx, partnerID)
	if len(ins.BestShifts) > 0 {
		out = append(out, DeliveryRecommendation{
			ID: "rec-shift", Title: "Ride your peak shift", Type: "earnings", Priority: "medium",
			Message:  fmt.Sprintf("Your busiest window is %s — be online then to maximise trips.", ins.BestShifts[0]),
			CtaRoute: "/delivery/earnings",
		})
	}
	if len(ins.BestZones) > 0 {
		out = append(out, DeliveryRecommendation{
			ID: "rec-zone", Title: "Work your best zone", Type: "earnings", Priority: "low",
			Message:  fmt.Sprintf("%s is where you complete the most deliveries — position there between orders.", ins.BestZones[0]),
			CtaRoute: "/delivery/earnings",
		})
	}
	return out, nil
}

// PayoutSummary returns the partner's pending payout (delivered trips since
// their fleet's last weekly statement × fee, plus the rewards their fleet
// gave them), dated to the next reconciliation run.
func (r *DeliveryAnalyticsRepository) PayoutSummary(ctx context.Context, partnerID string) (TripsPayoutSummary, error) {
	// Trips no weekly statement of the rider's fleet has covered yet: it
	// counted every trip ever, so "next payout" kept growing after paydays.
	var trips int
	if err := r.db.QueryRow(ctx, `
		WITH since AS (
		  SELECT coalesce(max(s.week_start) + 7, '1970-01-01'::date)::timestamp AS t
		  FROM payout_statements s JOIN delivery_profiles dp ON s.partner_type = 'fleet' AND s.partner_id = dp.vendor_id
		  WHERE dp.user_id = $1)
		SELECT count(*) FROM orders o, since
		WHERE o.delivery_person_id = $1 AND lower(o.status) = 'delivered'
		  AND coalesce((SELECT max(e.timestamp) FROM delivery_trace_events e WHERE e.order_id = o.id AND e.status = 'delivered'),
		               o.status_changed_on, o.last_updated_on) >= since.t`, partnerID).Scan(&trips); err != nil {
		return TripsPayoutSummary{}, err
	}
	tripsAmount := float64(trips) * deliveryFeePerTrip
	// Rewards from the rider's fleet are paid on top of their trips.
	rewards, err := r.rewards.RiderTotal(ctx, partnerID)
	if err != nil {
		return TripsPayoutSummary{}, fmt.Errorf("rider rewards: %w", err)
	}
	amount := math.Round((tripsAmount+rewards)*100) / 100

	date, err := nextPayoutDate(ctx, r.db)
	if err != nil {
		return TripsPayoutSummary{}, err
	}
	status := "pending"
	if amount > 0 {
		status = "scheduled"
	}
	return TripsPayoutSummary{
		PayoutSummary: PayoutSummary{NextPayoutDate: date.Format("2006-01-02"), Amount: amount, Status: status},
		TripsAmount:   tripsAmount,
		Rewards:       rewards,
	}, nil
}

// SetOnline persists the partner's online/offline switch on delivery_profiles.
// SetOnline flips a rider's on-shift flag. Going online additionally
// requires is_active = true (approved by their fleet/platform) — is_online
// alone previously had no such gate, so a rider stuck at "pending approval"
// could still mark themselves online and, via PostDeliveryAvailableClaim's
// separate check, would only then discover they couldn't claim anything;
// this makes going offline the only thing an unapproved rider can do here.
func (r *DeliveryAnalyticsRepository) SetOnline(ctx context.Context, partnerID string, online bool) error {
	if online {
		if blocked, err := RiderFleetSuspended(ctx, r.db, partnerID); err != nil {
			return err
		} else if blocked {
			return ErrFleetSuspended
		}
		var suspended bool
		if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM delivery_profiles dp JOIN partner_actions a
  ON a.partner_type = 'rider' AND a.partner_id = dp.id AND a.action = 'suspend' AND `+liveActionSQL+`
WHERE dp.user_id = $1)`, partnerID).Scan(&suspended); err != nil {
			return fmt.Errorf("check suspension: %w", err)
		}
		if suspended {
			return ErrRiderSuspended
		}
	}
	if !online {
		var holding int
		if err := r.db.QueryRow(ctx, `SELECT count(*) FROM orders o WHERE o.delivery_person_id = $1 AND `+openOrderSQL,
			partnerID).Scan(&holding); err != nil {
			return fmt.Errorf("check held orders: %w", err)
		}
		if holding > 0 {
			return ErrHoldingOrders
		}
	}
	query := `UPDATE delivery_profiles SET is_online = $2, last_updated_on = CURRENT_TIMESTAMP WHERE user_id = $1`
	if online {
		query += ` AND is_active = true`
	}
	tag, err := r.db.Exec(ctx, query, partnerID, online)
	if err != nil {
		return err
	}
	if online && tag.RowsAffected() == 0 {
		return errors.New("your delivery registration is still pending approval")
	}
	// Each online stretch is kept for the fleet's "hours online".
	if online {
		_, err = r.db.Exec(ctx, `INSERT INTO rider_online_sessions (rider_id)
			SELECT $1::varchar WHERE NOT EXISTS (SELECT 1 FROM rider_online_sessions WHERE rider_id = $1::varchar AND ended_on IS NULL)`, partnerID)
	} else {
		_, err = r.db.Exec(ctx, `UPDATE rider_online_sessions SET ended_on = localtimestamp WHERE rider_id = $1 AND ended_on IS NULL`, partnerID)
	}
	if err != nil {
		return fmt.Errorf("record online time: %w", err)
	}
	return nil
}

// GetOnline reads the partner's online flag (defaults false if no profile).
func (r *DeliveryAnalyticsRepository) GetOnline(ctx context.Context, partnerID string) (bool, error) {
	var online *bool
	err := r.db.QueryRow(ctx, `SELECT is_online FROM delivery_profiles WHERE user_id = $1`, partnerID).Scan(&online)
	if err != nil || online == nil {
		return false, nil
	}
	return *online, nil
}
