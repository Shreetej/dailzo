package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// MaxRiderOrders is how many orders a rider may carry at once.
const MaxRiderOrders = 2

// Why a rider can't take an order or go offline.
var (
	ErrRiderOffline  = errors.New("go online to take orders")
	ErrNotOnShift    = errors.New("your fleet takes orders only on a booked shift; book one to take orders")
	ErrRiderFull     = fmt.Errorf("you're carrying %d orders; deliver one to take another", MaxRiderOrders)
	ErrHoldingOrders = errors.New("finish your orders, or ask your fleet to hand them to another rider, before going offline")
	ErrNoFleetToAsk  = errors.New("you're not in a fleet; call Trdin support to hand over an order")
	ErrNothingToHand = errors.New("you have no orders to hand over")
)

// openOrderSQL is true for an order a rider still has to deal with.
const openOrderSQL = `o.status NOT IN ('delivered', 'cancelled')`

// onShiftSQL is true when the rider profile dp has a booked shift running now.
const onShiftSQL = `EXISTS (SELECT 1 FROM delivery_shift_bookings b JOIN delivery_shifts s ON s.id = b.shift_id
  WHERE b.delivery_person_id = dp.id AND b.status = 'booked' AND coalesce(s.is_active, false) AND s.deleted_on IS NULL
    AND localtimestamp >= b.date + s.start_time
    AND localtimestamp < b.date + s.end_time + CASE WHEN s.end_time <= s.start_time THEN interval '1 day' ELSE interval '0' END)`

// RiderLimits is what the rider app shows about taking orders.
type RiderLimits struct {
	Online        bool `json:"online"`
	Carrying      int  `json:"carrying"`
	Max           int  `json:"max"`
	ShiftRequired bool `json:"shift_required"`
	OnShift       bool `json:"on_shift"`
	// CanTake: online, on shift when the fleet needs it, and room for one more.
	CanTake bool `json:"can_take"`
}

func riderLimits(ctx context.Context, q queryRowDB, riderUserID string, lock bool) (RiderLimits, error) {
	l := RiderLimits{Max: MaxRiderOrders}
	sql := `SELECT coalesce(dp.is_online, false), coalesce(v.require_shift, false), ` + onShiftSQL + `,
  (SELECT count(*) FROM orders o WHERE o.delivery_person_id = dp.user_id AND ` + openOrderSQL + `)
FROM delivery_profiles dp LEFT JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id
WHERE dp.user_id = $1`
	if lock {
		sql += ` FOR UPDATE OF dp`
	}
	err := q.QueryRow(ctx, sql, riderUserID).Scan(&l.Online, &l.ShiftRequired, &l.OnShift, &l.Carrying)
	if errors.Is(err, pgx.ErrNoRows) {
		return l, nil
	}
	if err != nil {
		return l, fmt.Errorf("rider limits: %w", err)
	}
	l.CanTake = l.Online && (!l.ShiftRequired || l.OnShift) && l.Carrying < l.Max
	return l, nil
}

// Limits says whether the rider can take another order now, and why not.
func (r *DeliveryRepository) Limits(ctx context.Context, riderUserID string) (RiderLimits, error) {
	return riderLimits(ctx, r.db, riderUserID, false)
}

func (l RiderLimits) refusal() error {
	switch {
	case !l.Online:
		return ErrRiderOffline
	case l.ShiftRequired && !l.OnShift:
		return ErrNotOnShift
	case l.Carrying >= l.Max:
		return ErrRiderFull
	}
	return nil
}

// AskHandover is a rider asking their fleet to give their open orders to
// another rider (e.g. to go offline). The fleet owner is told; releasing an
// order stays the fleet's (or Trdin's) step.
func (r *DeliveryRepository) AskHandover(ctx context.Context, riderUserID string) (int, error) {
	var owner, name string
	var open int
	err := r.db.QueryRow(ctx, `SELECT coalesce(v.user_id, ''), coalesce(dp.name, ''),
  (SELECT count(*) FROM orders o WHERE o.delivery_person_id = dp.user_id AND `+openOrderSQL+`)
FROM delivery_profiles dp LEFT JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id WHERE dp.user_id = $1`,
		riderUserID).Scan(&owner, &name, &open)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNoFleetToAsk
	}
	if err != nil {
		return 0, fmt.Errorf("ask fleet to hand over: %w", err)
	}
	if open == 0 {
		return 0, ErrNothingToHand
	}
	if owner == "" {
		return open, ErrNoFleetToAsk
	}
	rows, err := r.db.Query(ctx, `SELECT o.id FROM orders o WHERE o.delivery_person_id = $1 AND `+openOrderSQL, riderUserID)
	if err != nil {
		return open, fmt.Errorf("ask fleet to hand over: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return open, fmt.Errorf("ask fleet to hand over: %w", err)
	}
	for _, id := range ids {
		if _, err := r.db.Exec(ctx, `INSERT INTO delivery_trace_events (id, order_id, status, timestamp, actor_type, notes)
VALUES ($1, $2, 'handover_asked', localtimestamp, 'delivery_partner', 'Rider asked the fleet to hand this order over')`,
			GetIdToRecord("DTRC"), id); err != nil {
			return open, fmt.Errorf("ask fleet to hand over: %w", err)
		}
	}
	if name == "" {
		name = "One of your riders"
	}
	notify(ctx, r.db, owner, "Hand over orders", fmt.Sprintf("%s asks you to hand %d order(s) to another rider.", name, open))
	return open, nil
}
