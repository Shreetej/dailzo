package repository

import (
	"context"
	"dailzo/models"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrDeliveryProfileNotFound means the rider genuinely has no profile row,
// as opposed to the lookup itself failing. Handlers map only this to 404.
var ErrDeliveryProfileNotFound = errors.New("delivery profile not found")

// DeliveryRepository handles delivery partner data operations
type DeliveryRepository struct {
	db *pgxpool.Pool
}

// NewDeliveryRepository creates a new delivery repository
// DB is the pool, for checks shared with other repositories.
func (r *DeliveryRepository) DB() *pgxpool.Pool { return r.db }

func NewDeliveryRepository(db *pgxpool.Pool) *DeliveryRepository {
	return &DeliveryRepository{db: db}
}

// CreateProfile creates a new delivery partner profile
func (r *DeliveryRepository) CreateProfile(ctx context.Context, profile *models.DeliveryProfileCreate) (string, error) {
	id := GetIdToRecord("DLVR")
	query := `
		INSERT INTO delivery_profiles (
			id, user_id, name, phone, city, vehicle_type, vehicle_number,
			license_number, kyc_status, rating, total_trips, is_online,
			created_on, last_updated_on
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'pending', 0.0, 0, false, $9, $9)
		RETURNING id`

	now := time.Now()
	err := r.db.QueryRow(ctx, query,
		id, profile.UserID, profile.Name, profile.Phone, profile.City,
		profile.VehicleType, profile.VehicleNumber, profile.LicenseNumber, now,
	).Scan(&id)

	if err != nil {
		return "", fmt.Errorf("failed to create delivery profile: %w", err)
	}
	return id, nil
}

// GetProfileByUserID gets delivery profile by user ID
func (r *DeliveryRepository) GetProfileByUserID(ctx context.Context, userID string) (*models.DeliveryProfile, error) {
	// working_hours is NOT a delivery_profiles column — it only ever existed
	// on grocery_profiles (migrations/001_new_tables.sql). Selecting it here
	// made this query fail outright with "column working_hours does not
	// exist", and because GetDeliveryProfile reports every error as 404, the
	// rider's entire profile surface answered "Delivery profile not found"
	// even with a perfectly good row in the table.
	query := `
		SELECT id, user_id, name, phone, city, vehicle_type, vehicle_number,
			license_number, kyc_status, kyc_documents, rating, total_trips,
			is_online, current_lat, current_lng, last_location_update,
			vendor_id, is_active, created_on, last_updated_on
		FROM delivery_profiles
		WHERE user_id = $1`

	var profile models.DeliveryProfile
	err := r.db.QueryRow(ctx, query, userID).Scan(
		&profile.ID, &profile.UserID, &profile.Name, &profile.Phone, &profile.City,
		&profile.VehicleType, &profile.VehicleNumber, &profile.LicenseNumber,
		&profile.KYCStatus, &profile.KYCDocuments, &profile.Rating, &profile.TotalTrips,
		&profile.IsOnline, &profile.CurrentLat, &profile.CurrentLng, &profile.LastLocationUpdate,
		&profile.VendorID, &profile.IsActive,
		&profile.CreatedOn, &profile.LastUpdatedOn,
	)

	if err == pgx.ErrNoRows {
		return nil, ErrDeliveryProfileNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get delivery profile: %w", err)
	}
	return &profile, nil
}

// GetProfileByID gets delivery profile by profile ID
func (r *DeliveryRepository) GetProfileByID(ctx context.Context, id string) (*models.DeliveryProfile, error) {
	query := `
		SELECT id, user_id, name, phone, city, vehicle_type, vehicle_number,
			license_number, kyc_status, kyc_documents, rating, total_trips,
			is_online, current_lat, current_lng, last_location_update,
			created_on, last_updated_on
		FROM delivery_profiles
		WHERE id = $1`

	var profile models.DeliveryProfile
	err := r.db.QueryRow(ctx, query, id).Scan(
		&profile.ID, &profile.UserID, &profile.Name, &profile.Phone, &profile.City,
		&profile.VehicleType, &profile.VehicleNumber, &profile.LicenseNumber,
		&profile.KYCStatus, &profile.KYCDocuments, &profile.Rating, &profile.TotalTrips,
		&profile.IsOnline, &profile.CurrentLat, &profile.CurrentLng, &profile.LastLocationUpdate,
		&profile.CreatedOn, &profile.LastUpdatedOn,
	)

	if err == pgx.ErrNoRows {
		return nil, ErrDeliveryProfileNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get delivery profile: %w", err)
	}
	return &profile, nil
}

// GetDailyKpis gets daily KPIs for a delivery partner
func (r *DeliveryRepository) GetDailyKpis(ctx context.Context, userID string, date time.Time) (*models.DeliveryKpi, error) {
	// First get the delivery profile ID
	profile, err := r.GetProfileByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}

	query := `
		SELECT id, delivery_person_id, date, today_earnings, completed_trips,
			online_minutes, acceptance_rate, on_time_rate, avg_delivery_time_mins,
			total_distance_km
		FROM daily_delivery_kpis
		WHERE delivery_person_id = $1 AND date = $2`

	var kpi models.DeliveryKpi
	err = r.db.QueryRow(ctx, query, profile.ID, date.Format("2006-01-02")).Scan(
		&kpi.ID, &kpi.DeliveryPersonID, &kpi.Date, &kpi.TodayEarnings,
		&kpi.CompletedTrips, &kpi.OnlineMinutes, &kpi.AcceptanceRatePct,
		&kpi.OnTimeRate, &kpi.AvgDeliveryTimeMins, &kpi.TotalDistanceKm,
	)

	if err == pgx.ErrNoRows {
		// Return empty KPIs if none exist for today
		return &models.DeliveryKpi{
			DeliveryPersonID:  profile.ID,
			Date:              date.Format("2006-01-02"),
			TodayEarnings:     0,
			CompletedTrips:    0,
			OnlineMinutes:     0,
			AcceptanceRatePct: 0,
		}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get daily kpis: %w", err)
	}

	// Format online hours string
	hours := kpi.OnlineMinutes / 60
	mins := kpi.OnlineMinutes % 60
	kpi.OnlineHours = fmt.Sprintf("%dh %dm", hours, mins)

	return &kpi, nil
}

