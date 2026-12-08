package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"dailzo/models"
	"dailzo/pkg/market"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultTripRate is what Trdin pays a fleet per delivered trip when Trdin
// hasn't set the fleet's own rate.
const DefaultTripRate = 12.0

// Payout statement statuses: to_pay, paid; owed (the partner owes Trdin,
// carried into next week, then carried); nothing (came to 0).
const (
	PayoutToPay   = "to_pay"
	PayoutPaid    = "paid"
	PayoutOwed    = "owed"
	PayoutCarried = "carried"
	PayoutNothing = "nothing"
)

// Why a payout step is refused.
var (
	ErrPayoutNotFound = errors.New("payout not found")
	ErrPayoutHeld     = errors.New("Trdin is holding this partner's payouts")
	ErrPayoutNotDue   = errors.New("this payout isn't waiting to be paid")
	ErrTripRate       = errors.New("a trip rate is more than 0 and at most 1000")
	ErrRiderPayout    = errors.New("choose cash or through Trdin, with what each trip pays your riders")
	ErrWeekNotOver    = errors.New("that week isn't over yet")
	ErrRiderNotFound  = errors.New("rider not found")
)

// PayoutRepository makes the weekly statements and records them paid.
type PayoutRepository struct {
	db      *pgxpool.Pool
	rewards *FleetRewardsRepository
}

func NewPayoutRepository(db *pgxpool.Pool) *PayoutRepository {
	return &PayoutRepository{db: db, rewards: NewFleetRewardsRepository(db)}
}

// PayoutStatement is one partner's week.
type PayoutStatement struct {
	ID             string    `json:"id"`
	WeekStart      time.Time `json:"week_start"`
	PartnerType    string    `json:"partner_type"`
	PartnerID      string    `json:"partner_id"`
	PartnerName    string    `json:"partner_name"`
	OwnerUserID    string    `json:"owner_user_id,omitempty"`
	Orders         int       `json:"orders"`
	Gross          float64   `json:"gross"`
	CommissionRate float64   `json:"commission_rate"`
	Commission     float64   `json:"commission"`
	Trips          int       `json:"trips"`
	TripRate       float64   `json:"trip_rate"`
	Tips           float64   `json:"tips"`
	Rewards        float64   `json:"rewards"`
	RiderShares    float64   `json:"rider_shares"`
	Refunds        float64   `json:"refunds"`
	CashHeld       float64   `json:"cash_held"`
	CashReturned   float64   `json:"cash_returned"`
	CarriedIn      float64   `json:"carried_in"`
	Net            float64   `json:"net"`
	Status         string    `json:"status"`
	// Held: Trdin's Hold payouts is live now, so it can't be paid.
	Held        bool           `json:"held"`
	Details     map[string]any `json:"details"`
	BankName    string         `json:"bank_name,omitempty"`
	IBAN        string         `json:"iban,omitempty"`
	AccountName string         `json:"account_name,omitempty"`
	PaidOn      *time.Time     `json:"paid_on,omitempty"`
	Reference   string         `json:"bank_reference,omitempty"`
	CreatedOn   time.Time      `json:"created_on"`
}

func r2(v float64) float64 { return math.Round(v*100) / 100 }

// wallMonday is the Monday of t's calendar date, as the database's wall
// clock times read (no zone), so it compares right with them.
func wallMonday(t time.Time) time.Time {
	return mondayOf(time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC))
}

// deliveredInWeek lists the orders delivered from $1 to before $2 (wall
// clock), with when they were delivered.
const deliveredInWeek = `
d AS (
  SELECT o.*, coalesce((SELECT max(e.timestamp) FROM delivery_trace_events e WHERE e.order_id = o.id AND e.status = 'delivered'),
                       o.status_changed_on, o.last_updated_on) AS delivered_at
  FROM orders o WHERE o.status = 'delivered'
), w AS (SELECT * FROM d WHERE delivered_at >= $1 AND delivered_at < $2)`

// bankOf reads the IBAN and account name a partner gave.
func bankOf(raw []byte) (iban, name, bank string) {
	var m map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return "", "", ""
	}
	pick := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	iban = strings.ToUpper(strings.ReplaceAll(pick("iban", "account_number", "bank_account_number"), " ", ""))
	name = pick("account_name", "account_holder_name", "holder_name")
	if t, ok := market.BankName(iban); ok {
		bank = t.En
	} else {
		bank = pick("bank_name")
	}
	return iban, name, bank
}

// MakeDueWeeks makes the statements of every finished week since the last
// one made (the first time, only last week). Run once a minute; it does
// nothing until Monday comes round.
func (r *PayoutRepository) MakeDueWeeks(ctx context.Context) error {
	var thisMonday time.Time
	if err := r.db.QueryRow(ctx, `SELECT date_trunc('week', localtimestamp)`).Scan(&thisMonday); err != nil {
		return fmt.Errorf("payout weeks: %w", err)
	}
	var last *time.Time
	if err := r.db.QueryRow(ctx, `SELECT max(week_start)::timestamp FROM payout_weeks`).Scan(&last); err != nil {
		return fmt.Errorf("payout weeks: %w", err)
	}
	w := thisMonday.AddDate(0, 0, -7)
	if last != nil {
		w = last.AddDate(0, 0, 7)
	}
	for ; w.Before(thisMonday); w = w.AddDate(0, 0, 7) {
		if err := r.MakeWeek(ctx, w); err != nil {
			return err
		}
	}
	return nil
}

