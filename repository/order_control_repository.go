package repository

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Trdin can step into any live order: give it to a rider, offer it to
// riders again, take it off a rider, or cancel it with a refund paid by
// whoever was at fault. Order rules (set by admin) say when an order needs
// Trdin, and can cancel orders a store never accepts. A fleet can take an
// order off its own rider, and a store can ask Trdin for a rider.

var (
	ErrOrderNotFound     = errors.New("order not found")
	ErrOrderClosed       = errors.New("this order is already delivered or cancelled")
	ErrOrderHasRider     = errors.New("this order already has a rider")
	ErrOrderNoRider      = errors.New("this order has no rider")
	ErrOrderNotReady     = errors.New("this order isn't ready for a rider")
	ErrRiderNotAvailable = errors.New("that rider can't take orders right now")
	ErrBadCancel         = errors.New("cancel details are not valid")
	ErrNotYourOrder      = errors.New("this order isn't yours")
	ErrNotYourRider      = errors.New("this rider isn't in your fleet")
	ErrBadRules          = errors.New("order rules are not valid")
)

// Thresholds Live orders uses when admin leaves a "tell Trdin" rule empty.
const (
	defaultNotAcceptedMinutes = 10
	defaultNoRiderMinutes     = 10
	defaultRiderStillMinutes  = 15
)

// Cancel reasons admin picks from.
var CancelReasons = []string{"store_not_accepted", "store_cannot_make", "no_rider", "rider_problem", "customer_asked", "other"}

// PushNotify sends a phone notification; main wires it to FCM when the
// credentials are present. Nil (as in tests) sends nothing.
var PushNotify func(token, title, body string) error

// notify pushes to a user's phone and keeps it in their Notifications list,
// best effort: the action is already done and saved, so a missing token or a
// push failure doesn't undo it.
func notify(ctx context.Context, db queryRowDB, userID, title, body string) {
	if strings.TrimSpace(userID) == "" {
		return
	}
	remember(ctx, db, userID, notifKind(title, body), title, body)
	if PushNotify == nil {
		return
	}
	var token string
	err := db.QueryRow(ctx, `SELECT coalesce(fcm_token, '') FROM users WHERE id = $1`, userID).Scan(&token)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		log.Printf("notify %s: read token: %v", userID, err)
		return
	}
	if token == "" {
		return
	}
	if err := PushNotify(token, title, body); err != nil {
		log.Printf("notify %s: push: %v", userID, err)
	}
}

// OrderRules are admin's rules for stuck orders. A nil CancelUnaccepted
// means orders are never cancelled automatically.
type OrderRules struct {
	CancelUnacceptedMinutes *int       `json:"cancel_unaccepted_minutes"`
	NoRiderMinutes          int        `json:"no_rider_minutes"`
	RiderStillMinutes       int        `json:"rider_still_minutes"`
	WarnStoreFirst          bool       `json:"warn_store_first"`
	WarnFleetFirst          bool       `json:"warn_fleet_first"`
	UpdatedOn               *time.Time `json:"updated_on"`
}

// notAcceptedMinutes is when a pending order shows as needing Trdin.
func (r OrderRules) notAcceptedMinutes() int {
	if r.CancelUnacceptedMinutes != nil {
		return *r.CancelUnacceptedMinutes
	}
	return defaultNotAcceptedMinutes
}

type OrderControlRepository struct {
	db *pgxpool.Pool
	// only limits the rules runner to these orders. Tests set it so a run
	// never touches other orders in the database; nil (every order) in use.
	only []string
}

func NewOrderControlRepository(db *pgxpool.Pool) *OrderControlRepository {
	return &OrderControlRepository{db: db}
}

func (r *OrderControlRepository) WallNow(ctx context.Context) (time.Time, error) {
	return wallNow(ctx, r.db)
}

// Rules reads admin's order rules, with the defaults filled in.
func (r *OrderControlRepository) Rules(ctx context.Context) (OrderRules, error) {
	return readRules(ctx, r.db)
}

func readRules(ctx context.Context, db queryRowDB) (OrderRules, error) {
	var out OrderRules
	var noRider, still *int
	err := db.QueryRow(ctx, `SELECT cancel_unaccepted_minutes, no_rider_minutes, rider_still_minutes, warn_store_first,
  warn_fleet_first, updated_on FROM order_rules WHERE id = 1`).Scan(&out.CancelUnacceptedMinutes, &noRider, &still,
		&out.WarnStoreFirst, &out.WarnFleetFirst, &out.UpdatedOn)
	if errors.Is(err, pgx.ErrNoRows) {
		out.WarnStoreFirst, out.WarnFleetFirst = true, true
		err = nil
	}
	if err != nil {
		return out, fmt.Errorf("read order rules: %w", err)
	}
	out.NoRiderMinutes, out.RiderStillMinutes = defaultNoRiderMinutes, defaultRiderStillMinutes
	if noRider != nil {
		out.NoRiderMinutes = *noRider
	}
	if still != nil {
		out.RiderStillMinutes = *still
	}
	return out, nil
}

// SaveRules stores admin's order rules.
func (r *OrderControlRepository) SaveRules(ctx context.Context, adminID string, in OrderRules) (OrderRules, error) {
	ok := func(m int) bool { return m >= 1 && m <= 1440 }
	if (in.CancelUnacceptedMinutes != nil && !ok(*in.CancelUnacceptedMinutes)) || !ok(in.NoRiderMinutes) || !ok(in.RiderStillMinutes) {
		return OrderRules{}, fmt.Errorf("%w: minutes are 1 to 1440", ErrBadRules)
	}
	if _, err := r.db.Exec(ctx, `INSERT INTO order_rules (id, cancel_unaccepted_minutes, no_rider_minutes, rider_still_minutes,
  warn_store_first, warn_fleet_first, updated_on, updated_by)
VALUES (1, $1, $2, $3, $4, $5, localtimestamp, $6)
ON CONFLICT (id) DO UPDATE SET cancel_unaccepted_minutes = $1, no_rider_minutes = $2, rider_still_minutes = $3,
  warn_store_first = $4, warn_fleet_first = $5, updated_on = localtimestamp, updated_by = $6`,
		in.CancelUnacceptedMinutes, in.NoRiderMinutes, in.RiderStillMinutes, in.WarnStoreFirst, in.WarnFleetFirst, adminID); err != nil {
		return OrderRules{}, fmt.Errorf("save order rules: %w", err)
	}
	return r.Rules(ctx)
}