// GetActiveTask gets the current active delivery task for a partner
func (r *DeliveryRepository) GetActiveTask(ctx context.Context, userID string) (*models.DeliveryTask, error) {
	profile, err := r.GetProfileByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}

	// Derive the active task directly from the assigned order — this is the
	// authoritative source (orders.status is what vendor/delivery/customer all
	// read) and avoids null-scan fragility in the delivery_tasks table.
	// orders.delivery_person_id is a users(id) FK (confirmed against the live
	// schema: orders_delivery_person_id_fkey references users, not
	// delivery_profiles) — so this filters on userID, not profile.ID, which
	// are different values for any profile created via CreateProfile's "DLVR"
	// id scheme.
	var orderID, status, restaurantName, deliveryAddr string
	var assignedAt time.Time
	var cashDue float64
	err = r.db.QueryRow(ctx, `
		SELECT id, status, COALESCE(restaurant_name,''), COALESCE(delivery_address,''),
		       COALESCE(last_updated_on, order_date, NOW()),
		       COALESCE((SELECT sum(p.amount) FROM payments p WHERE p.order_id = orders.id
		                 AND p.is_cod AND p.status = 'cod_pending'), 0)::float8
		FROM orders
		WHERE delivery_person_id = $1 AND status NOT IN ('delivered','cancelled')
		ORDER BY last_updated_on DESC NULLS LAST
		LIMIT 1`, userID).Scan(&orderID, &status, &restaurantName, &deliveryAddr, &assignedAt, &cashDue)
	if err == pgx.ErrNoRows {
		return nil, nil // No active task
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get active task: %w", err)
	}
	return &models.DeliveryTask{
		OrderID:          orderID,
		DeliveryPersonID: profile.ID,
		Status:           status,
		ETAMins:          25,
		PickupPoint:      restaurantName,
		DropPoint:        deliveryAddr,
		AssignedAt:       assignedAt,
		CashDue:          cashDue,
	}, nil
}

