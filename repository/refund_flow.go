package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"dailzo/pkg/market"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Refund statuses after a request: approved (the customer picks how), then
// credited, or sending → sent by bank; or rejected.
const (
	RefundRequested = "requested"
	RefundApproved  = "approved"
	RefundRejected  = "rejected"
	RefundCredited  = "credited"
	RefundSending   = "sending"
	RefundSent      = "sent"
)

// liveRefundSQL is true for a refund the customer is owed or was given.
const liveRefundSQL = `f.status IN ('approved', 'credited', 'sending', 'sent')`

// lockOrderForRefund holds the order's row until the refund is saved.
func lockOrderForRefund(ctx context.Context, tx pgx.Tx, orderID string) error {
	if orderID == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT 1 FROM orders WHERE id = $1 FOR UPDATE`, orderID); err != nil {
		return fmt.Errorf("lock order %s: %w", orderID, err)
	}
	return nil
}

// BankSendDays is how many working days Trdin takes to send a bank refund.
const BankSendDays = 3

// Why a refund step is refused.
var (
	ErrRefundNotFound  = errors.New("refund not found")
	ErrRefundDecided   = errors.New("this refund was already decided")
	ErrRefundNotChosen = errors.New("this refund isn't waiting for that step")
	ErrRefundTooMuch   = errors.New("the refunds on this order would be more than it cost")
	ErrRefundPayer     = errors.New("choose who pays: the store, the rider's fleet or Trdin")
	ErrRefundMethod    = errors.New("choose Trdin credit or bank transfer")
	ErrAccountName     = errors.New("enter the name on the bank account")
	ErrBankReference   = errors.New("enter the bank's reference for the transfer")
	ErrRefundGateway   = errors.New("this refund goes back to the card it was paid with")
	// ErrRefundAlreadyAsked: the order has a request support hasn't decided.
	ErrRefundAlreadyAsked = errors.New("you've already asked for a refund on this order; Trdin will reply soon")
)

// IBANError carries why an IBAN was refused, in each language.
type IBANError struct{ market.Problem }

func (e *IBANError) Error() string { return e.En }

// RefundDesk runs customer refunds: support decides requests, the customer
// picks credit or bank, admin sends bank transfers; and the credit ledger.
type RefundDesk struct{ db *pgxpool.Pool }

func NewRefundDesk(db *pgxpool.Pool) *RefundDesk { return &RefundDesk{db: db} }

// RefundCase is one refund as support, admin and the customer see it.
type RefundCase struct {
	ID            string     `json:"id"`
	OrderID       string     `json:"order_id"`
	OrderNo       string     `json:"order_no"`
	CustomerID    string     `json:"customer_id,omitempty"`
	Customer      string     `json:"customer,omitempty"`
	Store         string     `json:"store"`
	StoreKind     string     `json:"store_kind"` // restaurant | grocery
	OrderStatus   string     `json:"order_status"`
	PaymentMethod string     `json:"payment_method"`
	DeliveredOn   *time.Time `json:"delivered_on,omitempty"`
	Amount        float64    `json:"amount"`
	Reason        string     `json:"reason"`
	Status        string     `json:"status"`
	PaidBy        string     `json:"paid_by,omitempty"`
	DecidedOn     *time.Time `json:"decided_on,omitempty"`
	DecisionNote  string     `json:"decision_note,omitempty"`
	Method        string     `json:"method,omitempty"`
	AccountName   string     `json:"account_name,omitempty"`
	IBAN          string     `json:"iban,omitempty"` // in full for admin, else the last 4 shown
	BankName      string     `json:"bank_name,omitempty"`
	BankNameAr    string     `json:"bank_name_ar,omitempty"`
	SendBy        *time.Time `json:"send_by,omitempty"`
	SentOn        *time.Time `json:"sent_on,omitempty"`
	Reference     string     `json:"bank_reference,omitempty"`
	CreatedOn     time.Time  `json:"created_on"`
}

const refundCaseSelect = `
SELECT f.id, coalesce(f.order_id, ''), coalesce(f.user_id, ''),
  trim(concat_ws(' ', u.first_name, u.last_name)),
  coalesce(o.restaurant_name, ''), CASE WHEN o.restaurant_id IS NULL THEN 'grocery' ELSE 'restaurant' END,
  coalesce(o.status, ''), coalesce(o.payment_method, ''),
  (SELECT max(e.timestamp) FROM delivery_trace_events e WHERE e.order_id = o.id AND e.status = 'delivered'),
  f.amount::float8, coalesce(f.reason, ''), f.status, coalesce(f.paid_by, ''), f.decided_on,
  coalesce(f.decision_note, ''), coalesce(f.method, ''), coalesce(f.account_name, ''), coalesce(f.iban, ''),
  coalesce(f.bank_name, ''), f.send_by::timestamp, f.sent_on, coalesce(f.bank_reference, ''), f.created_on
FROM refunds f
LEFT JOIN orders o ON o.id = f.order_id
LEFT JOIN users u ON u.id = f.user_id`

func scanRefundCases(rows pgx.Rows, fullIBAN bool) ([]RefundCase, error) {
	defer rows.Close()
	out := []RefundCase{}
	for rows.Next() {
		var c RefundCase
		if err := rows.Scan(&c.ID, &c.OrderID, &c.CustomerID, &c.Customer, &c.Store, &c.StoreKind, &c.OrderStatus,
			&c.PaymentMethod, &c.DeliveredOn, &c.Amount, &c.Reason, &c.Status, &c.PaidBy, &c.DecidedOn, &c.DecisionNote,
			&c.Method, &c.AccountName, &c.IBAN, &c.BankName, &c.SendBy, &c.SentOn, &c.Reference, &c.CreatedOn); err != nil {
			return nil, fmt.Errorf("scan refund: %w", err)
		}
		c.OrderNo = orderNo(c.OrderID)
		if t, ok := market.BankName(c.IBAN); ok {
			c.BankNameAr = t.Ar
		}
		if !fullIBAN && len(c.IBAN) > 4 {
			c.IBAN = c.IBAN[len(c.IBAN)-4:]
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RefundLists are the desk's tabs.
var RefundLists = map[string]string{
	"to_decide": `f.status = 'requested'`,
	"to_send":   `f.status = 'sending'`,
	"done":      `f.status NOT IN ('requested', 'sending')`,
}

// Queue lists refunds for the desk: to_decide (oldest first), to_send (by
// send-by date), done (newest first, last 200). Admin sees bank details in
// full; others only the IBAN's last 4.
func (r *RefundDesk) Queue(ctx context.Context, list string, fullIBAN bool) ([]RefundCase, error) {
	where, ok := RefundLists[list]
	if !ok {
		where, list = RefundLists["to_decide"], "to_decide"
	}
	order := ` ORDER BY f.created_on`
	switch list {
	case "to_send":
		order = ` ORDER BY f.send_by, f.created_on`
	case "done":
		order = ` ORDER BY coalesce(f.sent_on, f.decided_on, f.created_on) DESC LIMIT 200`
	}
	rows, err := r.db.Query(ctx, refundCaseSelect+` WHERE `+where+order)
	if err != nil {
		return nil, fmt.Errorf("refund queue: %w", err)
	}
	return scanRefundCases(rows, fullIBAN)
}

// Counts are how many refunds each tab holds.
func (r *RefundDesk) Counts(ctx context.Context) (map[string]int, error) {
	out := map[string]int{}
	for list, where := range RefundLists {
		var n int
		if err := r.db.QueryRow(ctx, `SELECT count(*) FROM refunds f WHERE `+where).Scan(&n); err != nil {
			return nil, fmt.Errorf("refund counts: %w", err)
		}
		out[list] = n
	}
	return out, nil
}

// RefundDecision is support's answer to a request. Payer: store | fleet |
// trdin. Amount 0 approves what was asked.
type RefundDecision struct {
	Approve bool    `json:"approve"`
	Payer   string  `json:"payer"`
	Amount  float64 `json:"amount"`
	Note    string  `json:"note"`
}

// Decide approves (within the caller's limit, negative: no limit) or turns
// down a customer's refund request. An approved refund is charged to the
// payer's next payout and the customer is asked how to get it.
func (r *RefundDesk) Decide(ctx context.Context, staffID string, limit float64, id string, d RefundDecision) error {
	d.Note = strings.TrimSpace(d.Note)
	if utf8.RuneCountInString(d.Note) > 500 {
		return fmt.Errorf("%w: the note is too long", ErrInvalidStaff)
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("decide refund: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, orderID, user string
	var asked, total float64
	err = tx.QueryRow(ctx, `SELECT f.status, coalesce(f.order_id, ''), coalesce(f.user_id, ''), f.amount::float8,
  coalesce((SELECT total_amount FROM orders WHERE id = f.order_id), 0)::float8
FROM refunds f WHERE f.id = $1 FOR UPDATE`, id).Scan(&status, &orderID, &user, &asked, &total)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRefundNotFound
	}
	if err != nil {
		return fmt.Errorf("decide refund: %w", err)
	}
	if status != RefundRequested {
		return ErrRefundDecided
	}
	no := orderNo(orderID)
	if !d.Approve {
		if _, err := tx.Exec(ctx, `UPDATE refunds SET status = 'rejected', decided_by = $2, decided_on = localtimestamp,
  decision_note = nullif($3, ''), last_updated_on = localtimestamp WHERE id = $1`, id, staffID, d.Note); err != nil {
			return fmt.Errorf("decide refund: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("decide refund: %w", err)
		}
		body := "Trdin looked at your refund request for order #" + no + " and couldn't approve it."
		if d.Note != "" {
			body += " " + d.Note
		}
		notify(ctx, r.db, user, "Refund not approved", body)
		return nil
	}
	amount := asked
	if d.Amount > 0 {
		amount = d.Amount
	}
	amount = math.Round(amount*100) / 100
	if amount <= 0 {
		return ErrBadRefund
	}
	if limit >= 0 && amount > limit+0.001 {
		return fmt.Errorf("%w (%.2f)", ErrOverLimit, limit)
	}
	// Every refund on an order locks the order first, so two given at the
	// same moment (here and from a complaint) can't both fit in its total.
	if err := lockOrderForRefund(ctx, tx, orderID); err != nil {
		return fmt.Errorf("decide refund: %w", err)
	}
	var given float64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(f.amount), 0)::float8 FROM refunds f WHERE f.order_id = $1 AND f.id <> $2 AND `+
		liveRefundSQL, orderID, id).Scan(&given); err != nil {
		return fmt.Errorf("decide refund: %w", err)
	}
	if total > 0 && given+amount > total+0.001 {
		return fmt.Errorf("%w (%.2f left)", ErrRefundTooMuch, math.Max(total-given, 0))
	}
	var kind, payer string
	switch d.Payer {
	case "store":
		kind, payer, err = payerFor(ctx, tx, orderID, "restaurant")
	case "fleet":
		kind, payer, err = payerFor(ctx, tx, orderID, "rider")
		if err == nil && kind != "fleet" {
			return fmt.Errorf("%w: no rider's fleet is on this order", ErrRefundPayer)
		}
	case "trdin":
		kind = "trdin"
	default:
		return ErrRefundPayer
	}
	if err != nil {
		return fmt.Errorf("decide refund: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE refunds SET status = 'approved', amount = $2, paid_by = $3, payer_id = nullif($4, ''),
  decided_by = $5, decided_on = localtimestamp, decision_note = nullif($6, ''), origin = coalesce(origin, 'request'),
  last_updated_on = localtimestamp WHERE id = $1`, id, amount, kind, payer, staffID, d.Note); err != nil {
		return fmt.Errorf("decide refund: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("decide refund: %w", err)
	}
	notify(ctx, r.db, user, "Refund approved", fmt.Sprintf("Your refund of %.2f for order #%s is approved. Choose Trdin credit or a bank transfer.", amount, no))
	return nil
}

// RefundChoice is how the customer takes an approved refund.
type RefundChoice struct {
	Method      string `json:"method"` // credit | bank
	AccountName string `json:"account_name"`
	IBAN        string `json:"iban"`
}

// addWorkingDays counts days Sunday to Thursday (the Saudi working week).
func addWorkingDays(from time.Time, n int) time.Time {
	d := from
	for n > 0 {
		d = d.AddDate(0, 0, 1)
		if wd := d.Weekday(); wd != time.Friday && wd != time.Saturday {
			n--
		}
	}
	return d
}

// Choose records how the customer takes their approved refund; it can't be
// changed after. Credit is added at once; a bank transfer waits for admin
// to send it within BankSendDays working days.
func (r *RefundDesk) Choose(ctx context.Context, userID, id string, c RefundChoice) (RefundCase, error) {
	var name, iban, bank string
	switch c.Method {
	case "credit":
	case "bank":
		name = strings.Join(strings.Fields(c.AccountName), " ")
		if n := utf8.RuneCountInString(name); n < 3 || n > 100 {
			return RefundCase{}, ErrAccountName
		}
		v, problem := market.Check("sa_iban", c.IBAN)
		if problem != nil {
			return RefundCase{}, &IBANError{*problem}
		}
		iban = v
		if t, ok := market.BankName(iban); ok {
			bank = t.En
		}
	default:
		return RefundCase{}, ErrRefundMethod
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return RefundCase{}, fmt.Errorf("choose refund: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var status, owner, payment, orderID, method string
	var amount float64
	err = tx.QueryRow(ctx, `SELECT status, coalesce(user_id, ''), coalesce(payment_id, ''), coalesce(order_id, ''), amount::float8,
  coalesce(method, '') FROM refunds WHERE id = $1 FOR UPDATE`, id).Scan(&status, &owner, &payment, &orderID, &amount, &method)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && owner != userID) {
		return RefundCase{}, ErrRefundNotFound
	}
	if err != nil {
		return RefundCase{}, fmt.Errorf("choose refund: %w", err)
	}
	if payment != "" || method == "gateway" {
		return RefundCase{}, ErrRefundGateway
	}
	if status != RefundApproved {
		return RefundCase{}, ErrRefundNotChosen
	}
	if c.Method == "credit" {
		if _, err := tx.Exec(ctx, `UPDATE refunds SET status = 'credited', method = 'credit', method_chosen_on = localtimestamp,
  last_updated_on = localtimestamp WHERE id = $1`, id); err != nil {
			return RefundCase{}, fmt.Errorf("choose refund: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO customer_credit (id, user_id, amount, kind, refund_id, order_id)
VALUES ($1, $2, $3, 'refund', $4, nullif($5, ''))`, GetIdToRecord("CRED"), userID, amount, id, orderID); err != nil {
			return RefundCase{}, fmt.Errorf("add credit: %w", err)
		}
	} else {
		var today time.Time
		if err := tx.QueryRow(ctx, `SELECT localtimestamp`).Scan(&today); err != nil {
			return RefundCase{}, fmt.Errorf("choose refund: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE refunds SET status = 'sending', method = 'bank', method_chosen_on = localtimestamp,
  account_name = $2, iban = $3, bank_name = nullif($4, ''), send_by = $5::date, last_updated_on = localtimestamp WHERE id = $1`,
			id, name, iban, bank, addWorkingDays(today, BankSendDays).Format("2006-01-02")); err != nil {
			return RefundCase{}, fmt.Errorf("choose refund: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return RefundCase{}, fmt.Errorf("choose refund: %w", err)
	}
	list, err := r.customer(ctx, userID, id)
	if err != nil || len(list) == 0 {
		return RefundCase{}, err
	}
	return list[0], nil
}

// MarkSent records that admin sent a bank refund, with the bank's reference
// the customer then sees.
func (r *RefundDesk) MarkSent(ctx context.Context, adminID, id, reference string) error {
	reference = strings.TrimSpace(reference)
	if n := utf8.RuneCountInString(reference); n < 3 || n > 60 {
		return ErrBankReference
	}
	var user, orderID string
	var amount float64
	err := r.db.QueryRow(ctx, `UPDATE refunds SET status = 'sent', sent_on = localtimestamp, sent_by = $2, bank_reference = $3,
  last_updated_on = localtimestamp WHERE id = $1 AND status = 'sending'
RETURNING coalesce(user_id, ''), coalesce(order_id, ''), amount::float8`, id, adminID, reference).Scan(&user, &orderID, &amount)
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM refunds WHERE id = $1)`, id).Scan(&exists); err != nil {
			return fmt.Errorf("mark refund sent: %w", err)
		}
		if !exists {
			return ErrRefundNotFound
		}
		return ErrRefundNotChosen
	}
	if err != nil {
		return fmt.Errorf("mark refund sent: %w", err)
	}
	notify(ctx, r.db, user, "Refund sent", fmt.Sprintf("Trdin sent your refund of %.2f for order #%s to your bank. Reference %s.",
		amount, orderNo(orderID), reference))
	return nil
}

