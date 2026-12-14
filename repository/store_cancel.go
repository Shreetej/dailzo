package repository

import (
	"context"
	"fmt"
	"math"
	"slices"
)

// StoreCancelReasons are why a store cancels an order it can't make.
var StoreCancelReasons = []string{"items_ran_out", "too_busy", "closing_early", "other"}

// StoreCancel is the store cancelling an order it sells, until it is picked
// up (CheckStatusChange decides that before this is called). from is the
// status the store saw; if someone moved the order meanwhile it is
// ErrStatusChanged. The customer pays nothing: an unpaid cash payment is
// closed and anything paid online is refunded in full from the store's
// payout. The delivery task ends and the customer and rider are told.
func (r *StorefrontRepository) StoreCancel(ctx context.Context, storeUserID, orderID, from, reason string) error {
	if !slices.Contains(StoreCancelReasons, reason) {
		reason = "other" // older partner apps send no reason
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("store cancel: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := lockOrder(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if from != "" && o.status != from {
		return ErrStatusChanged
	}
	var paid float64
	if err := tx.QueryRow(ctx, `SELECT `+paidOnlineSQL+` FROM orders o WHERE o.id = $1`, orderID).Scan(&paid); err != nil {
		return fmt.Errorf("store cancel: %w", err)
	}
	paid = math.Round(paid*100) / 100
	kind, payer := "", ""
	if paid > 0 {
		if kind, payer, err = payerFor(ctx, tx, orderID, "restaurant"); err != nil {
			return fmt.Errorf("store cancel: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET status = 'cancelled', delivery_status = 'cancelled', cancel_reason = $2,
  cancelled_by = $3, cancelled_on = localtimestamp, refund_amount = $4, refund_paid_by = nullif($5, ''),
  refund_payer_id = nullif($6, ''), last_updated_on = localtimestamp WHERE id = $1`,
		orderID, "store_"+reason, storeUserID, paid, kind, payer); err != nil {
		return fmt.Errorf("store cancel: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE delivery_tasks SET status = 'cancelled', last_updated_on = localtimestamp
WHERE order_id = $1 AND status NOT IN ('delivered', 'cancelled')`, orderID); err != nil {
		return fmt.Errorf("store cancel: %w", err)
	}
	if err := settleCancelledMoney(ctx, tx, orderID); err != nil {
		return err
	}
	if err := returnStock(ctx, tx, orderID); err != nil {
		return err
	}
	if paid > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO refunds (id, user_id, amount, reason, status, refund_date, created_on,
  last_updated_on, order_id, origin, method, paid_by, payer_id, decided_by, decided_on)
VALUES ($1, nullif($2, ''), $3, 'Cancelled by the store', 'approved', localtimestamp, localtimestamp, localtimestamp, $4,
  'cancel', 'gateway', $5, nullif($6, ''), $7, localtimestamp)`,
			GetIdToRecord("RFND"), o.user, paid, orderID, kind, payer, storeUserID); err != nil {
			return fmt.Errorf("record refund: %w", err)
		}
	}
	actor := "restaurant"
	var grocery bool
	if err := tx.QueryRow(ctx, `SELECT restaurant_id IS NULL FROM orders WHERE id = $1`, orderID).Scan(&grocery); err != nil {
		return fmt.Errorf("store cancel: %w", err)
	}
	if grocery {
		actor = "grocery"
	}
	if err := logOrder(ctx, tx, orderID, "store_cancelled", actor, reason); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("store cancel: %w", err)
	}
	notify(ctx, r.db, o.user, "Order cancelled", "Sorry, the store couldn't make order #"+o.no+" and cancelled it. You pay nothing.")
	notify(ctx, r.db, o.rider, "Order cancelled", "The store cancelled order #"+o.no+". Don't go to the store for it.")
	return nil
}