// GetAvailableOrders lists ready orders with no delivery partner assigned yet
// — the real job pool for delivery partners. Replaces the earlier side door
// where the delivery role borrowed the unscoped vendor order list and
// self-assigned through assign-delivery; this is scoped to exactly the set of
// orders that actually need a partner. Mirrors GetActiveTask's design: orders
// is the authoritative source, not the largely-unpopulated delivery_tasks table.
// Requests the rider already skipped are left out for them. Each carries
// what the trip pays, the pickup and drop points where they are known (the
// restaurant outlet's pin; the customer's pin given at checkout) and the
// distance between them.
func (r *DeliveryRepository) GetAvailableOrders(ctx context.Context, riderUserID string) ([]models.DeliveryTask, error) {
	rows, err := r.db.Query(ctx, `
		SELECT o.id, COALESCE(o.restaurant_name,''), COALESCE(o.delivery_address,''), o.order_date,
		       p.lat, p.lng, o.drop_lat, o.drop_lng
		FROM orders o
		LEFT JOIN LATERAL (
		  SELECT CASE WHEN v.address->>'latitude' ~ '^\s*-?[0-9]+(\.[0-9]+)?\s*$' THEN (v.address->>'latitude')::float8 END AS lat,
		         CASE WHEN v.address->>'longitude' ~ '^\s*-?[0-9]+(\.[0-9]+)?\s*$' THEN (v.address->>'longitude')::float8 END AS lng
		  FROM vendor_outlets v
		  WHERE v.id = o.outlet_id OR v.restaurant_id = o.restaurant_id
		  ORDER BY (v.id = o.outlet_id) DESC, v.is_active DESC, v.created_on
		  LIMIT 1) p ON true
		WHERE o.status = 'ready' AND o.delivery_person_id IS NULL
		  AND NOT EXISTS (SELECT 1 FROM rider_request_log l
		                  WHERE l.order_id = o.id AND l.rider_id = $1 AND l.action = 'skipped')
		ORDER BY o.reoffered_on DESC NULLS LAST, o.order_date ASC
		LIMIT 50`, riderUserID)
	if err != nil {
		return nil, fmt.Errorf("failed to query available orders: %w", err)
	}
	defer rows.Close()

	var tasks []models.DeliveryTask
	for rows.Next() {
		var orderID, pickup, drop string
		var orderDate time.Time
		var pLat, pLng, dLat, dLng *float64
		if err := rows.Scan(&orderID, &pickup, &drop, &orderDate, &pLat, &pLng, &dLat, &dLng); err != nil {
			return nil, fmt.Errorf("failed to scan available order: %w", err)
		}
		task := models.DeliveryTask{
			OrderID:     orderID,
			Status:      "available",
			ETAMins:     25,
			PickupPoint: pickup,
			DropPoint:   drop,
			AssignedAt:  orderDate,
			Pay:         deliveryFeePerTrip,
		}
		if pLat != nil && pLng != nil {
			if la, ln, ok := mapPoint(*pLat, *pLng); ok {
				task.PickupLat, task.PickupLng = &la, &ln
			}
		}
		if dLat != nil && dLng != nil {
			if la, ln, ok := mapPoint(*dLat, *dLng); ok {
				task.DropoffLat, task.DropoffLng = &la, &ln
			}
		}
		if task.PickupLat != nil && task.DropoffLat != nil {
			task.DistanceKm = distanceKm(*task.PickupLat, *task.PickupLng, *task.DropoffLat, *task.DropoffLng)
		}
		tasks = append(tasks, task)
	}
	return tasks, nil
}