func (r *RefundDesk) customer(ctx context.Context, userID, id string) ([]RefundCase, error) {
	q := refundCaseSelect + ` WHERE f.user_id = $1`
	args := []any{userID}
	if id != "" {
		q += ` AND f.id = $2`
		args = append(args, id)
	}
	rows, err := r.db.Query(ctx, q+` ORDER BY f.created_on DESC LIMIT 100`, args...)
	if err != nil {
		return nil, fmt.Errorf("my refunds: %w", err)
	}
	list, err := scanRefundCases(rows, false)
	for i := range list {
		list[i].CustomerID, list[i].Customer = "", ""
	}
	return list, err
}

// Mine lists the customer's refunds, newest first.
func (r *RefundDesk) Mine(ctx context.Context, userID string) ([]RefundCase, error) {
	return r.customer(ctx, userID, "")
}

// CreditEntry is one line of a customer's Trdin credit.
type CreditEntry struct {
	Amount    float64   `json:"amount"`
	Kind      string    `json:"kind"` // refund | order | order_return
	OrderID   string    `json:"order_id,omitempty"`
	OrderNo   string    `json:"order_no,omitempty"`
	CreatedOn time.Time `json:"created_on"`
}

// Credit is the customer's Trdin credit: what's left and its last 50 lines.
type Credit struct {
	Balance float64       `json:"balance"`
	Entries []CreditEntry `json:"entries"`
}

