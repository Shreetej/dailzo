package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Why a customer gave up an order. CustomerCancelReasons are for cancelling
// before the store accepts; AskCancelReasons for asking Trdin afterwards.
var (
	CustomerCancelReasons = []string{"mistake", "changed_mind", "too_long", "other"}
	AskCancelReasons      = []string{"too_long", "wrong_address", "mistake", "other"}
)

// Why a customer's cancel is refused.
var (
	// ErrStoreAccepted: the store has started; the customer asks Trdin instead.
	ErrStoreAccepted = errors.New("the store has already accepted this order; ask Trdin to cancel it")
	// ErrNotAcceptedYet: the store hasn't accepted, so the customer cancels it themselves.
	ErrNotAcceptedYet = errors.New("the store hasn't accepted this order yet, so you can cancel it yourself")
	// ErrBadCancelReason: no reason, an unknown one, or a note that is too long.
	ErrBadCancelReason = errors.New("pick why you want to cancel")
	// ErrPickedUp: the rider has the order; it can only be refused at the door.
	ErrPickedUp = errors.New("the rider has already picked up this order")
)

// MaxCancelNote is the longest note a customer may add to a cancel request.
const MaxCancelNote = 500

// settleCancelledMoney closes an unpaid cash-on-delivery payment when its
// order is cancelled, so it isn't left waiting for cash that will never come,
// and gives back any Trdin credit the order used.
func settleCancelledMoney(ctx context.Context, tx pgx.Tx, orderID string) error {
	if _, err := tx.Exec(ctx, `UPDATE payments SET status = 'cancelled', last_updated_on = localtimestamp
WHERE order_id = $1 AND coalesce(is_cod, false) AND status IN ('created', 'cod_pending')`, orderID); err != nil {
		return fmt.Errorf("close cash payment: %w", err)
	}
	if _, err := settleCredit(ctx, tx, orderID, 0); err != nil {
		return err
	}
	return nil
}

// customerOrder locks the customer's own open order. Someone else's order is
// ErrOrderNotFound, so ids can't be probed.
func customerOrder(ctx context.Context, tx pgx.Tx, userID, orderID string) (lockedOrder, error) {
	o, err := lockOrder(ctx, tx, orderID)
	if errors.Is(err, ErrOrderClosed) && o.user != userID {
		return o, ErrOrderNotFound
	}
	if err != nil {
		return o, err
	}
	if o.user != userID || userID == "" {
		return o, ErrOrderNotFound
	}
	return o, nil
}

// CustomerCancel cancels the customer's order while the store still hasn't
// accepted it. Nothing is charged: the order is paid in cash on delivery,
// which is closed. The store (and a rider, if one was already given it) is
// told.
func (r *OrderControlRepository) CustomerCancel(ctx context.Context, userID, orderID, reason string) error {
	if !slices.Contains(CustomerCancelReasons, reason) {
		return ErrBadCancelReason
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := customerOrder(ctx, tx, userID, orderID)
	if err != nil {
		return err
	}
	var accepted bool
	if err := tx.QueryRow(ctx, `SELECT accepted_at IS NOT NULL FROM orders WHERE id = $1`, orderID).Scan(&accepted); err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	if strings.ToLower(o.status) != "pending" || accepted {
		return ErrStoreAccepted
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET status = 'cancelled', cancel_reason = $2, cancelled_by = $3,
  cancelled_on = localtimestamp, refund_amount = 0, last_updated_on = localtimestamp WHERE id = $1`,
		orderID, "customer_"+reason, userID); err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE delivery_tasks SET status = 'cancelled', last_updated_on = localtimestamp
WHERE order_id = $1 AND status NOT IN ('delivered', 'cancelled')`, orderID); err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	if err := settleCancelledMoney(ctx, tx, orderID); err != nil {
		return err
	}
	if err := returnStock(ctx, tx, orderID); err != nil {
		return err
	}
	if err := logOrder(ctx, tx, orderID, "customer_cancelled", "customer", reason); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	notify(ctx, r.db, o.storeOwner, "Order cancelled", "The customer cancelled order #"+o.no+" before you accepted it.")
	notify(ctx, r.db, o.rider, "Order cancelled", "Order #"+o.no+" was cancelled. You don't need to collect it.")
	return nil
}

// CancelAsk is a customer asking Trdin to cancel an order the store has
// already accepted.
type CancelAsk struct {
	OrderNo string
	// Already: the customer had asked before; nothing new was recorded.
	Already bool
}

// AskToCancel records a customer's request to cancel an order the store has
// started, for support to decide. Before the store accepts the customer
// cancels it themselves; once the rider has it, it can't be stopped from the
// app. Asking again is not an error: the first request stands.
func (r *OrderControlRepository) AskToCancel(ctx context.Context, userID, orderID, reason, note string) (CancelAsk, error) {
	note = strings.TrimSpace(note)
	if !slices.Contains(AskCancelReasons, reason) || len([]rune(note)) > MaxCancelNote {
		return CancelAsk{}, ErrBadCancelReason
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return CancelAsk{}, fmt.Errorf("ask to cancel: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := customerOrder(ctx, tx, userID, orderID)
	if err != nil {
		return CancelAsk{}, err
	}
	var accepted, asked bool
	if err := tx.QueryRow(ctx, `SELECT accepted_at IS NOT NULL, cancel_asked_on IS NOT NULL FROM orders WHERE id = $1`,
		orderID).Scan(&accepted, &asked); err != nil {
		return CancelAsk{}, fmt.Errorf("ask to cancel: %w", err)
	}
	st := strings.ToLower(o.status)
	if st == "pending" && !accepted {
		return CancelAsk{}, ErrNotAcceptedYet
	}
	if rank, ok := statusRank[st]; ok && rank >= statusRank["picked_up"] {
		return CancelAsk{}, ErrPickedUp
	}
	out := CancelAsk{OrderNo: o.no, Already: asked}
	if asked {
		return out, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET cancel_asked_on = localtimestamp, cancel_ask_reason = $2 WHERE id = $1`,
		orderID, reason); err != nil {
		return CancelAsk{}, fmt.Errorf("ask to cancel: %w", err)
	}
	logNote := reason
	if note != "" {
		logNote += ": " + note
	}
	if err := logOrder(ctx, tx, orderID, "cancel_asked", "customer", logNote); err != nil {
		return CancelAsk{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CancelAsk{}, fmt.Errorf("ask to cancel: %w", err)
	}
	return out, nil
}