// ClaimOrder atomically assigns an unclaimed, ready order to a delivery
// partner. Returns claimed=false (no error) if another partner claimed it
// first between the list call and this one, so the caller can show "already
// taken" instead of a false success.
//
// The rider must be online, on a booked shift when their fleet needs one,
// and carrying fewer than MaxRiderOrders (ErrRiderOffline, ErrNotOnShift,
// ErrRiderFull). The rider's row is locked so two quick claims can't both
// pass the limit.
func (r *DeliveryRepository) ClaimOrder(ctx context.Context, orderID, deliveryPersonID string) (bool, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to claim order: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	limits, err := riderLimits(ctx, tx, deliveryPersonID, true)
	if err != nil {
		return false, err
	}
	if err := limits.refusal(); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
		UPDATE orders SET delivery_person_id = $1, last_updated_on = NOW()
		WHERE id = $2 AND status = 'ready' AND delivery_person_id IS NULL`,
		deliveryPersonID, orderID)
	if err != nil {
		return false, fmt.Errorf("failed to claim order: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO delivery_trace_events (id, order_id, status, actor_type, notes)
		VALUES ($1, $2, 'accepted', 'delivery_partner', 'Order claimed by delivery partner')`,
		GetIdToRecord("DTRC"), orderID); err != nil {
		return false, fmt.Errorf("failed to claim order: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("failed to claim order: %w", err)
	}
	if err := r.LogRequest(ctx, deliveryPersonID, orderID, "claimed"); err != nil {
		return true, err
	}
	return true, nil
}

// LogRequest notes that a rider took ('claimed') or skipped a delivery
// request; the fleet's "accepted" share comes from it.
func (r *DeliveryRepository) LogRequest(ctx context.Context, riderUserID, orderID, action string) error {
	if action != "claimed" && action != "skipped" {
		return fmt.Errorf("unknown request action %q", action)
	}
	if _, err := r.db.Exec(ctx, `INSERT INTO rider_request_log (rider_id, order_id, action) VALUES ($1, $2, $3)
		ON CONFLICT DO NOTHING`, riderUserID, orderID, action); err != nil {
		return fmt.Errorf("log request: %w", err)
	}
	return nil
}

// GetTraceEvents gets delivery trace events for an order
func (r *DeliveryRepository) GetTraceEvents(ctx context.Context, orderID string) ([]models.DeliveryTraceEvent, error) {
	query := `
		SELECT id, order_id, coalesce(delivery_task_id, ''), coalesce(status, ''), timestamp,
		       coalesce(actor_type, ''), lat::float8, lng::float8, coalesce(notes, '')
		FROM delivery_trace_events
		WHERE order_id = $1
		ORDER BY timestamp ASC`

	rows, err := r.db.Query(ctx, query, orderID)
	if err != nil {
		return nil, fmt.Errorf("failed to query trace events: %w", err)
	}
	defer rows.Close()

	var events []models.DeliveryTraceEvent
	for rows.Next() {
		var event models.DeliveryTraceEvent
		err := rows.Scan(
			&event.ID, &event.OrderID, &event.DeliveryTaskID, &event.Status,
			&event.Timestamp, &event.ActorType, &event.Lat, &event.Lng, &event.Notes,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan trace event: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to read trace events: %w", err)
	}

	return events, nil
}

// GetSlaKpis calculates SLA KPIs for a delivery partner
func (r *DeliveryRepository) GetSlaKpis(ctx context.Context, userID string) (*models.DeliverySlaKpi, error) {
	profile, err := r.GetProfileByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}

	// Calculate SLA metrics from completed deliveries in last 30 days
	query := `
		SELECT
			COALESCE(AVG(EXTRACT(EPOCH FROM (picked_up_at - assigned_at))/60), 0) as avg_pickup_delay,
			COALESCE(AVG(EXTRACT(EPOCH FROM (delivered_at - picked_up_at))/60), 0) as avg_delivery_time,
			COALESCE(COUNT(CASE WHEN delivered_at IS NOT NULL THEN 1 END) * 100.0 / NULLIF(COUNT(*), 0), 0) as on_time_pct,
			COUNT(CASE WHEN status = 'cancelled' THEN 1 END) as breach_count
		FROM delivery_tasks
		WHERE delivery_person_id = $1
			AND assigned_at >= NOW() - INTERVAL '30 days'`

	var kpi models.DeliverySlaKpi
	err = r.db.QueryRow(ctx, query, profile.ID).Scan(
		&kpi.AvgPickupDelayMins, &kpi.AvgDeliveryDelayMins,
		&kpi.OnTimePct, &kpi.BreachCount,
	)

	if err != nil && err != pgx.ErrNoRows {
		return nil, fmt.Errorf("failed to get SLA kpis: %w", err)
	}

	return &kpi, nil
}