func creditBalance(ctx context.Context, q queryRowDB, userID string) (float64, error) {
	var b float64
	if err := q.QueryRow(ctx, `SELECT coalesce(sum(amount), 0)::float8 FROM customer_credit WHERE user_id = $1`, userID).Scan(&b); err != nil {
		return 0, fmt.Errorf("credit balance: %w", err)
	}
	return math.Round(b*100) / 100, nil
}

// Credit reads the customer's Trdin credit.
func (r *RefundDesk) Credit(ctx context.Context, userID string) (Credit, error) {
	c := Credit{Entries: []CreditEntry{}}
	var err error
	if c.Balance, err = creditBalance(ctx, r.db, userID); err != nil {
		return c, err
	}
	rows, err := r.db.Query(ctx, `SELECT amount::float8, kind, coalesce(order_id, ''), created_on FROM customer_credit
WHERE user_id = $1 ORDER BY created_on DESC, id DESC LIMIT 50`, userID)
	if err != nil {
		return c, fmt.Errorf("credit: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var e CreditEntry
		if err := rows.Scan(&e.Amount, &e.Kind, &e.OrderID, &e.CreatedOn); err != nil {
			return c, fmt.Errorf("credit: %w", err)
		}
		if e.OrderID != "" {
			e.OrderNo = orderNo(e.OrderID)
		}
		c.Entries = append(c.Entries, e)
	}
	return c, rows.Err()
}

// useCredit takes up to the order's total from the customer's credit, for a
// new order. It locks the customer's credit rows so two checkouts can't spend
// the same credit. Returns what was used.
func useCredit(ctx context.Context, tx pgx.Tx, userID, orderID string, total float64) (float64, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, userID); err != nil {
		return 0, fmt.Errorf("use credit: %w", err)
	}
	balance, err := creditBalance(ctx, tx, userID)
	if err != nil {
		return 0, err
	}
	used := math.Round(math.Min(balance, total)*100) / 100
	if used <= 0 {
		return 0, nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO customer_credit (id, user_id, amount, kind, order_id) VALUES ($1, $2, $3, 'order', $4)`,
		GetIdToRecord("CRED"), userID, -used, orderID); err != nil {
		return 0, fmt.Errorf("use credit: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE orders SET credit_used = $2 WHERE id = $1`, orderID, used); err != nil {
		return 0, fmt.Errorf("use credit: %w", err)
	}
	return used, nil
}

