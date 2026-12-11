package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Admin's Orders screen: every order on Trdin, finished ones included, found
// by order number, the customer's phone or name, or the store. Before it, a
// cancelled or refunded order disappeared from admin once it left Live orders.

// Filters on admin's Orders screen.
const (
	AdminOrdersAll       = "all"
	AdminOrdersLive      = "live"
	AdminOrdersDelivered = "delivered"
	AdminOrdersCancelled = "cancelled"
	AdminOrdersRefunds   = "refunds"
)

// ErrBadOrderFilter is returned for a filter that isn't one of the above.
var ErrBadOrderFilter = errors.New("unknown orders filter")

// MaxAdminOrders is the most one page lists.
const MaxAdminOrders = 100

// AdminOrderSearch is what admin asked for. Before pages back: orders placed
// before it.
type AdminOrderSearch struct {
	Query  string
	Filter string
	Before *time.Time
	Limit  int
}

// OrderRefundSum sums an order's refunds.
type OrderRefundSum struct {
	// Amount counts refunds given or on their way, not requested or turned down.
	Amount float64 `json:"amount"`
	// Status and Method are the latest refund's.
	Status string `json:"status"`
	Method string `json:"method,omitempty"`
	Count  int    `json:"count"`
}

// AdminOrderRow is one order on admin's Orders screen.
type AdminOrderRow struct {
	ID            string          `json:"id"`
	No            string          `json:"no"`
	Status        string          `json:"status"`
	StoreName     string          `json:"store_name"`
	StoreType     string          `json:"store_type"`
	Total         float64         `json:"total"`
	PlacedOn      time.Time       `json:"placed_on"`
	RiderName     string          `json:"rider_name,omitempty"`
	CustomerName  string          `json:"customer_name"`
	CustomerPhone string          `json:"customer_phone,omitempty"`
	PaymentMethod string          `json:"payment_method"`
	CancelledBy   string          `json:"cancelled_by,omitempty"`
	CancelledRole string          `json:"cancelled_by_role,omitempty"`
	CancelReason  string          `json:"cancel_reason,omitempty"`
	Refund        *OrderRefundSum `json:"refund,omitempty"`
}

// cancelledRoleSQL says who cancelled order o, for people: trdin (admin or
// the support desk), rules (Trdin's automatic order rules), store, customer,
// or "" (not cancelled, or from before this was recorded). orders.cancelled_by
// holds the user id, or "order_rules".
const cancelledRoleSQL = `CASE WHEN o.cancelled_by = 'order_rules' THEN 'rules'
  ELSE coalesce((SELECT CASE WHEN cu.user_type IN ('admin', 'support_agent', 'support_supervisor') THEN 'trdin'
                             WHEN cu.user_type IN ('restaurant', 'grocery') THEN 'store'
                             ELSE cu.user_type END
                 FROM users cu WHERE cu.id = o.cancelled_by), '') END`

// AdminOrderCounts are the numbers on the filter chips.
type AdminOrderCounts struct {
	Today          int `json:"today"`
	Live           int `json:"live"`
	CancelledToday int `json:"cancelled_today"`
	// OpenRefunds are refunds still to finish: requested, approved or sending.
	OpenRefunds int `json:"open_refunds"`
}

// AdminOrderPage is one page of admin's Orders screen. NextBefore pages on;
// nil when there is nothing older.
type AdminOrderPage struct {
	Now        time.Time        `json:"now"`
	Items      []AdminOrderRow  `json:"items"`
	Counts     AdminOrderCounts `json:"counts"`
	NextBefore *time.Time       `json:"next_before"`
}

const adminOrderSelect = `SELECT o.id, o.status, coalesce(rs.name, g.store_name, o.restaurant_name, ''),
  CASE WHEN o.restaurant_id IS NOT NULL THEN 'restaurant' ELSE 'grocery' END,
  coalesce(o.total_amount, 0)::float8, coalesce(o.order_date, o.created_on),
  coalesce(dp.name, ''), coalesce(nullif(trim(concat_ws(' ', u.first_name, u.last_name)), ''), ''),
  coalesce(u.mobileno, ''), coalesce(o.payment_method, ''), coalesce(o.cancelled_by, ''),
  coalesce(o.cancel_reason, ''), ` + cancelledRoleSQL + `, coalesce(rf.n, 0), coalesce(rf.amount, 0)::float8,
  coalesce(rf.status, ''), coalesce(rf.method, '')
FROM orders o
LEFT JOIN restaurants rs ON rs.id = o.restaurant_id
LEFT JOIN grocery_profiles g ON o.restaurant_id IS NULL AND g.id = o.outlet_id
LEFT JOIN delivery_profiles dp ON dp.user_id = o.delivery_person_id
LEFT JOIN users u ON u.id = o.user_id
LEFT JOIN LATERAL (
  SELECT count(*)::int AS n,
         sum(f.amount) FILTER (WHERE ` + liveRefundSQL + `) AS amount,
         (array_agg(f.status ORDER BY f.created_on DESC))[1] AS status,
         (array_agg(f.method ORDER BY f.created_on DESC))[1] AS method
  FROM refunds f WHERE f.order_id = o.id
) rf ON true`