// GetEarningsInsights gets earnings optimization insights
func (r *DeliveryRepository) GetEarningsInsights(ctx context.Context, userID string) (*models.DeliveryEarningsInsight, error) {
	// This would typically involve complex analytics queries
	// For now, return placeholder data that can be enhanced with ML/analytics
	return &models.DeliveryEarningsInsight{
		BestZones:         []string{"Downtown", "Tech Park", "Mall Area"},
		BestShifts:        []string{"Lunch (11AM-2PM)", "Dinner (6PM-10PM)"},
		AvgHourlyEarnings: 150.0,
		ExpectedUpliftPct: 15.0,
	}, nil
}

// GetRecommendations gets unacknowledged recommendations for a partner
func (r *DeliveryRepository) GetRecommendations(ctx context.Context, userID string) ([]models.DeliveryRecommendation, error) {
	profile, err := r.GetProfileByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}

	query := `
		SELECT id, delivery_person_id, type, title, message, priority, cta_route,
			data, acknowledged, acknowledged_at, created_at, expires_at
		FROM delivery_recommendations
		WHERE delivery_person_id = $1
			AND acknowledged = false
			AND (expires_at IS NULL OR expires_at > NOW())
		ORDER BY
			CASE priority WHEN 'high' THEN 1 WHEN 'medium' THEN 2 ELSE 3 END,
			created_at DESC`

	rows, err := r.db.Query(ctx, query, profile.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to query recommendations: %w", err)
	}
	defer rows.Close()

	var recommendations []models.DeliveryRecommendation
	for rows.Next() {
		var rec models.DeliveryRecommendation
		err := rows.Scan(
			&rec.ID, &rec.DeliveryPersonID, &rec.Type, &rec.Title, &rec.Message,
			&rec.Priority, &rec.CTARoute, &rec.Data, &rec.Acknowledged,
			&rec.AcknowledgedAt, &rec.CreatedAt, &rec.ExpiresAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan recommendation: %w", err)
		}
		recommendations = append(recommendations, rec)
	}

	return recommendations, nil
}

// AckRecommendation marks one of the rider's own recommendations as
// acknowledged.
func (r *DeliveryRepository) AckRecommendation(ctx context.Context, userID, id string) error {
	query := `
		UPDATE delivery_recommendations
		SET acknowledged = true, acknowledged_at = $1
		WHERE id = $2
		  AND (delivery_person_id = $3
		       OR delivery_person_id IN (SELECT id FROM delivery_profiles WHERE user_id = $3))`

	_, err := r.db.Exec(ctx, query, time.Now(), id, userID)
	if err != nil {
		return fmt.Errorf("failed to acknowledge recommendation: %w", err)
	}
	return nil
}

// GetWeeklyEarnings gets earnings breakdown for the last 7 days
func (r *DeliveryRepository) GetWeeklyEarnings(ctx context.Context, userID string) (*models.WeeklyEarnings, error) {
	profile, err := r.GetProfileByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}

	query := `
		SELECT date, today_earnings, completed_trips, online_minutes
		FROM daily_delivery_kpis
		WHERE delivery_person_id = $1
			AND date >= CURRENT_DATE - INTERVAL '7 days'
		ORDER BY date ASC`

	rows, err := r.db.Query(ctx, query, profile.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to query weekly earnings: %w", err)
	}
	defer rows.Close()

	weekly := &models.WeeklyEarnings{
		DailyBreakdown: make([]models.DailyEarning, 0),
	}

	for rows.Next() {
		var date time.Time
		var daily models.DailyEarning
		var onlineMins int

		err := rows.Scan(&date, &daily.Earnings, &daily.Trips, &onlineMins)
		if err != nil {
			return nil, fmt.Errorf("failed to scan daily earning: %w", err)
		}

		daily.Date = date.Format("2006-01-02")
		daily.Hours = float64(onlineMins) / 60.0

		weekly.TotalEarnings += daily.Earnings
		weekly.TotalTrips += daily.Trips
		weekly.TotalHours += daily.Hours
		weekly.DailyBreakdown = append(weekly.DailyBreakdown, daily)
	}

	return weekly, nil
}