// settleCredit fits the credit an order used to its new total (0 when it is
// cancelled): any credit beyond it goes back to the customer, and the cash
// still due on delivery is the rest. It returns the cash due.
func settleCredit(ctx context.Context, tx pgx.Tx, orderID string, total float64) (float64, error) {
	var user string
	var used float64
	if err := tx.QueryRow(ctx, `SELECT coalesce(user_id, ''), coalesce(credit_used, 0)::float8 FROM orders WHERE id = $1`,
		orderID).Scan(&user, &used); err != nil {
		return 0, fmt.Errorf("settle credit: %w", err)
	}
	keep := math.Round(math.Min(used, math.Max(total, 0))*100) / 100
	if back := math.Round((used-keep)*100) / 100; back > 0 {
		if _, err := tx.Exec(ctx, `INSERT INTO customer_credit (id, user_id, amount, kind, order_id) VALUES ($1, $2, $3, 'order_return', $4)`,
			GetIdToRecord("CRED"), user, back, orderID); err != nil {
			return 0, fmt.Errorf("give credit back: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE orders SET credit_used = $2 WHERE id = $1`, orderID, keep); err != nil {
			return 0, fmt.Errorf("give credit back: %w", err)
		}
	}
	return math.Round(math.Max(total-keep, 0)*100) / 100, nil
}
