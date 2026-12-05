package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Why a rider's arrival at the store can't be recorded.
var (
	ErrArrivalNotYours = errors.New("only the order's rider can say they reached the store")
	ErrArrivalTooLate  = errors.New("this order has already left the store")
)

// StoreArrivalStatus is the trail event for a rider reaching the store.
const StoreArrivalStatus = "arrived_store"

// RecordStoreArrival notes when the order's rider reached the store, with
// where they were when they said so, if the phone knew. It is recorded once:
// saying it again returns the first time. Only before pickup.
func (r *DeliveryRepository) RecordStoreArrival(ctx context.Context, userID, orderID string, lat, lng *float64) (time.Time, error) {
	found, _, _, rider, err := orderParts(ctx, r.db, orderID, userID)
	if err != nil {
		return time.Time{}, err
	}
	if !found || !rider {
		return time.Time{}, ErrArrivalNotYours
	}
	if (lat == nil) != (lng == nil) ||
		(lat != nil && (*lat < -90 || *lat > 90 || *lng < -180 || *lng > 180)) {
		lat, lng = nil, nil
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("begin store arrival: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // a no-op once committed

	// The order row is locked so two taps can't both record an arrival.
	var status string
	if err := tx.QueryRow(ctx, `SELECT lower(coalesce(status, '')) FROM orders WHERE id = $1 FOR UPDATE`,
		orderID).Scan(&status); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return time.Time{}, ErrArrivalNotYours
		}
		return time.Time{}, fmt.Errorf("read order %s: %w", orderID, err)
	}
	rank, known := statusRank[status]
	if status == "cancelled" || !known || rank >= statusRank["picked_up"] {
		return time.Time{}, ErrArrivalTooLate
	}

	var at time.Time
	// Once per rider: a rider the order is given to later says so for
	// themselves.
	err = tx.QueryRow(ctx, `SELECT timestamp FROM delivery_trace_events
		WHERE order_id = $1 AND status = $2 AND actor_id = $3 ORDER BY timestamp LIMIT 1`,
		orderID, StoreArrivalStatus, userID).Scan(&at)
	if err == nil {
		return at, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, fmt.Errorf("read store arrival: %w", err)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO delivery_trace_events (id, order_id, status, timestamp, actor_type, actor_id, lat, lng)
		VALUES ($1, $2, $3, localtimestamp, 'delivery_partner', $4, $5, $6) RETURNING timestamp`,
		GetIdToRecord("DTRC"), strings.TrimSpace(orderID), StoreArrivalStatus, userID, lat, lng).Scan(&at); err != nil {
		return time.Time{}, fmt.Errorf("record store arrival: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return time.Time{}, fmt.Errorf("commit store arrival: %w", err)
	}
	return at, nil
}