// GetShifts gets all available shifts
func (r *DeliveryRepository) GetShifts(ctx context.Context) ([]models.DeliveryShift, error) {
	query := `
		SELECT s.id, s.name, s.zone, s.start_time, s.end_time, s.max_partners,
			s.incentive_multiplier, s.is_active,
			COALESCE(COUNT(b.id), 0) as current_bookings
		FROM delivery_shifts s
		LEFT JOIN delivery_shift_bookings b ON s.id = b.shift_id AND b.date = CURRENT_DATE
		WHERE s.is_active = true
		GROUP BY s.id
		ORDER BY s.start_time`

	rows, err := r.db.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query shifts: %w", err)
	}
	defer rows.Close()

	var shifts []models.DeliveryShift
	for rows.Next() {
		var shift models.DeliveryShift
		var startTime, endTime time.Time

		err := rows.Scan(
			&shift.ID, &shift.Name, &shift.Zone, &startTime, &endTime,
			&shift.MaxPartners, &shift.IncentiveMultiplier, &shift.IsActive,
			&shift.CurrentBookings,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan shift: %w", err)
		}

		shift.StartTime = startTime.Format("15:04")
		shift.EndTime = endTime.Format("15:04")
		shift.AvailableSlots = shift.MaxPartners - shift.CurrentBookings

		shifts = append(shifts, shift)
	}

	return shifts, nil
}

// UpdateLocation updates the delivery partner's current location. A real
// move (more than 50 m from the last fix, or the first fix) stamps
// last_moved_on, so Trdin can see a rider who holds an order without moving;
// GPS jitter while standing still doesn't count.
func (r *DeliveryRepository) UpdateLocation(ctx context.Context, userID string, lat, lng float64) error {
	query := `
		UPDATE delivery_profiles
		SET current_lat = $1::float8, current_lng = $2::float8, last_location_update = $3,
		    last_moved_on = CASE
		      WHEN current_lat IS NULL OR current_lng IS NULL OR last_moved_on IS NULL
		        OR 2 * 6371000 * asin(least(1, sqrt(
		             power(sin(radians($1::float8 - current_lat::float8) / 2), 2)
		             + cos(radians(current_lat::float8)) * cos(radians($1::float8))
		               * power(sin(radians($2::float8 - current_lng::float8) / 2), 2)))) > 50
		      THEN localtimestamp ELSE last_moved_on END
		WHERE user_id = $4`

	_, err := r.db.Exec(ctx, query, lat, lng, time.Now(), userID)
	if err != nil {
		return fmt.Errorf("failed to update location: %w", err)
	}
	return nil
}

// UpdateOnlineStatus updates the delivery partner's online status
func (r *DeliveryRepository) UpdateOnlineStatus(ctx context.Context, userID string, isOnline bool) error {
	query := `
		UPDATE delivery_profiles
		SET is_online = $1, last_updated_on = $2
		WHERE user_id = $3`

	_, err := r.db.Exec(ctx, query, isOnline, time.Now(), userID)
	if err != nil {
		return fmt.Errorf("failed to update online status: %w", err)
	}
	return nil
}

// CreateTraceEvent creates a new trace event for an order
func (r *DeliveryRepository) CreateTraceEvent(ctx context.Context, event *models.DeliveryTraceEvent) (string, error) {
	id := GetIdToRecord("TRACE")
	query := `
		INSERT INTO delivery_trace_events (
			id, order_id, delivery_task_id, status, timestamp, actor_type, lat, lng, notes
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id`

	err := r.db.QueryRow(ctx, query,
		id, event.OrderID, event.DeliveryTaskID, event.Status,
		time.Now(), event.ActorType, event.Lat, event.Lng, event.Notes,
	).Scan(&id)

	if err != nil {
		return "", fmt.Errorf("failed to create trace event: %w", err)
	}
	return id, nil
}