// SearchOrders lists orders newest first for admin, with the chip counts.
func (r *OrderControlRepository) SearchOrders(ctx context.Context, in AdminOrderSearch, now time.Time) (AdminOrderPage, error) {
	out := AdminOrderPage{Now: now, Items: []AdminOrderRow{}}
	if in.Limit <= 0 || in.Limit > MaxAdminOrders {
		in.Limit = 50
	}
	where := []string{"true"}
	args := []any{}
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	switch in.Filter {
	case "", AdminOrdersAll:
	case AdminOrdersLive:
		where = append(where, `o.status NOT IN ('delivered', 'cancelled')`)
	case AdminOrdersDelivered:
		where = append(where, `o.status = 'delivered'`)
	case AdminOrdersCancelled:
		where = append(where, `o.status = 'cancelled'`)
	case AdminOrdersRefunds:
		where = append(where, `coalesce(rf.n, 0) > 0`)
	default:
		return out, ErrBadOrderFilter
	}
	if q := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(in.Query), "#")); q != "" {
		like := arg("%" + escapeLike(q) + "%")
		cond := []string{
			"o.id ILIKE " + like,
			"coalesce(rs.name, g.store_name, o.restaurant_name, '') ILIKE " + like,
			"concat_ws(' ', u.first_name, u.last_name) ILIKE " + like,
		}
		// A phone number: match its digits, however it was typed.
		if digits := onlyDigits(q); len(digits) >= 4 {
			cond = append(cond, "regexp_replace(coalesce(u.mobileno, ''), '\\D', '', 'g') LIKE "+arg("%"+digits+"%"))
		}
		where = append(where, "("+strings.Join(cond, " OR ")+")")
	}
	if in.Before != nil {
		where = append(where, "coalesce(o.order_date, o.created_on) < "+arg(*in.Before))
	}
	limit := arg(in.Limit + 1)
	rows, err := r.db.Query(ctx, adminOrderSelect+`
WHERE `+strings.Join(where, " AND ")+`
ORDER BY coalesce(o.order_date, o.created_on) DESC, o.id DESC
LIMIT `+limit, args...)
	if err != nil {
		return out, fmt.Errorf("search orders: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var o AdminOrderRow
		var refund OrderRefundSum
		if err := rows.Scan(&o.ID, &o.Status, &o.StoreName, &o.StoreType, &o.Total, &o.PlacedOn, &o.RiderName,
			&o.CustomerName, &o.CustomerPhone, &o.PaymentMethod, &o.CancelledBy, &o.CancelReason, &o.CancelledRole,
			&refund.Count, &refund.Amount, &refund.Status, &refund.Method); err != nil {
			return out, fmt.Errorf("read order: %w", err)
		}
		o.No = orderNo(o.ID)
		if refund.Count > 0 {
			o.Refund = &refund
		}
		out.Items = append(out.Items, o)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("search orders: %w", err)
	}
	if len(out.Items) > in.Limit {
		out.Items = out.Items[:in.Limit]
		last := out.Items[len(out.Items)-1].PlacedOn
		out.NextBefore = &last
	}

	err = r.db.QueryRow(ctx, `SELECT
  count(*) FILTER (WHERE coalesce(order_date, created_on) >= date_trunc('day', $1::timestamp)),
  count(*) FILTER (WHERE status NOT IN ('delivered', 'cancelled')),
  count(*) FILTER (WHERE status = 'cancelled' AND coalesce(cancelled_on, status_changed_on, order_date) >= date_trunc('day', $1::timestamp)),
  (SELECT count(*) FROM refunds WHERE status IN ('requested', 'approved', 'sending') AND order_id IS NOT NULL)
FROM orders`, now).Scan(&out.Counts.Today, &out.Counts.Live, &out.Counts.CancelledToday, &out.Counts.OpenRefunds)
	if err != nil {
		return out, fmt.Errorf("count orders: %w", err)
	}
	return out, nil
}

// escapeLike makes s match itself literally inside ILIKE.
func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func onlyDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsDigit(r) && r < unicode.MaxASCII {
			b.WriteRune(r)
		}
	}
	return b.String()
}