// MakeWeek makes the statements for the week starting Monday weekStart, once.
func (r *PayoutRepository) MakeWeek(ctx context.Context, weekStart time.Time) error {
	weekStart = wallMonday(weekStart)
	var thisMonday time.Time
	if err := r.db.QueryRow(ctx, `SELECT date_trunc('week', localtimestamp)`).Scan(&thisMonday); err != nil {
		return fmt.Errorf("payout week: %w", err)
	}
	if !weekStart.Before(thisMonday) {
		return ErrWeekNotOver
	}
	// Save the fleets' finished reward weeks first: riders paid through
	// Trdin get them.
	fleets, err := r.db.Query(ctx, `SELECT user_id FROM delivery_vendor_profiles WHERE rider_payout = 'trdin' AND user_id IS NOT NULL`)
	if err != nil {
		return fmt.Errorf("payout week: %w", err)
	}
	owners, err := pgx.CollectRows(fleets, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("payout week: %w", err)
	}
	for _, o := range owners {
		if _, err := r.rewards.Get(ctx, o); err != nil && !errors.Is(err, ErrNoFleet) {
			return fmt.Errorf("payout week rewards: %w", err)
		}
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("payout week: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `INSERT INTO payout_weeks (week_start) VALUES ($1) ON CONFLICT DO NOTHING`, weekStart)
	if err != nil {
		return fmt.Errorf("payout week: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil // made already
	}
	end := weekStart.AddDate(0, 0, 7)
	stmts, err := storeStatements(ctx, tx, weekStart, end)
	if err != nil {
		return err
	}
	fleetStmts, err := fleetStatements(ctx, tx, weekStart, end)
	if err != nil {
		return err
	}
	stmts = append(stmts, fleetStmts...)
	for i := range stmts {
		if err := carryAndSave(ctx, tx, &stmts[i]); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("payout week: %w", err)
	}
	for _, s := range stmts {
		if s.Status == PayoutToPay {
			notify(ctx, r.db, s.OwnerUserID, "Weekly payout", fmt.Sprintf("Your payout for the week of %s is %.2f.",
				s.WeekStart.Format("2 Jan"), s.Net))
		}
	}
	return nil
}

// storeStatements: items sold (each store's own lines), less Trdin's
// commission and refunds charged to the store that week.
func storeStatements(ctx context.Context, tx pgx.Tx, from, to time.Time) ([]PayoutStatement, error) {
	rows, err := tx.Query(ctx, `WITH `+deliveredInWeek+`,
lines AS (
  SELECT w.id AS order_id,
         coalesce(nullif(trim(l->>'restaurant_id'), ''), nullif(trim(l->>'outlet_id'), ''), w.restaurant_id, w.outlet_id) AS store_id,
         coalesce((l->>'price')::numeric, 0) * coalesce((l->>'quantity')::numeric, 0) AS amount
  FROM w, jsonb_array_elements(CASE WHEN jsonb_typeof(w.items) = 'array' THEN w.items ELSE '[]'::jsonb END) l
), sold AS (SELECT store_id, count(DISTINCT order_id) AS n, sum(amount) AS gross FROM lines WHERE store_id IS NOT NULL GROUP BY store_id),
refunded AS (
  SELECT f.payer_id AS store_id, sum(f.amount) AS amount FROM refunds f
  WHERE f.paid_by IN ('restaurant', 'grocery') AND `+liveRefundSQL+` AND f.decided_on >= $1 AND f.decided_on < $2 GROUP BY f.payer_id
), stores AS (
  SELECT 'restaurant' AS kind, id, coalesce(name, '') AS name, created_by AS owner, commission_rate, bank_details FROM restaurants
  UNION ALL
  SELECT 'grocery', id, coalesce(store_name, ''), user_id, commission_rate, bank_details FROM grocery_profiles
)
SELECT s.kind, s.id, s.name, coalesce(s.owner, ''), coalesce(s.commission_rate, 15)::float8,
       coalesce(sold.n, 0)::int, coalesce(sold.gross, 0)::float8, coalesce(refunded.amount, 0)::float8, s.bank_details::text
FROM stores s LEFT JOIN sold ON sold.store_id = s.id LEFT JOIN refunded ON refunded.store_id = s.id
WHERE sold.store_id IS NOT NULL OR refunded.store_id IS NOT NULL`, from, to)
	if err != nil {
		return nil, fmt.Errorf("store payouts: %w", err)
	}
	defer rows.Close()
	var out []PayoutStatement
	for rows.Next() {
		s := PayoutStatement{WeekStart: from, Details: map[string]any{}}
		var bank *string
		if err := rows.Scan(&s.PartnerType, &s.PartnerID, &s.PartnerName, &s.OwnerUserID, &s.CommissionRate, &s.Orders,
			&s.Gross, &s.Refunds, &bank); err != nil {
			return nil, fmt.Errorf("store payouts: %w", err)
		}
		if bank != nil {
			s.IBAN, s.AccountName, s.BankName = bankOf([]byte(*bank))
		}
		s.Gross = r2(s.Gross)
		s.Commission = r2(s.Gross * s.CommissionRate / 100)
		s.Refunds = r2(s.Refunds)
		s.Net = r2(s.Gross - s.Commission - s.Refunds)
		out = append(out, s)
	}
	return out, rows.Err()
}

// fleetStatements: trips × the fleet's rate, tips, less refunds charged to
// the fleet and cash its riders still hold; cash held last week and handed
// in since comes back. A fleet paying riders through Trdin also gets a
// statement per rider, taken out of the fleet's.
func fleetStatements(ctx context.Context, tx pgx.Tx, from, to time.Time) ([]PayoutStatement, error) {
	type riderWeek struct {
		profileID, userID, name string
		trips                   int
		tips, rewards           float64
		bank                    *string
	}
	type fleetWeek struct {
		s         PayoutStatement
		mode      string
		riderRate float64
		riders    []riderWeek
	}
	rows, err := tx.Query(ctx, `WITH `+deliveredInWeek+`,
trips AS (
  SELECT dp.id AS rider_id, dp.vendor_id, count(*) AS n, sum(coalesce(w.tip, 0)) AS tips
  FROM w JOIN delivery_profiles dp ON dp.user_id = w.delivery_person_id GROUP BY dp.id, dp.vendor_id
)
SELECT v.id, coalesce(v.company_name, ''), coalesce(v.user_id, ''), coalesce(v.trip_rate, $3)::float8,
  coalesce(v.rider_payout, 'cash'), coalesce(v.rider_trip_rate, 0)::float8, v.bank_details::text,
  dp.id, dp.user_id, coalesce(dp.name, ''), coalesce(t.n, 0)::int, coalesce(t.tips, 0)::float8,
  coalesce((SELECT sum(rw.total) FROM fleet_reward_weeks rw WHERE rw.fleet_id = v.id AND rw.rider_user_id = dp.user_id
            AND rw.week_from = $1::date), 0)::float8,
  dp.bank_details::text
FROM delivery_vendor_profiles v
JOIN delivery_profiles dp ON dp.vendor_id = v.id
LEFT JOIN trips t ON t.rider_id = dp.id
ORDER BY v.id, dp.name`, from, to, DefaultTripRate)
	if err != nil {
		return nil, fmt.Errorf("fleet payouts: %w", err)
	}
	byFleet := map[string]*fleetWeek{}
	var order []string
	for rows.Next() {
		var fw fleetWeek
		var rw riderWeek
		var fleetBank *string
		if err := rows.Scan(&fw.s.PartnerID, &fw.s.PartnerName, &fw.s.OwnerUserID, &fw.s.TripRate, &fw.mode, &fw.riderRate,
			&fleetBank, &rw.profileID, &rw.userID, &rw.name, &rw.trips, &rw.tips, &rw.rewards, &rw.bank); err != nil {
			rows.Close()
			return nil, fmt.Errorf("fleet payouts: %w", err)
		}
		f, ok := byFleet[fw.s.PartnerID]
		if !ok {
			fw.s.PartnerType, fw.s.WeekStart, fw.s.Details = "fleet", from, map[string]any{}
			if fleetBank != nil {
				fw.s.IBAN, fw.s.AccountName, fw.s.BankName = bankOf([]byte(*fleetBank))
			}
			f = &fw
			byFleet[fw.s.PartnerID] = f
			order = append(order, fw.s.PartnerID)
		}
		f.riders = append(f.riders, rw)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("fleet payouts: %w", err)
	}

	var out []PayoutStatement
	for _, id := range order {
		f := byFleet[id]
		s := &f.s
		// Refunds charged to the fleet that week.
		if err := tx.QueryRow(ctx, `SELECT coalesce(sum(f.amount), 0)::float8 FROM refunds f
WHERE f.paid_by = 'fleet' AND f.payer_id = $1 AND `+liveRefundSQL+` AND f.decided_on >= $2 AND f.decided_on < $3`,
			id, from, to).Scan(&s.Refunds); err != nil {
			return nil, fmt.Errorf("fleet refunds: %w", err)
		}
		// Cash its riders collected and haven't handed in to Trdin yet.
		// Only orders delivered before the week ended: a statement made late
		// mustn't take cash from a later week.
		heldRows, err := tx.Query(ctx, `SELECT p.id, p.amount::float8 FROM payments p
JOIN orders o ON o.id = p.order_id JOIN delivery_profiles dp ON dp.user_id = o.delivery_person_id
WHERE dp.vendor_id = $1 AND coalesce(p.is_cod, false) AND p.status = 'cod_collected'
  AND EXISTS (SELECT 1 FROM delivery_trace_events e WHERE e.order_id = o.id AND e.status = 'delivered' AND e.timestamp < $2)`, id, to)
		if err != nil {
			return nil, fmt.Errorf("fleet cash held: %w", err)
		}
		held := []string{}
		heldAmount := map[string]float64{}
		var stillHeld float64
		for heldRows.Next() {
			var pid string
			var amt float64
			if err := heldRows.Scan(&pid, &amt); err != nil {
				heldRows.Close()
				return nil, fmt.Errorf("fleet cash held: %w", err)
			}
			held = append(held, pid)
			heldAmount[pid] = amt
			stillHeld += amt
		}
		heldRows.Close()
		// Cash held back on the fleet's last statement that has since been
		// handed in comes back.
		var lastHeld []byte
		err = tx.QueryRow(ctx, `SELECT details->'held_payments' FROM payout_statements
WHERE partner_type = 'fleet' AND partner_id = $1 AND week_start < $2 ORDER BY week_start DESC LIMIT 1`, id, from).Scan(&lastHeld)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("fleet cash returned: %w", err)
		}
		var before []string
		if len(lastHeld) > 0 {
			if err := json.Unmarshal(lastHeld, &before); err != nil {
				return nil, fmt.Errorf("fleet cash returned: %w", err)
			}
		}
		if len(before) > 0 {
			if err := tx.QueryRow(ctx, `SELECT coalesce(sum(amount), 0)::float8 FROM payments
WHERE id = ANY($1) AND status = 'cod_reconciled'`, before).Scan(&s.CashReturned); err != nil {
				return nil, fmt.Errorf("fleet cash returned: %w", err)
			}
		}
		// Only cash not already taken on that statement is taken now, so cash
		// held for several weeks is taken once and given back once.
		for _, pid := range before {
			delete(heldAmount, pid)
		}
		for _, amt := range heldAmount {
			s.CashHeld += amt
		}
		// Riders paid through Trdin: Trdin works out each rider's pay and
		// shows it to them and the fleet. It's paid in the fleet's one
		// payout, and the fleet pays its riders.
		riders := []map[string]any{}
		for _, rw := range f.riders {
			s.Trips += rw.trips
			s.Tips += rw.tips
			if f.mode != "trdin" {
				continue
			}
			share := r2(float64(rw.trips)*f.riderRate + rw.tips + rw.rewards)
			if share <= 0 {
				continue
			}
			s.RiderShares += share
			s.Rewards += rw.rewards
			riders = append(riders, map[string]any{"rider_id": rw.profileID, "name": rw.name, "trips": rw.trips,
				"tips": r2(rw.tips), "rewards": r2(rw.rewards), "share": share})
		}
		if s.Trips == 0 && s.Refunds == 0 && s.CashHeld == 0 && s.CashReturned == 0 {
			continue
		}
		s.Orders = s.Trips
		s.Tips, s.RiderShares, s.Rewards = r2(s.Tips), r2(s.RiderShares), r2(s.Rewards)
		s.CashHeld, s.CashReturned, s.Refunds = r2(s.CashHeld), r2(s.CashReturned), r2(s.Refunds)
		s.Gross = r2(float64(s.Trips) * s.TripRate)
		s.Net = r2(s.Gross + s.Tips - s.Refunds - s.CashHeld + s.CashReturned)
		s.Details["held_payments"] = held
		s.Details["cash_still_held"] = r2(stillHeld)
		s.Details["rider_payout"] = f.mode
		s.Details["riders"] = riders
		if f.mode == "trdin" {
			s.Details["rider_trip_rate"] = f.riderRate
		}
		out = append(out, *s)
	}
	return out, nil
}

// carryAndSave brings in what the partner still owed from an earlier week,
// sets the status and saves the statement.
func carryAndSave(ctx context.Context, tx pgx.Tx, s *PayoutStatement) error {
	var owedID string
	var owed float64
	err := tx.QueryRow(ctx, `SELECT id, net::float8 FROM payout_statements
WHERE partner_type = $1 AND partner_id = $2 AND status = 'owed' AND week_start < $3 ORDER BY week_start DESC LIMIT 1`,
		s.PartnerType, s.PartnerID, s.WeekStart).Scan(&owedID, &owed)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("carry payout: %w", err)
	}
	if owedID != "" {
		s.CarriedIn = owed
		s.Net = r2(s.Net + owed)
		if _, err := tx.Exec(ctx, `UPDATE payout_statements SET status = 'carried' WHERE id = $1`, owedID); err != nil {
			return fmt.Errorf("carry payout: %w", err)
		}
	}
	switch {
	case s.Net > 0.004:
		s.Status = PayoutToPay
	case s.Net < -0.004:
		s.Status = PayoutOwed
	default:
		s.Status, s.Net = PayoutNothing, 0
	}
	details, err := json.Marshal(s.Details)
	if err != nil {
		return fmt.Errorf("save payout: %w", err)
	}
	s.ID = GetIdToRecord("PAYO")
	if _, err := tx.Exec(ctx, `INSERT INTO payout_statements (id, week_start, partner_type, partner_id, partner_name, owner_user_id,
  orders, gross, commission_rate, commission, trips, trip_rate, tips, rewards, rider_shares, refunds, cash_held, cash_returned,
  carried_in, net, status, details, bank_name, iban, account_name)
VALUES ($1, $2, $3, $4, $5, nullif($6, ''), $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22,
  nullif($23, ''), nullif($24, ''), nullif($25, ''))`,
		s.ID, s.WeekStart, s.PartnerType, s.PartnerID, s.PartnerName, s.OwnerUserID, s.Orders, s.Gross, s.CommissionRate,
		s.Commission, s.Trips, s.TripRate, s.Tips, s.Rewards, s.RiderShares, s.Refunds, s.CashHeld, s.CashReturned,
		s.CarriedIn, s.Net, s.Status, details, s.BankName, s.IBAN, s.AccountName); err != nil {
		return fmt.Errorf("save payout: %w", err)
	}
	return nil
}

const statementSelect = `
SELECT s.id, s.week_start::timestamp, s.partner_type, s.partner_id, s.partner_name, coalesce(s.owner_user_id, ''), s.orders,
  s.gross::float8, s.commission_rate::float8, s.commission::float8, s.trips, s.trip_rate::float8, s.tips::float8,
  s.rewards::float8, s.rider_shares::float8, s.refunds::float8, s.cash_held::float8, s.cash_returned::float8,
  s.carried_in::float8, s.net::float8, s.status, s.details,
  coalesce(s.bank_name, ''), coalesce(s.iban, ''), coalesce(s.account_name, ''), s.paid_on, coalesce(s.bank_reference, ''),
  s.created_on,
  EXISTS (SELECT 1 FROM partner_actions a WHERE a.action = 'hold_payouts' AND ` + liveActionSQL + `
          AND a.partner_type = s.partner_type AND a.partner_id = s.partner_id)
FROM payout_statements s`

func scanStatements(rows pgx.Rows, fullIBAN bool) ([]PayoutStatement, error) {
	defer rows.Close()
	out := []PayoutStatement{}
	for rows.Next() {
		var s PayoutStatement
		var details []byte
		if err := rows.Scan(&s.ID, &s.WeekStart, &s.PartnerType, &s.PartnerID, &s.PartnerName, &s.OwnerUserID, &s.Orders,
			&s.Gross, &s.CommissionRate, &s.Commission, &s.Trips, &s.TripRate, &s.Tips, &s.Rewards, &s.RiderShares, &s.Refunds,
			&s.CashHeld, &s.CashReturned, &s.CarriedIn, &s.Net, &s.Status, &details, &s.BankName, &s.IBAN, &s.AccountName,
			&s.PaidOn, &s.Reference, &s.CreatedOn, &s.Held); err != nil {
			return nil, fmt.Errorf("scan payout: %w", err)
		}
		if err := json.Unmarshal(details, &s.Details); err != nil {
			return nil, fmt.Errorf("scan payout: %w", err)
		}
		delete(s.Details, "held_payments")
		if !fullIBAN && len(s.IBAN) > 4 {
			s.IBAN = s.IBAN[len(s.IBAN)-4:]
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// PayoutLists are admin's tabs.
var PayoutLists = map[string]string{
	"to_pay":  `s.status = 'to_pay'`,
	"paid":    `s.status = 'paid'`,
	"owed":    `s.status IN ('owed', 'carried')`,
	"nothing": `s.status = 'nothing'`,
}

// AdminWeek lists one week's statements for admin (the latest made when
// weekStart is zero), with bank details in full.
func (r *PayoutRepository) AdminWeek(ctx context.Context, weekStart time.Time, list string) (time.Time, []PayoutStatement, error) {
	if weekStart.IsZero() {
		var last *time.Time
		if err := r.db.QueryRow(ctx, `SELECT max(week_start)::timestamp FROM payout_weeks`).Scan(&last); err != nil {
			return weekStart, nil, fmt.Errorf("payouts: %w", err)
		}
		if last == nil {
			return weekStart, []PayoutStatement{}, nil
		}
		weekStart = *last
	}
	where, ok := PayoutLists[list]
	if !ok {
		where = "true"
	}
	weekStart = wallMonday(weekStart)
	rows, err := r.db.Query(ctx, statementSelect+` WHERE s.week_start = $1 AND `+where+` ORDER BY s.partner_type, s.partner_name`,
		weekStart)
	if err != nil {
		return weekStart, nil, fmt.Errorf("payouts: %w", err)
	}
	list2, err := scanStatements(rows, true)
	return weekStart, list2, err
}

// Mine lists the partner's own statements (store owner, fleet owner or
// rider), newest first.
func (r *PayoutRepository) Mine(ctx context.Context, userID string) ([]PayoutStatement, error) {
	rows, err := r.db.Query(ctx, statementSelect+` WHERE s.owner_user_id = $1 ORDER BY s.week_start DESC, s.partner_type LIMIT 60`, userID)
	if err != nil {
		return nil, fmt.Errorf("my payouts: %w", err)
	}
	return scanStatements(rows, false)
}

// One reads a statement: admin sees any, a partner only their own.
func (r *PayoutRepository) One(ctx context.Context, userID string, admin bool, id string) (PayoutStatement, []map[string]any, error) {
	rows, err := r.db.Query(ctx, statementSelect+` WHERE s.id = $1 AND ($2 OR s.owner_user_id = $3)`, id, admin, userID)
	if err != nil {
		return PayoutStatement{}, nil, fmt.Errorf("payout: %w", err)
	}
	list, err := scanStatements(rows, admin)
	if err != nil {
		return PayoutStatement{}, nil, err
	}
	if len(list) == 0 {
		return PayoutStatement{}, nil, ErrPayoutNotFound
	}
	s := list[0]
	orders, err := r.weekOrders(ctx, s)
	return s, orders, err
}

// weekOrders lists the delivered orders a statement counts.
func (r *PayoutRepository) weekOrders(ctx context.Context, s PayoutStatement) ([]map[string]any, error) {
	var cond string
	switch s.PartnerType {
	case "restaurant", "grocery":
		cond = `(w.restaurant_id = $3 OR w.outlet_id = $3 OR EXISTS (SELECT 1 FROM jsonb_array_elements(
  CASE WHEN jsonb_typeof(w.items) = 'array' THEN w.items ELSE '[]'::jsonb END) l
  WHERE trim(coalesce(l->>'restaurant_id', '')) = $3 OR trim(coalesce(l->>'outlet_id', '')) = $3))`
	case "fleet":
		cond = `EXISTS (SELECT 1 FROM delivery_profiles dp WHERE dp.user_id = w.delivery_person_id AND dp.vendor_id = $3)`
	default:
		cond = `EXISTS (SELECT 1 FROM delivery_profiles dp WHERE dp.user_id = w.delivery_person_id AND dp.id = $3)`
	}
	rows, err := r.db.Query(ctx, `WITH `+deliveredInWeek+`
SELECT w.id, right(w.id, 6) AS order_no, w.restaurant_name, w.total_amount::float8 AS total_amount,
  coalesce(w.tip, 0)::float8 AS tip, w.payment_method, w.delivered_at
FROM w WHERE `+cond+` ORDER BY w.delivered_at`, s.WeekStart, s.WeekStart.AddDate(0, 0, 7), s.PartnerID)
	if err != nil {
		return nil, fmt.Errorf("payout orders: %w", err)
	}
	return collectMaps(rows)
}

// MarkPaid records that admin paid a statement by bank, with the bank's
// reference. Refused while Trdin holds the partner's payouts.
func (r *PayoutRepository) MarkPaid(ctx context.Context, adminID, id, reference string) error {
	reference = strings.TrimSpace(reference)
	if n := utf8.RuneCountInString(reference); n < 3 || n > 60 {
		return ErrBankReference
	}
	rows, err := r.db.Query(ctx, statementSelect+` WHERE s.id = $1`, id)
	if err != nil {
		return fmt.Errorf("pay payout: %w", err)
	}
	list, err := scanStatements(rows, true)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return ErrPayoutNotFound
	}
	s := list[0]
	if s.Held {
		return ErrPayoutHeld
	}
	tag, err := r.db.Exec(ctx, `UPDATE payout_statements SET status = 'paid', paid_on = localtimestamp, paid_by = $2,
  bank_reference = $3 WHERE id = $1 AND status = 'to_pay'`, id, adminID, reference)
	if err != nil {
		return fmt.Errorf("pay payout: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrPayoutNotDue
	}
	notify(ctx, r.db, s.OwnerUserID, "Payout sent", fmt.Sprintf("Trdin sent your payout of %.2f for the week of %s. Reference %s.",
		s.Net, s.WeekStart.Format("2 Jan"), reference))
	return nil
}

// FleetPay is how a fleet is paid and pays its riders.
type FleetPay struct {
	FleetID       string  `json:"fleet_id"`
	TripRate      float64 `json:"trip_rate"`
	TripRateSet   bool    `json:"trip_rate_set"` // false: Trdin's default
	RiderPayout   string  `json:"rider_payout"`  // cash | trdin
	RiderTripRate float64 `json:"rider_trip_rate"`
	RequireShift  bool    `json:"require_shift"` // riders take orders only on a booked shift
}

func (r *PayoutRepository) fleetPay(ctx context.Context, where string, arg string) (FleetPay, error) {
	var p FleetPay
	var rate, riderRate *float64
	err := r.db.QueryRow(ctx, `SELECT id, trip_rate::float8, coalesce(rider_payout, 'cash'), rider_trip_rate::float8,
coalesce(require_shift, false)
FROM delivery_vendor_profiles WHERE `+where, arg).Scan(&p.FleetID, &rate, &p.RiderPayout, &riderRate, &p.RequireShift)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrFleetNotFound
	}
	if err != nil {
		return p, fmt.Errorf("fleet pay: %w", err)
	}
	p.TripRate, p.TripRateSet = DefaultTripRate, rate != nil
	if rate != nil {
		p.TripRate = *rate
	}
	if riderRate != nil {
		p.RiderTripRate = *riderRate
	}
	return p, nil
}

// FleetPayByID reads a fleet's pay settings (admin).
func (r *PayoutRepository) FleetPayByID(ctx context.Context, fleetID string) (FleetPay, error) {
	return r.fleetPay(ctx, `id = $1`, fleetID)
}

// FleetPayOf reads the fleet owner's pay settings.
func (r *PayoutRepository) FleetPayOf(ctx context.Context, ownerUserID string) (FleetPay, error) {
	return r.fleetPay(ctx, `user_id = $1`, ownerUserID)
}

// SetTripRate is Trdin setting what it pays a fleet per trip; nil goes back
// to the default. It counts from the next statement.
func (r *PayoutRepository) SetTripRate(ctx context.Context, fleetID string, rate *float64) (FleetPay, error) {
	if rate != nil && (*rate <= 0 || *rate > 1000 || math.IsNaN(*rate)) {
		return FleetPay{}, ErrTripRate
	}
	var v any
	if rate != nil {
		v = r2(*rate)
	}
	tag, err := r.db.Exec(ctx, `UPDATE delivery_vendor_profiles SET trip_rate = $2, last_updated_on = localtimestamp WHERE id = $1`, fleetID, v)
	if err != nil {
		return FleetPay{}, fmt.Errorf("set trip rate: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return FleetPay{}, ErrFleetNotFound
	}
	return r.FleetPayByID(ctx, fleetID)
}

// SetRiderPayout is the fleet choosing how its riders' pay is worked out:
// "cash" (the fleet decides and pays them itself) or "trdin" (Trdin works
// out each rider's trips × riderTripRate, tips and rewards and shows it to
// them). Either way Trdin pays the fleet in one payment and the fleet pays
// its riders. It counts from the next statement.
func (r *PayoutRepository) SetRiderPayout(ctx context.Context, ownerUserID, mode string, riderTripRate float64) (FleetPay, error) {
	switch mode {
	case "cash":
		riderTripRate = 0
	case "trdin":
		if riderTripRate <= 0 || riderTripRate > 1000 || math.IsNaN(riderTripRate) {
			return FleetPay{}, ErrRiderPayout
		}
	default:
		return FleetPay{}, ErrRiderPayout
	}
	var v any
	if mode == "trdin" {
		v = r2(riderTripRate)
	}
	tag, err := r.db.Exec(ctx, `UPDATE delivery_vendor_profiles SET rider_payout = $2, rider_trip_rate = $3,
  last_updated_on = localtimestamp WHERE user_id = $1`, ownerUserID, mode, v)
	if err != nil {
		return FleetPay{}, fmt.Errorf("set rider payout: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return FleetPay{}, ErrFleetNotFound
	}
	return r.FleetPayOf(ctx, ownerUserID)
}

// SetRequireShift is Trdin deciding whether a fleet's riders may take
// orders only during a shift they booked.
func (r *PayoutRepository) SetRequireShift(ctx context.Context, fleetID string, on bool) (FleetPay, error) {
	tag, err := r.db.Exec(ctx, `UPDATE delivery_vendor_profiles SET require_shift = $2, last_updated_on = localtimestamp WHERE id = $1`, fleetID, on)
	if err != nil {
		return FleetPay{}, fmt.Errorf("set require shift: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return FleetPay{}, ErrFleetNotFound
	}
	return r.FleetPayByID(ctx, fleetID)
}

// RiderPay is what a rider sees of how they're paid: their fleet, whether
// the fleet pays them through Trdin or itself, and the week so far.
type RiderPay struct {
	FleetID       string    `json:"fleet_id"`
	FleetName     string    `json:"fleet_name"`
	RiderPayout   string    `json:"rider_payout"` // cash | trdin; empty with no fleet
	RiderTripRate float64   `json:"rider_trip_rate"`
	WeekStart     time.Time `json:"week_start"`
	Trips         int       `json:"trips"`
	Tips          float64   `json:"tips"`
	Rewards       float64   `json:"rewards"`
	// Weeks are the rider's pay Trdin worked out on their fleet's weekly
	// statements (riders paid through Trdin), newest first.
	Weeks []RiderWeek `json:"weeks"`
}

// RiderWeek is one rider's pay on a fleet's statement. Trdin pays it to the
// fleet in its one payout; the fleet pays the rider.
type RiderWeek struct {
	WeekStart   time.Time  `json:"week_start"`
	FleetName   string     `json:"fleet_name"`
	Trips       int        `json:"trips"`
	TripRate    float64    `json:"trip_rate"`
	Tips        float64    `json:"tips"`
	Rewards     float64    `json:"rewards"`
	Share       float64    `json:"share"`
	FleetStatus string     `json:"fleet_status"` // the fleet's statement: to_pay, paid, owed, carried, nothing
	FleetHeld   bool       `json:"fleet_held"`
	FleetPaidOn *time.Time `json:"fleet_paid_on,omitempty"`
}

// ThisMonday is the Monday the week now running started, wall clock.
func (r *PayoutRepository) ThisMonday(ctx context.Context) (time.Time, error) {
	var m time.Time
	if err := r.db.QueryRow(ctx, `SELECT date_trunc('week', localtimestamp)`).Scan(&m); err != nil {
		return m, fmt.Errorf("this week: %w", err)
	}
	return m, nil
}

// RiderPayOf reads the rider's pay setup and their week starting weekStart.
func (r *PayoutRepository) RiderPayOf(ctx context.Context, riderUserID string, weekStart time.Time) (RiderPay, error) {
	p := RiderPay{WeekStart: wallMonday(weekStart), Weeks: []RiderWeek{}}
	var riderRate *float64
	var profileID string
	err := r.db.QueryRow(ctx, `SELECT dp.id, coalesce(v.id, ''), coalesce(v.company_name, ''),
  CASE WHEN v.id IS NULL THEN '' ELSE coalesce(v.rider_payout, 'cash') END, v.rider_trip_rate::float8
FROM delivery_profiles dp LEFT JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id
WHERE dp.user_id = $1`, riderUserID).Scan(&profileID, &p.FleetID, &p.FleetName, &p.RiderPayout, &riderRate)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrRiderNotFound
	}
	if err != nil {
		return p, fmt.Errorf("rider pay: %w", err)
	}
	if riderRate != nil && p.RiderPayout == "trdin" {
		p.RiderTripRate = *riderRate
	}
	if err := r.db.QueryRow(ctx, `WITH `+deliveredInWeek+`
SELECT count(*)::int, coalesce(sum(coalesce(tip, 0)), 0)::float8 FROM w WHERE delivery_person_id = $3`,
		p.WeekStart, p.WeekStart.AddDate(0, 0, 7), riderUserID).Scan(&p.Trips, &p.Tips); err != nil {
		return p, fmt.Errorf("rider pay: %w", err)
	}
	if p.FleetID != "" {
		if err := r.db.QueryRow(ctx, `SELECT coalesce(sum(total), 0)::float8 FROM fleet_reward_weeks
WHERE fleet_id = $1 AND rider_user_id = $2 AND week_from = $3::date`, p.FleetID, riderUserID, p.WeekStart).Scan(&p.Rewards); err != nil {
			return p, fmt.Errorf("rider pay: %w", err)
		}
	}
	p.Tips, p.Rewards = r2(p.Tips), r2(p.Rewards)
	rows, err := r.db.Query(ctx, `SELECT s.week_start::timestamp, s.partner_name, coalesce((x->>'trips')::int, 0),
  coalesce((s.details->>'rider_trip_rate')::float8, 0), coalesce((x->>'tips')::float8, 0),
  coalesce((x->>'rewards')::float8, 0), coalesce((x->>'share')::float8, 0), s.status,
  EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type = 'fleet' AND a.partner_id = s.partner_id
          AND a.action = 'hold_payouts' AND `+liveActionSQL+`),
  s.paid_on::timestamp
FROM payout_statements s CROSS JOIN LATERAL jsonb_array_elements(coalesce(s.details->'riders', '[]'::jsonb)) x
WHERE s.partner_type = 'fleet' AND x->>'rider_id' = $1
ORDER BY s.week_start DESC LIMIT 12`, profileID)
	if err != nil {
		return p, fmt.Errorf("rider weeks: %w", err)
	}
	weeks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RiderWeek, error) {
		var w RiderWeek
		err := row.Scan(&w.WeekStart, &w.FleetName, &w.Trips, &w.TripRate, &w.Tips, &w.Rewards, &w.Share,
			&w.FleetStatus, &w.FleetHeld, &w.FleetPaidOn)
		return w, err
	})
	if err != nil {
		return p, fmt.Errorf("rider weeks: %w", err)
	}
	p.Weeks = append(p.Weeks, weeks...)
	return p, nil
}

// RiderCash is the cash on delivery one rider has collected and not yet
// handed in to Trdin.
type RiderCash struct {
	RiderID string   `json:"rider_id"` // delivery profile id
	Name    string   `json:"name"`
	Orders  int      `json:"orders"`
	OrderNo []string `json:"order_numbers"`
	Amount  float64  `json:"amount"`
	Oldest  string   `json:"oldest"` // wall clock in the market, "2006-01-02T15:04:05"
}

// CashHeld lists, per rider of a fleet, the cash they still hold, most
// first.
func (r *PayoutRepository) CashHeld(ctx context.Context, fleetID string) ([]RiderCash, error) {
	var n int
	if err := r.db.QueryRow(ctx, `SELECT count(*) FROM delivery_vendor_profiles WHERE id = $1`, fleetID).Scan(&n); err != nil {
		return nil, fmt.Errorf("cash held: %w", err)
	}
	if n == 0 {
		return nil, ErrFleetNotFound
	}
	rows, err := r.db.Query(ctx, `SELECT dp.id, dp.name, count(*)::int,
array_agg(o.id ORDER BY p.cod_collected_at), sum(p.amount)::float8,
coalesce(to_char(min(p.cod_collected_at) AT TIME ZONE $2, 'YYYY-MM-DD"T"HH24:MI:SS'), '')
FROM payments p
JOIN orders o ON o.id = p.order_id JOIN delivery_profiles dp ON dp.user_id = o.delivery_person_id
WHERE dp.vendor_id = $1 AND coalesce(p.is_cod, false) AND p.status = 'cod_collected'
GROUP BY dp.id, dp.name ORDER BY sum(p.amount) DESC, dp.name`, fleetID, models.MarketLocation().String())
	if err != nil {
		return nil, fmt.Errorf("cash held: %w", err)
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RiderCash, error) {
		var c RiderCash
		var ids []string
		err := row.Scan(&c.RiderID, &c.Name, &c.Orders, &ids, &c.Amount, &c.Oldest)
		c.Amount = r2(c.Amount)
		for _, id := range ids {
			c.OrderNo = append(c.OrderNo, orderNo(id))
		}
		return c, err
	})
	if err != nil {
		return nil, fmt.Errorf("cash held: %w", err)
	}
	return list, nil
}

// CashHandedIn records that a rider handed Trdin all the cash they
// collected: each of their collected cash-on-delivery payments is marked
// reconciled. Returns how much.
func (r *PayoutRepository) CashHandedIn(ctx context.Context, riderProfileID string) (float64, error) {
	rows, err := r.db.Query(ctx, `SELECT p.id, p.amount::float8 FROM payments p
JOIN orders o ON o.id = p.order_id JOIN delivery_profiles dp ON dp.user_id = o.delivery_person_id
WHERE dp.id = $1 AND coalesce(p.is_cod, false) AND p.status = 'cod_collected'`, riderProfileID)
	if err != nil {
		return 0, fmt.Errorf("cash handed in: %w", err)
	}
	type held struct {
		id     string
		amount float64
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (held, error) {
		var h held
		return h, row.Scan(&h.id, &h.amount)
	})
	if err != nil {
		return 0, fmt.Errorf("cash handed in: %w", err)
	}
	payments := NewPaymentV2Repository(r.db)
	var total float64
	for _, h := range list {
		if _, err := payments.SetCODReconciled(ctx, h.id); err != nil {
			return r2(total), fmt.Errorf("cash handed in: %w", err)
		}
		total += h.amount
	}
	return r2(total), nil
}