// GetVehicle returns the rider's vehicle details for GET /delivery/vehicle,
// derived from the delivery_profiles columns filled in at onboarding rather
// than from a separate vehicle table (there isn't one).
//
// RC and insurance have no columns of their own yet, so their status tracks
// the profile's overall KYC state: a rider whose KYC is verified has had those
// documents checked, otherwise they count as submitted-but-unverified once a
// vehicle number exists at all. This reports real onboarding state instead of
// placeholder values — the same approach GroceryRepository.GetDocuments takes.
func (r *DeliveryRepository) GetVehicle(ctx context.Context, userID string) (*models.DeliveryVehicle, error) {
	profile, err := r.GetProfileByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}

	docStatus := "missing"
	if profile.VehicleNumber != "" {
		if profile.KYCStatus == "verified" {
			docStatus = "verified"
		} else {
			docStatus = "uploaded"
		}
	}

	return &models.DeliveryVehicle{
		Type:            profile.VehicleType,
		Number:          profile.VehicleNumber,
		RCStatus:        docStatus,
		InsuranceStatus: docStatus,
	}, nil
}

// GetDocuments returns the rider's KYC checklist for GET /delivery/documents,
// derived from the onboarding fields the same way grocery documents are: a
// document counts as uploaded once its field was filled in, verified once the
// profile's KYC passed, missing otherwise.
func (r *DeliveryRepository) GetDocuments(ctx context.Context, userID string) ([]models.DeliveryDocument, error) {
	profile, err := r.GetProfileByUserID(ctx, userID)
	if err != nil {
		return nil, err
	}

	status := func(value string) string {
		if value == "" {
			return "missing"
		}
		if profile.KYCStatus == "verified" {
			return "verified"
		}
		return "uploaded"
	}

	return []models.DeliveryDocument{
		{Name: "Driving License", Status: status(profile.LicenseNumber)},
		{Name: "Vehicle RC", Status: status(profile.VehicleNumber)},
		{Name: "Identity Proof", Status: status(profile.Phone)},
	}, nil
}

// RiderTrip is one delivery the rider finished (or that was cancelled after
// they took it). Times are wall-clock values as stored.
type RiderTrip struct {
	OrderID     string     `json:"order_id"`
	OrderNo     string     `json:"order_no"`
	Status      string     `json:"status"`
	Pickup      string     `json:"pickup"`
	Drop        string     `json:"drop"`
	OrderedAt   time.Time  `json:"ordered_at"`
	PromisedAt  *time.Time `json:"promised_at,omitempty"`
	DeliveredAt *time.Time `json:"delivered_at,omitempty"`
	OnTime      *bool      `json:"on_time,omitempty"`
	Earning     float64    `json:"earning"`
	Tip         float64    `json:"tip"`
	CashAmount  float64    `json:"order_total"`
}

// RiderTrips lists the rider's delivered and cancelled trips, newest first.
// Earning is the flat per-trip fee the rest of the rider analytics use.
func (r *DeliveryRepository) RiderTrips(ctx context.Context, riderUserID string, limit int) ([]RiderTrip, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := r.db.Query(ctx, `
		SELECT o.id, o.status, COALESCE(o.restaurant_name,''), COALESCE(o.delivery_address,''), o.order_date,
		       o.estimated_delivery_time, o.actual_delivery_time, COALESCE(o.tip, 0), COALESCE(o.total_amount, 0)
		FROM orders o
		WHERE o.delivery_person_id = $1 AND o.status IN ('delivered', 'cancelled')
		ORDER BY COALESCE(o.actual_delivery_time, o.order_date) DESC
		LIMIT $2`, riderUserID, limit)
	if err != nil {
		return nil, fmt.Errorf("rider trips: %w", err)
	}
	defer rows.Close()
	trips := []RiderTrip{}
	for rows.Next() {
		var t RiderTrip
		if err := rows.Scan(&t.OrderID, &t.Status, &t.Pickup, &t.Drop, &t.OrderedAt,
			&t.PromisedAt, &t.DeliveredAt, &t.Tip, &t.CashAmount); err != nil {
			return nil, fmt.Errorf("scan rider trip: %w", err)
		}
		t.OrderNo = orderNo(t.OrderID)
		if t.Status == "delivered" {
			t.Earning = deliveryFeePerTrip
			if t.PromisedAt != nil && t.DeliveredAt != nil {
				on := !t.DeliveredAt.After(*t.PromisedAt)
				t.OnTime = &on
			}
		} else {
			t.Tip = 0
		}
		trips = append(trips, t)
	}
	return trips, rows.Err()
}
