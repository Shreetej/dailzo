package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// StockAnswerMinutes is how long a customer has to answer a store that ran
// out of an item; then the order goes on without it.
const StockAnswerMinutes = 5

// Why an "item ran out" step is refused.
var (
	ErrStockTooLate   = errors.New("the order is ready or on its way, so items can't be taken off now")
	ErrStockAskOpen   = errors.New("the customer hasn't answered the last item that ran out yet")
	ErrStockNotOnIt   = errors.New("pick items that are on this order")
	ErrNoStockAsk     = errors.New("there is nothing to answer on this order")
	ErrNothingLeft    = errors.New("every item ran out, so the order can only be cancelled")
	ErrBadStockAnswer = errors.New("answer go_on or cancel")
)

// StockAsk is what the customer is asked when a store runs out.
type StockAsk struct {
	Items       []string `json:"items"` // names of the lines that ran out
	NewTotal    float64  `json:"new_total"`
	OldTotal    float64  `json:"old_total"`
	NothingLeft bool     `json:"nothing_left"`
}

type stockOrder struct {
	lockedOrder
	items           []map[string]any
	discount, tip   float64
	grocery         bool
	asked           bool
	askedIDs        []string
	answer          string
	status          string
	acceptedOrLater bool
}

func readStockOrder(ctx context.Context, tx pgx.Tx, orderID string) (stockOrder, error) {
	var o stockOrder
	lo, err := lockOrder(ctx, tx, orderID)
	o.lockedOrder = lo
	if err != nil {
		return o, err
	}
	var itemsRaw, askedRaw []byte
	if err := tx.QueryRow(ctx, `SELECT coalesce(items, '[]'::jsonb), coalesce(discount_amount, 0)::float8, coalesce(tip, 0)::float8,
  restaurant_id IS NULL, stock_asked_on IS NOT NULL, coalesce(stock_items, '[]'::jsonb), coalesce(stock_answer, ''), lower(status)
FROM orders WHERE id = $1`, orderID).Scan(&itemsRaw, &o.discount, &o.tip, &o.grocery, &o.asked, &askedRaw, &o.answer, &o.status); err != nil {
		return o, fmt.Errorf("read order items: %w", err)
	}
	if err := json.Unmarshal(itemsRaw, &o.items); err != nil {
		return o, fmt.Errorf("read order items: %w", err)
	}
	if err := json.Unmarshal(askedRaw, &o.askedIDs); err != nil {
		return o, fmt.Errorf("read order items: %w", err)
	}
	return o, nil
}

// splitLines parts an order's lines into those kept and those whose product
// ran out, and adds up what is kept.
func splitLines(items []map[string]any, gone []string) (kept, removed []map[string]any, subtotal float64) {
	for _, it := range items {
		if slices.Contains(gone, strings.TrimSpace(strVal(it["product_id"]))) {
			removed = append(removed, it)
			continue
		}
		kept = append(kept, it)
		subtotal += toFloat(it["price"]) * float64(toInt(it["quantity"]))
	}
	return kept, removed, subtotal
}

// priceWithout works out the order's bill without the lines that ran out,
// under the market's billing rules. The discount stays, but never more than
// what is left.
func (r *OrderControlRepository) priceWithout(ctx context.Context, o stockOrder, gone []string) (kept, removed []map[string]any, q CartQuote, err error) {
	kept, removed, subtotal := splitLines(o.items, gone)
	billing := NewBillingRepository(r.db)
	cfg, err := billing.GetBillingConfig(ctx, "")
	if err != nil {
		return nil, nil, q, fmt.Errorf("price order: %w", err)
	}
	q = billing.QuoteCart(ctx, cfg, subtotal, subtotal, math.Min(o.discount, subtotal), o.tip, len(kept))
	if len(kept) == 0 {
		q.Total = 0
	}
	return kept, removed, q, nil
}

func lineNames(lines []map[string]any) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, strVal(l["name"]))
	}
	return out
}