// ---------------------------------------------------------------- live orders

// LiveOrder is one open order on admin's Live orders screen.
type LiveOrder struct {
	ID           string     `json:"id"`
	No           string     `json:"no"`
	Status       string     `json:"status"`
	StoreName    string     `json:"store_name"`
	StoreType    string     `json:"store_type"`
	Total        float64    `json:"total"`
	PlacedOn     time.Time  `json:"placed_on"`
	WaitingSince time.Time  `json:"waiting_since"`
	RiderID      string     `json:"rider_id,omitempty"`
	RiderName    string     `json:"rider_name,omitempty"`
	FleetName    string     `json:"fleet_name,omitempty"`
	LastMovedOn  *time.Time `json:"last_moved_on,omitempty"`
	AskedTrdin   bool       `json:"asked_trdin"`
	// Stuck: not_accepted | no_rider | rider_still | "" (open, nothing wrong).
	Stuck string `json:"stuck"`
}

// LiveOrders is admin's Live orders screen.
type LiveOrders struct {
	// Now is the wall-clock time the lists were read at, for "waiting 3 days".
	Now         time.Time   `json:"now"`
	Rules       OrderRules  `json:"rules"`
	NotAccepted []LiveOrder `json:"not_accepted"`
	NoRider     []LiveOrder `json:"no_rider"`
	RiderStill  []LiveOrder `json:"rider_still"`
	Open        []LiveOrder `json:"open"`
}

const liveOrderSelect = `SELECT o.id, o.status, coalesce(rs.name, g.store_name, o.restaurant_name, ''),
  CASE WHEN o.restaurant_id IS NOT NULL THEN 'restaurant' ELSE 'grocery' END,
  coalesce(o.total_amount, 0)::float8, coalesce(o.order_date, o.created_on),
  coalesce(o.status_changed_on, o.last_updated_on, o.order_date),
  coalesce(o.delivery_person_id, ''), coalesce(dp.name, ''), coalesce(v.company_name, ''),
  dp.last_moved_on, o.rider_assigned_on, o.rider_asked_on IS NOT NULL, o.accepted_at
FROM orders o
LEFT JOIN restaurants rs ON rs.id = o.restaurant_id
LEFT JOIN grocery_profiles g ON o.restaurant_id IS NULL AND g.id = o.outlet_id
LEFT JOIN delivery_profiles dp ON dp.user_id = o.delivery_person_id
LEFT JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id`

// stuckOf says why an order needs Trdin at now, by the rules.
func stuckOf(o *LiveOrder, accepted bool, assignedOn *time.Time, rules OrderRules, now time.Time) {
	o.Stuck = ""
	waited := func(since time.Time, mins int) bool { return !since.After(now.Add(-time.Duration(mins) * time.Minute)) }
	switch {
	case o.Status == "pending" && !accepted:
		o.WaitingSince = o.PlacedOn
		if waited(o.PlacedOn, rules.notAcceptedMinutes()) {
			o.Stuck = "not_accepted"
		}
	case o.Status == "ready" && o.RiderID == "":
		if o.AskedTrdin || waited(o.WaitingSince, rules.NoRiderMinutes) {
			o.Stuck = "no_rider"
		}
	case o.RiderID != "" && slices.Contains([]string{"ready", "picked_up", "in_transit"}, o.Status):
		since := o.WaitingSince
		if assignedOn != nil {
			since = *assignedOn
		}
		if o.LastMovedOn != nil && o.LastMovedOn.After(since) {
			since = *o.LastMovedOn
		}
		o.WaitingSince = since
		if waited(since, rules.RiderStillMinutes) {
			o.Stuck = "rider_still"
		}
	}
}

func scanLiveOrders(rows pgx.Rows, rules OrderRules, now time.Time) ([]LiveOrder, error) {
	defer rows.Close()
	out := []LiveOrder{}
	for rows.Next() {
		var o LiveOrder
		var assignedOn, acceptedAt *time.Time
		if err := rows.Scan(&o.ID, &o.Status, &o.StoreName, &o.StoreType, &o.Total, &o.PlacedOn, &o.WaitingSince,
			&o.RiderID, &o.RiderName, &o.FleetName, &o.LastMovedOn, &assignedOn, &o.AskedTrdin, &acceptedAt); err != nil {
			return nil, fmt.Errorf("scan live order: %w", err)
		}
		o.No = orderNo(o.ID)
		stuckOf(&o, acceptedAt != nil, assignedOn, rules, now)
		out = append(out, o)
	}
	return out, rows.Err()
}

// Live lists every open order, and those that need Trdin by kind, oldest
// wait first.
func (r *OrderControlRepository) Live(ctx context.Context, now time.Time) (LiveOrders, error) {
	out := LiveOrders{Now: now, NotAccepted: []LiveOrder{}, NoRider: []LiveOrder{}, RiderStill: []LiveOrder{}}
	rules, err := r.Rules(ctx)
	if err != nil {
		return out, err
	}
	out.Rules = rules
	rows, err := r.db.Query(ctx, liveOrderSelect+`
WHERE o.status NOT IN ('delivered', 'cancelled')
ORDER BY coalesce(o.order_date, o.created_on)`)
	if err != nil {
		return out, fmt.Errorf("live orders: %w", err)
	}
	out.Open, err = scanLiveOrders(rows, rules, now)
	if err != nil {
		return out, err
	}
	for _, o := range out.Open {
		switch o.Stuck {
		case "not_accepted":
			out.NotAccepted = append(out.NotAccepted, o)
		case "no_rider":
			out.NoRider = append(out.NoRider, o)
		case "rider_still":
			out.RiderStill = append(out.RiderStill, o)
		}
	}
	byWait := func(a, b LiveOrder) int { return a.WaitingSince.Compare(b.WaitingSince) }
	slices.SortStableFunc(out.NotAccepted, byWait)
	slices.SortStableFunc(out.NoRider, byWait)
	slices.SortStableFunc(out.RiderStill, byWait)
	return out, nil
}

// ---------------------------------------------------------------- one order

// OrderEvent is one line of an order's history.
type OrderEvent struct {
	Kind  string    `json:"kind"`
	At    time.Time `json:"at"`
	Actor string    `json:"actor"`
	Note  string    `json:"note,omitempty"`
}

// OrderParty is someone on an order.
type OrderParty struct {
	UserID string `json:"user_id"`
	ID     string `json:"id,omitempty"`
	Name   string `json:"name"`
	Type   string `json:"type,omitempty"`
	Phone  string `json:"phone,omitempty"`
	Fleet  string `json:"fleet,omitempty"`
	// FleetID and FleetUserID are the rider's fleet and its owner.
	FleetID     string `json:"fleet_id,omitempty"`
	FleetUserID string `json:"-"`
	Address     string `json:"address,omitempty"`
}

// OrderControl is admin's one-order screen. The customer's name comes from
// their account only: orders.customer_name holds the address label the
// customer app sends ("Home"), not a name.
type OrderControl struct {
	LiveOrder
	Now           time.Time       `json:"now"`
	Store         OrderParty      `json:"store"`
	Customer      OrderParty      `json:"customer"`
	Rider         *OrderParty     `json:"rider"`
	PaidOnline    float64         `json:"paid_online"`
	PaymentLabel  string          `json:"payment_method"`
	CancelReason  string          `json:"cancel_reason,omitempty"`
	CancelNote    string          `json:"cancel_message,omitempty"`
	CancelledBy   string          `json:"cancelled_by,omitempty"`
	CancelledRole string          `json:"cancelled_by_role,omitempty"`
	CancelledOn   *time.Time      `json:"cancelled_on,omitempty"`
	Refunds       []OrderRefund   `json:"refunds"`
	RefundAmount  float64         `json:"refund_amount"`
	RefundPaidBy  string          `json:"refund_paid_by,omitempty"`
	CreditUsed    float64         `json:"credit_used"` // Trdin credit on the order; a cancel gives it back
	AcceptedAt    *time.Time      `json:"accepted_at"`
	CancelAsk     *OrderCancelAsk `json:"cancel_ask,omitempty"`
	History       []OrderEvent    `json:"history"`
	Can           struct {
		Assign  bool `json:"assign"`
		Reoffer bool `json:"reoffer"`
		Release bool `json:"release"`
		Cancel  bool `json:"cancel"`
	} `json:"can"`
}

// OrderCancelAsk is a customer's request to cancel, made after the store
// accepted the order.
type OrderCancelAsk struct {
	On     time.Time `json:"on"`
	Reason string    `json:"reason"`
}

// Order reads one order with who's on it, its history and what Trdin can do.
func (r *OrderControlRepository) Order(ctx context.Context, id string, now time.Time) (OrderControl, error) {
	var out OrderControl
	rules, err := r.Rules(ctx)
	if err != nil {
		return out, err
	}
	rows, err := r.db.Query(ctx, liveOrderSelect+` WHERE o.id = $1`, id)
	if err != nil {
		return out, fmt.Errorf("read order: %w", err)
	}
	list, err := scanLiveOrders(rows, rules, now)
	if err != nil {
		return out, err
	}
	if len(list) == 0 {
		return out, ErrOrderNotFound
	}
	out.LiveOrder = list[0]
	out.Now = now
	var acceptedAt, cancelledOn, askedOn *time.Time
	var paid float64
	var askReason string
	err = r.db.QueryRow(ctx, `SELECT coalesce(o.restaurant_id, o.outlet_id, ''), coalesce(rs.created_by, g.user_id, ''),
  coalesce(o.user_id, ''), coalesce(nullif(trim(concat_ws(' ', u.first_name, u.last_name)), ''), ''),
  coalesce(o.delivery_address, ''), coalesce(o.payment_method, ''), o.accepted_at, coalesce(o.cancel_reason, ''),
  coalesce(o.cancel_message, ''), o.cancelled_on, coalesce(o.refund_amount, 0)::float8, coalesce(o.refund_paid_by, ''),
  (`+paidOnlineSQL+`), coalesce(o.credit_used, 0)::float8, o.cancel_asked_on, coalesce(o.cancel_ask_reason, ''),
  coalesce(o.cancelled_by, ''), `+cancelledRoleSQL+`
FROM orders o
LEFT JOIN restaurants rs ON rs.id = o.restaurant_id
LEFT JOIN grocery_profiles g ON o.restaurant_id IS NULL AND g.id = o.outlet_id
LEFT JOIN users u ON u.id = o.user_id
WHERE o.id = $1`, id).Scan(&out.Store.ID, &out.Store.UserID, &out.Customer.UserID, &out.Customer.Name,
		&out.Customer.Address, &out.PaymentLabel, &acceptedAt, &out.CancelReason, &out.CancelNote, &cancelledOn,
		&out.RefundAmount, &out.RefundPaidBy, &paid, &out.CreditUsed, &askedOn, &askReason, &out.CancelledBy, &out.CancelledRole)
	if err != nil {
		return out, fmt.Errorf("read order: %w", err)
	}
	out.CancelledOn = cancelledOn
	if out.Refunds, err = orderRefunds(ctx, r.db, id); err != nil {
		return out, err
	}
	out.PaidOnline = math.Round(paid*100) / 100
	out.AcceptedAt = acceptedAt
	if askedOn != nil {
		out.CancelAsk = &OrderCancelAsk{On: *askedOn, Reason: askReason}
	}
	out.Store.Name, out.Store.Type = out.StoreName, out.StoreType
	if out.RiderID != "" {
		rider, err := riderParty(ctx, r.db, out.RiderID)
		if err != nil {
			return out, err
		}
		out.Rider = &rider
	}
	if out.History, err = orderHistory(ctx, r.db, id, out.PlacedOn, acceptedAt); err != nil {
		return out, err
	}
	open := out.Status != "delivered" && out.Status != "cancelled"
	out.Can.Assign = open && out.RiderID == ""
	out.Can.Reoffer = open && out.RiderID == "" && out.Status == "ready"
	out.Can.Release = open && out.RiderID != ""
	out.Can.Cancel = open
	return out, nil
}

// OrderRefund is one refund on an order, as admin sees it.
type OrderRefund struct {
	ID            string     `json:"id"`
	Amount        float64    `json:"amount"`
	Status        string     `json:"status"`
	Origin        string     `json:"origin,omitempty"` // request | cancel
	Method        string     `json:"method,omitempty"` // credit | bank, once chosen
	PaidBy        string     `json:"paid_by,omitempty"`
	Reason        string     `json:"reason,omitempty"`
	CreatedOn     time.Time  `json:"created_on"`
	DecidedOn     *time.Time `json:"decided_on,omitempty"`
	SentOn        *time.Time `json:"sent_on,omitempty"`
	BankReference string     `json:"bank_reference,omitempty"`
}