// AskOutOfStock is the store telling Trdin it ran out of some of an order's
// items before it is ready. The customer is asked to go on without them or
// cancel free; the bill they would pay is worked out now. One question at
// a time.
func (r *OrderControlRepository) AskOutOfStock(ctx context.Context, storeUserID, orderID string, productIDs []string) (StockAsk, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return StockAsk{}, fmt.Errorf("item ran out: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := readStockOrder(ctx, tx, orderID)
	if err != nil {
		return StockAsk{}, err
	}
	if rank, ok := statusRank[o.status]; ok && rank >= statusRank["ready"] {
		return StockAsk{}, ErrStockTooLate
	}
	if o.asked && o.answer == "" {
		return StockAsk{}, ErrStockAskOpen
	}
	gone := []string{}
	for _, id := range productIDs {
		id = strings.TrimSpace(id)
		if id != "" && !slices.Contains(gone, id) {
			gone = append(gone, id)
		}
	}
	kept, removed, q, err := r.priceWithout(ctx, o, gone)
	if err != nil {
		return StockAsk{}, err
	}
	if len(gone) == 0 || len(removed) == 0 || !allOnOrder(o.items, gone) {
		return StockAsk{}, ErrStockNotOnIt
	}
	goneJSON, err := json.Marshal(gone)
	if err != nil {
		return StockAsk{}, fmt.Errorf("item ran out: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET stock_asked_on = localtimestamp, stock_items = $2, stock_new_total = $3,
  stock_answer = NULL, stock_answered_on = NULL, last_updated_on = localtimestamp WHERE id = $1`,
		orderID, goneJSON, q.Total); err != nil {
		return StockAsk{}, fmt.Errorf("item ran out: %w", err)
	}
	// The store has none left: customers stop seeing them as in stock.
	if err := soldOut(ctx, tx, gone); err != nil {
		return StockAsk{}, err
	}
	for _, id := range gone {
		if _, err := tx.Exec(ctx, `INSERT INTO order_out_of_stock_items (order_id, product_id, created_by) VALUES ($1, $2, $3)
ON CONFLICT (order_id, product_id) DO NOTHING`, orderID, id, storeUserID); err != nil {
			return StockAsk{}, fmt.Errorf("item ran out: %w", err)
		}
	}
	actor := "restaurant"
	if o.grocery {
		actor = "grocery"
	}
	names := lineNames(removed)
	if err := logOrder(ctx, tx, orderID, "out_of_stock_asked", actor, strings.Join(names, ", ")); err != nil {
		return StockAsk{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return StockAsk{}, fmt.Errorf("item ran out: %w", err)
	}
	notify(ctx, r.db, o.user, "An item ran out", fmt.Sprintf("Order #%s: the store has run out of %s. Go on without it or cancel? "+
		"If you don't answer in %d minutes, they'll go on without it.", o.no, strings.Join(names, ", "), StockAnswerMinutes))
	return StockAsk{Items: names, NewTotal: q.Total, OldTotal: o.total, NothingLeft: len(kept) == 0}, nil
}

// allOnOrder tells whether every product id is on one of the order's lines.
func allOnOrder(items []map[string]any, ids []string) bool {
	for _, id := range ids {
		if !slices.ContainsFunc(items, func(it map[string]any) bool { return strings.TrimSpace(strVal(it["product_id"])) == id }) {
			return false
		}
	}
	return true
}

// AnswerOutOfStock is the customer's answer: "go_on" takes the items off and
// works the bill out again; "cancel" cancels the order free.
func (r *OrderControlRepository) AnswerOutOfStock(ctx context.Context, userID, orderID, answer string) error {
	if answer != "go_on" && answer != "cancel" {
		return ErrBadStockAnswer
	}
	return r.settleStock(ctx, userID, orderID, answer)
}

// settleStock applies an answer (or, with userID empty, the timeout).
func (r *OrderControlRepository) settleStock(ctx context.Context, userID, orderID, answer string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("answer item ran out: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := readStockOrder(ctx, tx, orderID)
	if userID != "" && (o.user != userID) {
		return ErrOrderNotFound
	}
	if err != nil {
		return err
	}
	if !o.asked || o.answer != "" {
		return ErrNoStockAsk
	}
	kept, removed, q, err := r.priceWithout(ctx, o, o.askedIDs)
	if err != nil {
		return err
	}
	timeout := userID == ""
	if timeout {
		answer = "go_on"
		if len(kept) == 0 {
			answer = "cancel"
		}
	} else if answer == "go_on" && len(kept) == 0 {
		return ErrNothingLeft
	}
	recorded := answer
	if timeout {
		recorded = "timeout_" + answer
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET stock_answer = $2, stock_answered_on = localtimestamp WHERE id = $1`,
		orderID, recorded); err != nil {
		return fmt.Errorf("answer item ran out: %w", err)
	}
	names := strings.Join(lineNames(removed), ", ")
	actor := "customer"
	if timeout {
		actor = "system"
	}
	if answer == "cancel" {
		by := userID
		if timeout {
			by = "order_rules"
		}
		if _, err := tx.Exec(ctx, `UPDATE orders SET status = 'cancelled', cancel_reason = 'out_of_stock', cancelled_by = $2,
  cancelled_on = localtimestamp, last_updated_on = localtimestamp WHERE id = $1`, orderID, by); err != nil {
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
		if err := logOrder(ctx, tx, orderID, "out_of_stock_cancelled", actor, names); err != nil {
			return err
		}
	} else {
		keptJSON, err := json.Marshal(kept)
		if err != nil {
			return fmt.Errorf("answer item ran out: %w", err)
		}
		removedJSON, err := json.Marshal(removed)
		if err != nil {
			return fmt.Errorf("answer item ran out: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE orders SET items = $2, removed_items = coalesce(removed_items, '[]'::jsonb) || $3::jsonb,
  subtotal = $4, delivery_fee = $5, tax_amount = $6, total_amount = $7, discount_amount = $8, last_updated_on = localtimestamp
WHERE id = $1`, orderID, keptJSON, removedJSON, q.Subtotal, q.DeliveryFee+q.HandlingFee+q.SmallOrderFee, q.Tax, q.Total,
			q.Discount); err != nil {
			return fmt.Errorf("answer item ran out: %w", err)
		}
		// Credit beyond the new total goes back; the rider collects the rest.
		cash, err := settleCredit(ctx, tx, orderID, q.Total)
		if err != nil {
			return err
		}
		if cash > 0 {
			_, err = tx.Exec(ctx, `UPDATE payments SET amount = $2, last_updated_on = localtimestamp
WHERE order_id = $1 AND coalesce(is_cod, false) AND status IN ('created', 'cod_pending')`, orderID, cash)
		} else {
			_, err = tx.Exec(ctx, `UPDATE payments SET status = 'cancelled', last_updated_on = localtimestamp
WHERE order_id = $1 AND coalesce(is_cod, false) AND status IN ('created', 'cod_pending')`, orderID)
		}
		if err != nil {
			return fmt.Errorf("answer item ran out: %w", err)
		}
		if err := logOrder(ctx, tx, orderID, "out_of_stock_removed", actor,
			fmt.Sprintf("%s · total %.2f → %.2f", names, o.total, q.Total)); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("answer item ran out: %w", err)
	}
	if answer == "cancel" {
		notify(ctx, r.db, o.storeOwner, "Order cancelled", "Order #"+o.no+" was cancelled because "+names+" ran out.")
		notify(ctx, r.db, o.rider, "Order cancelled", "Order #"+o.no+" was cancelled. You don't need to collect it.")
		if timeout {
			notify(ctx, r.db, o.user, "Order cancelled", "Order #"+o.no+" was cancelled: everything on it ran out.")
		}
		return nil
	}
	notify(ctx, r.db, o.storeOwner, "Go on without it", "Order #"+o.no+": carry on without "+names+".")
	if timeout {
		notify(ctx, r.db, o.user, "Order updated", fmt.Sprintf("Order #%s goes on without %s. New total %.2f.", o.no, names, q.Total))
	}
	return nil
}

// expireStockAsks goes on without the items (or cancels, when nothing is
// left) for customers who didn't answer in time.
func (r *OrderControlRepository) expireStockAsks(ctx context.Context) error {
	rows, err := r.db.Query(ctx, `SELECT id FROM orders WHERE stock_asked_on IS NOT NULL AND stock_answer IS NULL
  AND status NOT IN ('delivered', 'cancelled')
  AND stock_asked_on <= localtimestamp - make_interval(mins => $1)
  AND ($2::text[] IS NULL OR id = ANY($2))`, StockAnswerMinutes, r.only)
	if err != nil {
		return fmt.Errorf("item ran out answers: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("item ran out answers: %w", err)
	}
	var errs []error
	for _, id := range ids {
		if err := r.settleStock(ctx, "", id, ""); err != nil && !errors.Is(err, ErrOrderClosed) && !errors.Is(err, ErrNoStockAsk) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