// orderRefunds lists an order's refunds, oldest first.
func orderRefunds(ctx context.Context, db rowsQuerier, orderID string) ([]OrderRefund, error) {
	rows, err := db.Query(ctx, `SELECT id, amount::float8, status, coalesce(origin, ''), coalesce(method, ''),
  coalesce(paid_by, ''), coalesce(reason, ''), created_on, decided_on, sent_on, coalesce(bank_reference, '')
FROM refunds WHERE order_id = $1 ORDER BY created_on, id`, orderID)
	if err != nil {
		return nil, fmt.Errorf("order refunds: %w", err)
	}
	defer rows.Close()
	out := []OrderRefund{}
	for rows.Next() {
		var f OrderRefund
		if err := rows.Scan(&f.ID, &f.Amount, &f.Status, &f.Origin, &f.Method, &f.PaidBy, &f.Reason, &f.CreatedOn,
			&f.DecidedOn, &f.SentOn, &f.BankReference); err != nil {
			return nil, fmt.Errorf("read refund: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

func riderParty(ctx context.Context, db queryRowDB, riderUserID string) (OrderParty, error) {
	p := OrderParty{UserID: riderUserID}
	err := db.QueryRow(ctx, `SELECT dp.id, dp.name, coalesce(dp.phone, ''), coalesce(v.company_name, ''), coalesce(v.id, ''),
  coalesce(v.user_id, '')
FROM delivery_profiles dp LEFT JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id WHERE dp.user_id = $1`, riderUserID).
		Scan(&p.ID, &p.Name, &p.Phone, &p.Fleet, &p.FleetID, &p.FleetUserID)
	if errors.Is(err, pgx.ErrNoRows) {
		p.Name = ""
		return p, nil
	}
	if err != nil {
		return p, fmt.Errorf("read rider: %w", err)
	}
	return p, nil
}

// orderHistory is what happened to an order, oldest first: when it was
// placed and accepted, each status change and every step Trdin, a fleet or
// the store took.
func orderHistory(ctx context.Context, db rowsQuerier, orderID string, placed time.Time, acceptedAt *time.Time) ([]OrderEvent, error) {
	out := []OrderEvent{{Kind: "placed", At: placed, Actor: "customer"}}
	rows, err := db.Query(ctx, `SELECT coalesce(status, ''), timestamp, coalesce(actor_type, 'system'), coalesce(notes, '')
FROM delivery_trace_events WHERE order_id = $1 ORDER BY timestamp, id`, orderID)
	if err != nil {
		return nil, fmt.Errorf("order history: %w", err)
	}
	defer rows.Close()
	sawAccept := false
	var stamps, echoes []OrderEvent
	for rows.Next() {
		var e OrderEvent
		var note string
		if err := rows.Scan(&e.Kind, &e.At, &e.Actor, &note); err != nil {
			return nil, fmt.Errorf("scan history: %w", err)
		}
		switch {
		case note == "status":
			// A status change: the kind is the new status.
			stamps = append(stamps, e)
			continue
		case e.Kind == "accepted" && e.Actor == "delivery_partner":
			e.Kind = "rider_accepted"
		case e.Actor == "delivery_partner" && slices.Contains(riderStatusEchoes, e.Kind):
			echoes = append(echoes, e)
			continue
		default:
			e.Note = note
		}
		if e.Kind == "confirmed" || e.Kind == "preparing" {
			sawAccept = true
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("order history: %w", err)
	}
	// A rider's step is written twice: the rider's own line and the status
	// stamp. Keep one, saying the rider did it. Orders from before the stamp
	// keep the rider's line.
	for _, e := range echoes {
		kind := e.Kind
		if kind == "out_for_delivery" {
			kind = "in_transit"
		}
		e.Kind = kind
		if i := slices.IndexFunc(stamps, func(s OrderEvent) bool {
			d := s.At.Sub(e.At)
			return s.Kind == kind && s.Actor == "system" && d < 10*time.Second && d > -10*time.Second
		}); i >= 0 {
			stamps[i].Actor = "delivery_partner"
			continue
		}
		out = append(out, e)
	}
	// A Trdin or fleet step that changed the status says so itself.
	for _, e := range out {
		caused, ok := stepStatus[e.Kind]
		if !ok {
			continue
		}
		stamps = slices.DeleteFunc(stamps, func(s OrderEvent) bool {
			d := s.At.Sub(e.At)
			return s.Kind == caused && s.Actor == "system" && d < 10*time.Second && d > -10*time.Second
		})
	}
	for _, e := range stamps {
		if e.Kind == "confirmed" || e.Kind == "preparing" {
			sawAccept = true
		}
		out = append(out, e)
	}
	if acceptedAt != nil && !sawAccept {
		out = append(out, OrderEvent{Kind: "store_accepted", At: *acceptedAt, Actor: "restaurant"})
	}
	slices.SortStableFunc(out, func(a, b OrderEvent) int { return a.At.Compare(b.At) })
	return out, nil
}

// paidOnlineSQL is what the customer of order o paid online and hasn't had
// back: captured less refunded through the gateway, less refunds Trdin or
// the support desk already gave on the order (those have no payment).
// Cash on delivery counts nothing.
const paidOnlineSQL = `greatest(0,
  coalesce((SELECT sum(p.amount_captured - coalesce(p.amount_refunded, 0)) FROM payments p
            WHERE p.order_id = o.id AND NOT coalesce(p.is_cod, false)), 0)
  - coalesce((SELECT sum(f.amount) FROM refunds f WHERE f.order_id = o.id AND f.payment_id IS NULL AND ` + liveRefundSQL + `), 0))::float8`

// riderStatusEchoes are the steps a rider's app logs alongside the status
// change it makes.
var riderStatusEchoes = []string{"picked_up", "in_transit", "out_for_delivery", "delivered"}

// stepStatus is the status a Trdin or fleet step sets.
var stepStatus = map[string]string{
	"trdin_cancelled": "cancelled", "rule_cancelled": "cancelled",
	"trdin_released": "ready", "fleet_released": "ready",
}

// logOrder writes a step into an order's history.
func logOrder(ctx context.Context, tx pgx.Tx, orderID, kind, actor, note string) error {
	if _, err := tx.Exec(ctx, `INSERT INTO delivery_trace_events (id, order_id, status, timestamp, actor_type, notes)
VALUES ($1, $2, $3, localtimestamp, $4, $5)`, GetIdToRecord("DTRC"), orderID, kind, actor, note); err != nil {
		return fmt.Errorf("log order step: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------- steps

type lockedOrder struct {
	status, rider, user, storeOwner, no string
	total                               float64
}

func lockOrder(ctx context.Context, tx pgx.Tx, id string) (lockedOrder, error) {
	var o lockedOrder
	err := tx.QueryRow(ctx, `SELECT o.status, coalesce(o.delivery_person_id, ''), coalesce(o.user_id, ''),
  coalesce((SELECT created_by FROM restaurants WHERE id = o.restaurant_id),
           (SELECT user_id FROM grocery_profiles WHERE id = o.outlet_id AND o.restaurant_id IS NULL), ''),
  coalesce(o.total_amount, 0)::float8
FROM orders o WHERE o.id = $1 FOR UPDATE`, id).Scan(&o.status, &o.rider, &o.user, &o.storeOwner, &o.total)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, ErrOrderNotFound
	}
	if err != nil {
		return o, fmt.Errorf("read order: %w", err)
	}
	o.no = orderNo(id)
	if o.status == "delivered" || o.status == "cancelled" {
		return o, ErrOrderClosed
	}
	return o, nil
}

// Assign gives an order with no rider to an active rider (admin picks one
// who's online). The rider is told at once.
func (r *OrderControlRepository) Assign(ctx context.Context, adminID, orderID, riderUserID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("assign rider: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := lockOrder(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if o.rider != "" {
		return ErrOrderHasRider
	}
	var name string
	var ok bool
	err = tx.QueryRow(ctx, `SELECT dp.name, dp.is_active AND NOT EXISTS (
  SELECT 1 FROM partner_actions a WHERE a.partner_type = 'fleet' AND a.partner_id = dp.vendor_id AND a.action = 'suspend'
    AND a.lifted_on IS NULL AND (a.ends_on IS NULL OR a.ends_on > localtimestamp))
FROM delivery_profiles dp WHERE dp.user_id = $1`, riderUserID).Scan(&name, &ok)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !ok) {
		return ErrRiderNotAvailable
	}
	if err != nil {
		return fmt.Errorf("assign rider: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET delivery_person_id = $2, rider_assigned_on = localtimestamp,
  rider_asked_on = NULL, last_updated_on = localtimestamp WHERE id = $1`, orderID, riderUserID); err != nil {
		return fmt.Errorf("assign rider: %w", err)
	}
	if err := logOrder(ctx, tx, orderID, "trdin_assigned", "admin", name); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("assign rider: %w", err)
	}
	notify(ctx, r.db, riderUserID, "New order from Trdin", "Trdin gave you order #"+o.no+". Open the app to start.")
	return nil
}

// Reoffer puts a ready order with no rider back on top of every rider's
// requests, including riders who skipped it.
func (r *OrderControlRepository) Reoffer(ctx context.Context, adminID, orderID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("offer again: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := lockOrder(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if o.rider != "" {
		return ErrOrderHasRider
	}
	if o.status != "ready" {
		return ErrOrderNotReady
	}
	if _, err := tx.Exec(ctx, `DELETE FROM rider_request_log WHERE order_id = $1 AND action = 'skipped'`, orderID); err != nil {
		return fmt.Errorf("offer again: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET reoffered_on = localtimestamp, last_updated_on = localtimestamp WHERE id = $1`, orderID); err != nil {
		return fmt.Errorf("offer again: %w", err)
	}
	if err := logOrder(ctx, tx, orderID, "trdin_reoffered", "admin", ""); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// releaseOrderTx takes an order off its rider inside tx: it goes back to
// every other rider as a ready order, and not to this rider again. After the
// commit, call notifyReleased.
func releaseOrderTx(ctx context.Context, tx pgx.Tx, orderID, actor, kind string, o lockedOrder) (OrderParty, error) {
	rider, err := riderParty(ctx, tx, o.rider)
	if err != nil {
		return rider, err
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET delivery_person_id = NULL, rider_assigned_on = NULL,
  delivery_status = CASE WHEN status IN ('picked_up', 'in_transit', 'out_for_delivery') THEN 'ready' ELSE delivery_status END,
  status = CASE WHEN status IN ('picked_up', 'in_transit', 'out_for_delivery') THEN 'ready' ELSE status END,
  reoffered_on = localtimestamp, last_updated_on = localtimestamp WHERE id = $1`, orderID); err != nil {
		return rider, fmt.Errorf("take order off rider: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE delivery_tasks SET status = 'cancelled', last_updated_on = localtimestamp
WHERE order_id = $1 AND status NOT IN ('delivered', 'cancelled')`, orderID); err != nil {
		return rider, fmt.Errorf("take order off rider: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO rider_request_log (rider_id, order_id, action) VALUES ($1, $2, 'skipped')
ON CONFLICT DO NOTHING`, o.rider, orderID); err != nil {
		return rider, fmt.Errorf("take order off rider: %w", err)
	}
	return rider, logOrder(ctx, tx, orderID, kind, actor, rider.Name)
}

// notifyReleased tells the rider, and their fleet owner when Trdin did it.
func notifyReleased(ctx context.Context, db queryRowDB, kind string, o lockedOrder, rider OrderParty) {
	notify(ctx, db, o.rider, "Order taken off you", "Order #"+o.no+" was taken off you and offered to other riders.")
	if kind == "trdin_released" {
		notify(ctx, db, rider.FleetUserID, "Trdin stepped in", "Trdin took order #"+o.no+" off "+rider.Name+".")
	}
}

func releaseOrder(ctx context.Context, db *pgxpool.Pool, tx pgx.Tx, orderID, actor, kind string, o lockedOrder) error {
	rider, err := releaseOrderTx(ctx, tx, orderID, actor, kind, o)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("take order off rider: %w", err)
	}
	notifyReleased(ctx, db, kind, o, rider)
	return nil
}

// Release is Trdin taking an order off its rider.
func (r *OrderControlRepository) Release(ctx context.Context, adminID, orderID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("take order off rider: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := lockOrder(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if o.rider == "" {
		return ErrOrderNoRider
	}
	return releaseOrder(ctx, r.db, tx, orderID, "admin", "trdin_released", o)
}

// FleetRelease is a fleet owner taking the order off one of their own riders
// (riderProfileID is the delivery profile, as the fleet's screens use).
func (r *OrderControlRepository) FleetRelease(ctx context.Context, fleetUserID, riderProfileID string) (string, error) {
	var riderUser string
	err := r.db.QueryRow(ctx, `SELECT dp.user_id FROM delivery_profiles dp JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id
WHERE dp.id = $1 AND v.user_id = $2`, riderProfileID, fleetUserID).Scan(&riderUser)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotYourRider
	}
	if err != nil {
		return "", fmt.Errorf("take order off rider: %w", err)
	}
	var orderID string
	err = r.db.QueryRow(ctx, `SELECT id FROM orders WHERE delivery_person_id = $1 AND status NOT IN ('delivered', 'cancelled')
ORDER BY last_updated_on DESC NULLS LAST LIMIT 1`, riderUser).Scan(&orderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrOrderNoRider
	}
	if err != nil {
		return "", fmt.Errorf("take order off rider: %w", err)
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("take order off rider: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := lockOrder(ctx, tx, orderID)
	if err != nil {
		return "", err
	}
	if o.rider != riderUser {
		return "", ErrOrderNoRider
	}
	return orderID, releaseOrder(ctx, r.db, tx, orderID, "delivery_vendor", "fleet_released", o)
}

// CancelInput is admin's Cancel and refund form. Refund: full | part. Payer:
// store | fleet | trdin. Orders paid in cash on delivery have nothing to
// refund, so Refund and Payer are ignored for them.
type CancelInput struct {
	Reason  string  `json:"reason"`
	Refund  string  `json:"refund"`
	Amount  float64 `json:"amount"`
	Payer   string  `json:"payer"`
	Message string  `json:"message"`
}

// Cancel cancels an open order for Trdin, refunds what the customer paid
// online (all or part) and charges it to the store's or the rider's fleet's
// next payout, or to Trdin. The customer, store and rider are told.
func (r *OrderControlRepository) Cancel(ctx context.Context, adminID, orderID string, in CancelInput) error {
	return r.cancelForTrdin(ctx, adminID, "admin", -1, orderID, in)
}

// DeskCancel is Cancel for a support agent or supervisor answering a
// customer's request to cancel: the refund may be at most their limit
// (negative: no limit).
func (r *OrderControlRepository) DeskCancel(ctx context.Context, staffID string, limit float64, orderID string, in CancelInput) error {
	return r.cancelForTrdin(ctx, staffID, "support", limit, orderID, in)
}

func (r *OrderControlRepository) cancelForTrdin(ctx context.Context, adminID, actor string, limit float64, orderID string, in CancelInput) error {
	if !slices.Contains(CancelReasons, in.Reason) {
		return fmt.Errorf("%w: pick why", ErrBadCancel)
	}
	in.Message = strings.TrimSpace(in.Message)
	if len([]rune(in.Message)) > 500 {
		return fmt.Errorf("%w: message is too long", ErrBadCancel)
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := lockOrder(ctx, tx, orderID)
	if err != nil {
		return err
	}
	var paid float64
	if err := tx.QueryRow(ctx, `SELECT `+paidOnlineSQL+` FROM orders o WHERE o.id = $1`, orderID).Scan(&paid); err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	refund, kind, payer := 0.0, "", ""
	if paid > 0.004 {
		switch in.Refund {
		case "full":
			refund = paid
		case "part":
			if in.Amount <= 0 || in.Amount > paid+0.001 {
				return fmt.Errorf("%w: the part refund must be more than 0 and at most %.2f", ErrBadCancel, paid)
			}
			refund = in.Amount
		default:
			return fmt.Errorf("%w: choose the refund", ErrBadCancel)
		}
		refund = math.Round(refund*100) / 100
		if limit >= 0 && refund > limit+0.001 {
			return fmt.Errorf("%w: you may refund up to %.2f", ErrOverLimit, limit)
		}
		switch in.Payer {
		case "store":
			if kind, payer, err = payerFor(ctx, tx, orderID, "restaurant"); err != nil {
				return fmt.Errorf("cancel order: %w", err)
			}
		case "fleet":
			if kind, payer, err = payerFor(ctx, tx, orderID, "rider"); err != nil {
				return fmt.Errorf("cancel order: %w", err)
			}
			if kind != "fleet" {
				return fmt.Errorf("%w: no rider's fleet is on this order", ErrBadCancel)
			}
		case "trdin":
			kind = "trdin"
		default:
			return fmt.Errorf("%w: choose who pays", ErrBadCancel)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET status = 'cancelled', cancel_reason = $2, cancel_message = nullif($3, ''),
  cancelled_by = $4, cancelled_on = localtimestamp, refund_amount = $5, refund_paid_by = nullif($6, ''),
  refund_payer_id = nullif($7, ''), last_updated_on = localtimestamp WHERE id = $1`,
		orderID, in.Reason, in.Message, adminID, refund, kind, payer); err != nil {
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
	if refund > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO refunds (id, user_id, amount, reason, status, refund_date, created_on,
  last_updated_on, created_by, order_id, origin, method, paid_by, payer_id, decided_by, decided_on)
VALUES ($1, nullif($2, ''), $3, $4, 'approved', localtimestamp, localtimestamp, localtimestamp,
  (SELECT id FROM users WHERE id = $5), $6, 'cancel', 'gateway', $7, nullif($8, ''), $5, localtimestamp)`,
			GetIdToRecord("RFND"), o.user, refund, "Cancelled by Trdin: "+in.Reason, adminID, orderID, kind, payer); err != nil {
			return fmt.Errorf("record refund: %w", err)
		}
	}
	note := in.Reason
	if refund > 0 {
		note = fmt.Sprintf("%s · refund %.2f paid by %s", in.Reason, refund, kind)
	}
	if actor != "admin" {
		// The trace log knows Trdin only as admin; the note says who.
		note = actor + " · " + note
	}
	if err := logOrder(ctx, tx, orderID, "trdin_cancelled", "admin", note); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	body := "Trdin cancelled order #" + o.no + "."
	if in.Message != "" {
		body = in.Message
	}
	notify(ctx, r.db, o.user, "Order cancelled", body)
	notify(ctx, r.db, o.storeOwner, "Order cancelled by Trdin", "Trdin cancelled order #"+o.no+".")
	notify(ctx, r.db, o.rider, "Order cancelled by Trdin", "Order #"+o.no+" was cancelled. You don't need to deliver it.")
	return nil
}

// AskForRider is a store asking Trdin to find a rider for its ready order.
func (r *OrderControlRepository) AskForRider(ctx context.Context, storeUserID, orderID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("ask for a rider: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := lockOrder(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if strings.TrimSpace(o.storeOwner) != strings.TrimSpace(storeUserID) || o.storeOwner == "" {
		return ErrNotYourOrder
	}
	if o.rider != "" {
		return ErrOrderHasRider
	}
	if o.status != "ready" {
		return ErrOrderNotReady
	}
	tag, err := tx.Exec(ctx, `UPDATE orders SET rider_asked_on = localtimestamp WHERE id = $1 AND rider_asked_on IS NULL`, orderID)
	if err != nil {
		return fmt.Errorf("ask for a rider: %w", err)
	}
	if tag.RowsAffected() > 0 {
		actor := "restaurant"
		var isGrocery bool
		if err := tx.QueryRow(ctx, `SELECT restaurant_id IS NULL FROM orders WHERE id = $1`, orderID).Scan(&isGrocery); err == nil && isGrocery {
			actor = "grocery"
		}
		if err := logOrder(ctx, tx, orderID, "store_asked_rider", actor, ""); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// OnlineRider is a rider admin can give an order to.
type OnlineRider struct {
	UserID   string  `json:"user_id"`
	Name     string  `json:"name"`
	Fleet    string  `json:"fleet"`
	Vehicle  string  `json:"vehicle"`
	OnTrip   bool    `json:"on_trip"`
	Distance float64 `json:"distance_km"`
}

// OnlineRiders lists active riders who are online now, those free first and
// nearest the order's pickup when both are known.
func (r *OrderControlRepository) OnlineRiders(ctx context.Context, orderID string) ([]OnlineRider, error) {
	var pLat, pLng *float64
	err := r.db.QueryRow(ctx, `SELECT
  CASE WHEN v.address->>'latitude' ~ '^\s*-?[0-9]+(\.[0-9]+)?\s*$' THEN (v.address->>'latitude')::float8 END,
  CASE WHEN v.address->>'longitude' ~ '^\s*-?[0-9]+(\.[0-9]+)?\s*$' THEN (v.address->>'longitude')::float8 END
FROM orders o JOIN vendor_outlets v ON v.id = o.outlet_id OR v.restaurant_id = o.restaurant_id
WHERE o.id = $1 ORDER BY (v.id = o.outlet_id) DESC, v.is_active DESC LIMIT 1`, orderID).Scan(&pLat, &pLng)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("order pickup: %w", err)
	}
	rows, err := r.db.Query(ctx, `SELECT dp.user_id, dp.name, coalesce(v.company_name, ''), coalesce(dp.vehicle_type, ''),
  EXISTS (SELECT 1 FROM orders o WHERE o.delivery_person_id = dp.user_id AND o.status NOT IN ('delivered', 'cancelled')),
  dp.current_lat::float8, dp.current_lng::float8
FROM delivery_profiles dp LEFT JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id
WHERE dp.is_online AND dp.is_active AND dp.user_id IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type = 'fleet' AND a.partner_id = dp.vendor_id
                  AND a.action = 'suspend' AND a.lifted_on IS NULL AND (a.ends_on IS NULL OR a.ends_on > localtimestamp))
ORDER BY dp.name`)
	if err != nil {
		return nil, fmt.Errorf("online riders: %w", err)
	}
	defer rows.Close()
	out := []OnlineRider{}
	for rows.Next() {
		var o OnlineRider
		var lat, lng *float64
		if err := rows.Scan(&o.UserID, &o.Name, &o.Fleet, &o.Vehicle, &o.OnTrip, &lat, &lng); err != nil {
			return nil, fmt.Errorf("scan rider: %w", err)
		}
		o.Distance = -1
		if pLat != nil && pLng != nil && lat != nil && lng != nil {
			if la, ln, ok := mapPoint(*lat, *lng); ok {
				o.Distance = distanceKm(*pLat, *pLng, la, ln)
			}
		}
		out = append(out, o)
	}
	slices.SortStableFunc(out, func(a, b OnlineRider) int {
		if a.OnTrip != b.OnTrip {
			if a.OnTrip {
				return 1
			}
			return -1
		}
		switch {
		case a.Distance >= 0 && b.Distance >= 0:
			return int(math.Copysign(1, a.Distance-b.Distance)) * btoi(a.Distance != b.Distance)
		case a.Distance >= 0:
			return -1
		case b.Distance >= 0:
			return 1
		}
		return 0
	})
	return out, rows.Err()
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------- rules runner

// RunRules applies admin's order rules once: it warns stores whose orders
// wait half the time to be cancelled, cancels (and fully refunds) orders a
// store never accepted in time, and tells fleet owners when their rider
// holding an order stops moving (at half the time when they're told first).
// It also lifts Trdin's and fleets' actions that have reached their end.
// Several servers may run it at once; only one does the work.
func (r *OrderControlRepository) RunRules(ctx context.Context) error {
	conn, err := r.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("order rules: %w", err)
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(46046)`).Scan(&locked); err != nil {
		return fmt.Errorf("order rules: %w", err)
	}
	if !locked {
		return nil
	}
	defer func() { _, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(46046)`) }()

	// Each part runs even when another fails, so one bad order doesn't stop
	// the rest.
	errs := []error{r.liftEnded(ctx), r.expireStockAsks(ctx)}
	rules, err := r.Rules(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	if rules.CancelUnacceptedMinutes != nil {
		mins := *rules.CancelUnacceptedMinutes
		if rules.WarnStoreFirst {
			errs = append(errs, r.warnStores(ctx, (mins+1)/2, mins))
		}
		errs = append(errs, r.cancelUnaccepted(ctx, mins))
	}
	tellFleetAt := rules.RiderStillMinutes
	if rules.WarnFleetFirst {
		tellFleetAt = (rules.RiderStillMinutes + 1) / 2
	}
	return errors.Join(append(errs, r.warnFleets(ctx, tellFleetAt))...)
}

func (r *OrderControlRepository) warnStores(ctx context.Context, at, cancelAt int) error {
	rows, err := r.db.Query(ctx, `UPDATE orders o SET store_warned_on = localtimestamp
WHERE o.status = 'pending' AND o.accepted_at IS NULL AND o.store_warned_on IS NULL
  AND coalesce(o.order_date, o.created_on) <= localtimestamp - make_interval(mins => $1)
  AND ($2::text[] IS NULL OR o.id = ANY($2))
RETURNING o.id, coalesce((SELECT created_by FROM restaurants WHERE id = o.restaurant_id),
  (SELECT user_id FROM grocery_profiles WHERE id = o.outlet_id AND o.restaurant_id IS NULL), '')`, at, r.only)
	if err != nil {
		return fmt.Errorf("warn stores: %w", err)
	}
	type warn struct{ id, owner string }
	var list []warn
	for rows.Next() {
		var w warn
		if err := rows.Scan(&w.id, &w.owner); err != nil {
			rows.Close()
			return fmt.Errorf("warn stores: %w", err)
		}
		list = append(list, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("warn stores: %w", err)
	}
	for _, w := range list {
		if err := r.logStep(ctx, w.id, "store_warned", "system", ""); err != nil {
			return err
		}
		notify(ctx, r.db, w.owner, "Accept order #"+orderNo(w.id),
			fmt.Sprintf("Accept order #%s now. Orders not accepted within %d minutes are cancelled.", orderNo(w.id), cancelAt))
	}
	return nil
}

func (r *OrderControlRepository) logStep(ctx context.Context, orderID, kind, actor, note string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("log order step: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := logOrder(ctx, tx, orderID, kind, actor, note); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *OrderControlRepository) cancelUnaccepted(ctx context.Context, mins int) error {
	rows, err := r.db.Query(ctx, `SELECT id FROM orders WHERE status = 'pending' AND accepted_at IS NULL
  AND coalesce(order_date, created_on) <= localtimestamp - make_interval(mins => $1)
  AND ($2::text[] IS NULL OR id = ANY($2))`, mins, r.only)
	if err != nil {
		return fmt.Errorf("cancel unaccepted orders: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("cancel unaccepted orders: %w", err)
	}
	var errs []error
	for _, id := range ids {
		if err := r.autoCancel(ctx, id, mins); err != nil && !errors.Is(err, ErrOrderClosed) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// autoCancel cancels one unaccepted order by the rule: a full refund of
// anything paid online, charged to no partner.
func (r *OrderControlRepository) autoCancel(ctx context.Context, orderID string, mins int) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := lockOrder(ctx, tx, orderID)
	if err != nil {
		return err
	}
	var accepted bool
	if err := tx.QueryRow(ctx, `SELECT status <> 'pending' OR accepted_at IS NOT NULL FROM orders WHERE id = $1`, orderID).Scan(&accepted); err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	if accepted {
		return nil // the store accepted it meanwhile
	}
	var paid float64
	if err := tx.QueryRow(ctx, `SELECT `+paidOnlineSQL+` FROM orders o WHERE o.id = $1`, orderID).Scan(&paid); err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	paid = math.Round(paid*100) / 100
	kind := ""
	if paid > 0 {
		kind = "trdin"
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET status = 'cancelled', cancel_reason = 'store_not_accepted',
  cancelled_by = 'order_rules', cancelled_on = localtimestamp, refund_amount = $2, refund_paid_by = nullif($3, ''),
  last_updated_on = localtimestamp WHERE id = $1`, orderID, paid, kind); err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	if err := settleCancelledMoney(ctx, tx, orderID); err != nil {
		return err
	}
	if err := returnStock(ctx, tx, orderID); err != nil {
		return err
	}
	if paid > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO refunds (id, user_id, amount, reason, status, refund_date, created_on,
  last_updated_on, order_id, origin, method, paid_by, decided_on)
VALUES ($1, nullif($2, ''), $3, 'Cancelled: the store didn''t accept in time', 'approved', localtimestamp, localtimestamp,
  localtimestamp, $4, 'cancel', 'gateway', 'trdin', localtimestamp)`, GetIdToRecord("RFND"), o.user, paid, orderID); err != nil {
			return fmt.Errorf("record refund: %w", err)
		}
	}
	if err := logOrder(ctx, tx, orderID, "rule_cancelled", "system", fmt.Sprintf("%d", mins)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("cancel order: %w", err)
	}
	notify(ctx, r.db, o.user, "Order cancelled", "The store didn't accept order #"+o.no+" in time, so it was cancelled.")
	notify(ctx, r.db, o.storeOwner, "Order cancelled", fmt.Sprintf("Order #%s was cancelled: it wasn't accepted within %d minutes.", o.no, mins))
	return nil
}

func (r *OrderControlRepository) warnFleets(ctx context.Context, mins int) error {
	rows, err := r.db.Query(ctx, `UPDATE orders o SET fleet_warned_on = localtimestamp
FROM delivery_profiles dp JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id
WHERE dp.user_id = o.delivery_person_id AND o.status IN ('ready', 'picked_up', 'in_transit')
  AND (o.fleet_warned_on IS NULL OR o.fleet_warned_on < greatest(coalesce(dp.last_moved_on, 'epoch'), coalesce(o.rider_assigned_on, 'epoch')))
  AND greatest(coalesce(dp.last_moved_on, 'epoch'), coalesce(o.rider_assigned_on, o.status_changed_on, o.last_updated_on))
      <= localtimestamp - make_interval(mins => $1)
  AND ($2::text[] IS NULL OR o.id = ANY($2))
RETURNING o.id, v.user_id, dp.name`, mins, r.only)
	if err != nil {
		return fmt.Errorf("warn fleets: %w", err)
	}
	type warn struct{ id, owner, rider string }
	var list []warn
	for rows.Next() {
		var w warn
		if err := rows.Scan(&w.id, &w.owner, &w.rider); err != nil {
			rows.Close()
			return fmt.Errorf("warn fleets: %w", err)
		}
		list = append(list, w)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("warn fleets: %w", err)
	}
	for _, w := range list {
		if err := r.logStep(ctx, w.id, "fleet_warned", "system", w.rider); err != nil {
			return err
		}
		notify(ctx, r.db, w.owner, w.rider+" hasn't moved",
			fmt.Sprintf("%s is holding order #%s and hasn't moved for %d minutes.", w.rider, orderNo(w.id), mins))
	}
	return nil
}
