package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrCaseNotFound: no such complaint, or not one the caller may see.
var ErrCaseNotFound = errors.New("complaint not found")

// ErrCaseClosed: the complaint has moved on (refunded, sent to Trdin,
// resolved) and the action no longer applies.
var ErrCaseClosed = errors.New("complaint is no longer open for this")

// ErrBadRefund: the refund is negative or more than the order lines it
// covers.
var ErrBadRefund = errors.New("refund amount is not allowed")

// Complaint stages, as every app shows them.
const (
	StageOpen      = "open"       // the partner has it (2 hours to reply)
	StageWithTrdin = "with_trdin" // the partner asked Trdin; the support desk has it
	StageWithAdmin = "with_admin" // the desk sent it up to admin
	StageResolved  = "resolved"
)

// CaseLine is one item of the complained-about order that the viewer sold.
type CaseLine struct {
	Name     string  `json:"name"`
	Quantity int     `json:"quantity"`
	Price    float64 `json:"price"`
	Options  string  `json:"options"`
	ImageURL string  `json:"image_url"`
}

// CaseEvent is one step in a complaint's history.
type CaseEvent struct {
	At   time.Time `json:"at"`
	What string    `json:"what"`
	Kind string    `json:"kind"` // order | complaint | partner | desk | resolved
}

// ComplaintCase is a complaint with everything a partner, the support desk or
// admin needs to act on it.
type ComplaintCase struct {
	ID              string     `json:"id"`
	OrderID         string     `json:"order_id"`
	OrderNo         string     `json:"order_no"`
	Type            string     `json:"type"`
	Subject         string     `json:"subject"`
	Description     string     `json:"description"`
	Stage           string     `json:"stage"`
	CreatedAt       time.Time  `json:"created_at"`
	DueAt           *time.Time `json:"due_at,omitempty"`
	MinutesLeft     int        `json:"minutes_left"` // to the partner's reply deadline; negative when past
	RequestedRefund *float64   `json:"requested_refund,omitempty"`
	Photos          []string   `json:"photos"`
	CustomerName    string     `json:"customer_name"`
	PartnerName     string     `json:"partner_name"`
	PartnerReply    string     `json:"partner_reply"`
	EscalatedAt     *time.Time `json:"escalated_at,omitempty"`
	// EscalatedBy says why it came to Trdin: "partner" (they asked),
	// "overdue" (no reply in time), "supervisor", "fleet" (the rider's fleet
	// asked Trdin to step in), "customer" (no order, so no partner to ask
	// first), or "" when not known.
	EscalatedBy     string     `json:"escalated_by"`
	AgentID         string     `json:"agent_id"`
	AgentName       string     `json:"agent_name"`
	AgentSuggestion string     `json:"agent_suggestion"`
	SuggestedRefund *float64   `json:"suggested_refund,omitempty"`
	Culprit         string     `json:"culprit"`
	RefundAmount    float64    `json:"refund_amount"`
	RefundPaidBy    string     `json:"refund_paid_by"`
	Resolution      string     `json:"resolution"`
	ResolvedAt      *time.Time `json:"resolved_at,omitempty"`
	RiderName       string     `json:"rider_name"`
	PromisedAt      *time.Time `json:"promised_at,omitempty"`
	// DeskMinutesLeft is the support desk's 2 hours from when it was sent to
	// Trdin; negative when past.
	DeskMinutesLeft int         `json:"desk_minutes_left"`
	Taken           bool        `json:"taken"`
	DeliveredAt     *time.Time  `json:"delivered_at,omitempty"`
	Lines           []CaseLine  `json:"lines"`
	LinesTotal      float64     `json:"lines_total"`
	Timeline        []CaseEvent `json:"timeline"`
}

// ComplaintCaseRepository runs complaints from the partner's side through the
// support desk to admin.
type ComplaintCaseRepository struct {
	db *pgxpool.Pool
}

func NewComplaintCaseRepository(db *pgxpool.Pool) *ComplaintCaseRepository {
	return &ComplaintCaseRepository{db: db}
}

// caseSelect reads a complaint with its order, the delivery and the people
// involved. Times are wall-clock values like the rest of orders, and
// minutes_left is worked out against the database's own clock.
const caseSelect = `
SELECT c.id, coalesce(c.order_id,''), coalesce(c.complaint_type,'other'), coalesce(c.description,''),
       coalesce(c.status,'open'), c.needs_admin, c.created_on, c.partner_due_on,
       coalesce(floor(extract(epoch FROM (c.partner_due_on - localtimestamp)) / 60), 0)::int,
       c.requested_refund::float8, coalesce(c.photo_urls,'[]'::jsonb),
       coalesce(nullif(trim(coalesce(u.first_name,'') || ' ' || coalesce(u.last_name,'')),''), coalesce(o.customer_name,''), 'Customer'),
       coalesce(o.restaurant_name,''), coalesce(c.partner_reply,''), c.escalated_on, c.escalated_by,
       coalesce(c.assigned_agent_id,''),
       coalesce(nullif(trim(coalesce(ag.first_name,'') || ' ' || coalesce(ag.last_name,'')),''), ag.username, ''),
       c.assigned_on, coalesce(c.agent_suggestion,''), c.suggested_refund::float8,
       coalesce(c.culprit,''), coalesce(c.refund_amount,0)::float8, coalesce(c.refund_paid_by,''),
       coalesce(c.resolution_notes,''), c.resolved_on,
       coalesce(o.items,'[]'::jsonb), coalesce(o.restaurant_id,''), coalesce(o.outlet_id,''),
       o.created_on, o.accepted_at, dt.picked_up_at, coalesce(dt.delivered_at, o.actual_delivery_time),
       coalesce(dp.name,''), o.estimated_delivery_time,
       coalesce(floor(extract(epoch FROM (c.escalated_on + interval '2 hours' - localtimestamp)) / 60), 0)::int,
       coalesce(c.assigned_agent_id,'') <> '' AND c.status = 'escalated'
FROM complaints c
LEFT JOIN orders o ON o.id = c.order_id
LEFT JOIN users u ON u.id = c.user_id
LEFT JOIN users ag ON ag.id = c.assigned_agent_id
LEFT JOIN LATERAL (SELECT picked_up_at, delivered_at, delivery_person_id FROM delivery_tasks
                   WHERE order_id = o.id ORDER BY created_on DESC LIMIT 1) dt ON true
LEFT JOIN delivery_profiles dp ON dp.user_id = coalesce(dt.delivery_person_id, o.delivery_person_id)`

// partnerOwns limits complaints to orders that carry the partner's items,
// so either seller of a mixed order sees it.
const partnerOwns = `(o.restaurant_id = ANY($1) OR o.outlet_id = ANY($1) OR EXISTS (
  SELECT 1 FROM jsonb_array_elements(coalesce(o.items,'[]'::jsonb)) e
  WHERE e->>'restaurant_id' = ANY($1) OR e->>'outlet_id' = ANY($1)))`

func stageOf(status string, needsAdmin bool) string {
	switch status {
	case "resolved", "closed":
		return StageResolved
	case "escalated":
		if needsAdmin {
			return StageWithAdmin
		}
		return StageWithTrdin
	default:
		return StageOpen
	}
}

// scanCase reads one caseSelect row. owner limits the order lines to the
// ones those business ids sold (nil keeps all of them).
func scanCase(row pgx.Row, owner []string) (ComplaintCase, error) {
	var (
		c                      ComplaintCase
		status                 string
		needsAdmin             bool
		photos, items          []byte
		escalatedBy            *string
		assignedOn             *time.Time
		orderRest, orderOutlet string
		ordered, accepted      *time.Time
		pickedUp, delivered    *time.Time
	)
	err := row.Scan(&c.ID, &c.OrderID, &c.Type, &c.Description, &status, &needsAdmin, &c.CreatedAt, &c.DueAt,
		&c.MinutesLeft, &c.RequestedRefund, &photos, &c.CustomerName, &c.PartnerName, &c.PartnerReply,
		&c.EscalatedAt, &escalatedBy, &c.AgentID, &c.AgentName, &assignedOn, &c.AgentSuggestion, &c.SuggestedRefund,
		&c.Culprit, &c.RefundAmount, &c.RefundPaidBy, &c.Resolution, &c.ResolvedAt,
		&items, &orderRest, &orderOutlet, &ordered, &accepted, &pickedUp, &delivered, &c.RiderName, &c.PromisedAt, &c.DeskMinutesLeft, &c.Taken)
	if escalatedBy != nil {
		switch *escalatedBy {
		case "overdue", "supervisor", "fleet", "customer":
			c.EscalatedBy = *escalatedBy
		case "":
		default:
			c.EscalatedBy = "partner"
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrCaseNotFound
	}
	if err != nil {
		return c, fmt.Errorf("read complaint: %w", err)
	}
	c.Stage = stageOf(status, needsAdmin)
	c.DeliveredAt = delivered
	c.Subject = subjectFor(c.Type)
	c.OrderNo = orderNo(c.OrderID)
	c.Photos = []string{}
	_ = json.Unmarshal(photos, &c.Photos)

	// The lines this partner sold.
	var raw []map[string]any
	_ = json.Unmarshal(items, &raw)
	c.Lines = []CaseLine{}
	for _, it := range raw {
		rest, _ := it["restaurant_id"].(string)
		outlet, _ := it["outlet_id"].(string)
		if rest == "" && outlet == "" {
			rest, outlet = orderRest, orderOutlet
		}
		if owner != nil && !slices.Contains(owner, strings.TrimSpace(rest)) && !slices.Contains(owner, strings.TrimSpace(outlet)) {
			continue
		}
		l := CaseLine{}
		l.Name, _ = it["name"].(string)
		l.ImageURL, _ = it["image_url"].(string)
		if q, ok := it["quantity"].(float64); ok {
			l.Quantity = int(q)
		}
		l.Price, _ = it["price"].(float64)
		if opts, ok := it["options"].([]any); ok {
			labels := []string{}
			for _, o := range opts {
				if m, ok := o.(map[string]any); ok {
					if s, _ := m["label"].(string); s != "" {
						labels = append(labels, s)
					}
				}
			}
			l.Options = strings.Join(labels, ", ")
		}
		c.Lines = append(c.Lines, l)
		c.LinesTotal += l.Price * float64(l.Quantity)
	}
	c.LinesTotal = math.Round(c.LinesTotal*100) / 100

	add := func(at *time.Time, what, kind string) {
		if at != nil && !at.IsZero() {
			c.Timeline = append(c.Timeline, CaseEvent{At: *at, What: what, Kind: kind})
		}
	}
	c.Timeline = []CaseEvent{}
	add(ordered, "ordered", "order")
	add(accepted, "accepted", "order")
	add(pickedUp, "picked_up", "order")
	add(delivered, "delivered", "order")
	add(&c.CreatedAt, "complaint_raised", "complaint")
	switch c.EscalatedBy {
	case "partner":
		add(c.EscalatedAt, "asked_trdin", "partner")
	case "overdue":
		add(c.EscalatedAt, "overdue", "desk")
	default:
		add(c.EscalatedAt, "sent_to_trdin", "desk")
	}
	add(assignedOn, "agent_took_it", "desk")
	if c.Stage == StageResolved {
		add(c.ResolvedAt, "resolved", "resolved")
	}
	slices.SortStableFunc(c.Timeline, func(a, b CaseEvent) int { return a.At.Compare(b.At) })
	return c, nil
}

// orderNo is the short number every screen shows (#750006).
func orderNo(id string) string {
	id = strings.TrimSpace(id)
	if len(id) > 6 {
		return id[len(id)-6:]
	}
	return id
}

// stageFilter turns a stage into a WHERE clause on c.
func stageFilter(stage string) string {
	switch stage {
	case StageOpen:
		return ` AND c.status IN ('open','investigating')`
	case StageWithTrdin:
		return ` AND c.status = 'escalated'`
	case StageWithAdmin:
		return ` AND c.status = 'escalated' AND c.needs_admin`
	case StageResolved:
		return ` AND c.status IN ('resolved','closed')`
	}
	return ""
}

// ─── Partner (restaurant / grocery) ──────────────────────────────────────────

// PartnerCases lists the complaints on the partner's orders, newest first.
// stage is open, with_trdin (which includes those sent up to admin) or
// resolved; empty means all.
func (r *ComplaintCaseRepository) PartnerCases(ctx context.Context, scope VendorScope, stage string) ([]ComplaintCase, error) {
	out := []ComplaintCase{}
	if scope.IsEmpty() {
		return out, nil
	}
	rows, err := r.db.Query(ctx, caseSelect+` WHERE `+partnerOwns+stageFilter(stage)+` ORDER BY c.created_on DESC LIMIT 200`, scope.AllIDs())
	if err != nil {
		return nil, fmt.Errorf("partner complaints: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanCase(rows, scope.AllIDs())
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// PartnerCase is one complaint on the partner's orders.
func (r *ComplaintCaseRepository) PartnerCase(ctx context.Context, scope VendorScope, id string) (ComplaintCase, error) {
	if scope.IsEmpty() {
		return ComplaintCase{}, ErrCaseNotFound
	}
	return scanCase(r.db.QueryRow(ctx, caseSelect+` WHERE `+partnerOwns+` AND c.id = $2`, scope.AllIDs(), id), scope.AllIDs())
}

// partnerKind says whether the partner's business is a restaurant or a
// grocery store, and which of its ids sold on this order.
func (r *ComplaintCaseRepository) partnerPayer(ctx context.Context, tx pgx.Tx, scope VendorScope, orderID string) (kind, payer string, err error) {
	err = tx.QueryRow(ctx, `
SELECT CASE WHEN EXISTS (SELECT 1 FROM restaurants WHERE id = b.id) THEN 'restaurant' ELSE 'grocery' END, b.id
FROM orders o
CROSS JOIN LATERAL (
  SELECT o.restaurant_id AS id WHERE o.restaurant_id = ANY($1)
  UNION ALL
  SELECT e->>'restaurant_id' FROM jsonb_array_elements(coalesce(o.items,'[]'::jsonb)) e WHERE e->>'restaurant_id' = ANY($1)
) b
WHERE o.id = $2 LIMIT 1`, scope.BusinessIDs, orderID).Scan(&kind, &payer)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrCaseNotFound
	}
	return kind, payer, err
}

// PartnerRefund settles an open complaint by refunding the customer from the
// partner's next payout.
func (r *ComplaintCaseRepository) PartnerRefund(ctx context.Context, scope VendorScope, id, actor string, amount float64, reply string) error {
	c, err := r.PartnerCase(ctx, scope, id)
	if err != nil {
		return err
	}
	if c.Stage != StageOpen {
		return ErrCaseClosed
	}
	if amount <= 0 || amount > c.LinesTotal+0.001 {
		return fmt.Errorf("%w: up to %.2f", ErrBadRefund, c.LinesTotal)
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("refund complaint: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	kind, payer, err := r.partnerPayer(ctx, tx, scope, c.OrderID)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
UPDATE complaints SET status = 'resolved', refund_amount = $2, refund_paid_by = $3, refund_payer_id = $4,
       culprit = $3, partner_reply = nullif($5,''), resolution_notes = coalesce(nullif($5,''), 'Refunded by the partner'),
       resolved_on = localtimestamp, resolved_by = $6, last_updated_on = localtimestamp
WHERE id = $1 AND status IN ('open','investigating')`, id, amount, kind, payer, strings.TrimSpace(reply), actor)
	if err != nil {
		return fmt.Errorf("refund complaint: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrCaseClosed
	}
	if err := insertComplaintRefund(ctx, tx, id, c.OrderID, amount, actor, kind, payer); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// insertComplaintRefund records the money going back to the customer. All
// the refunds on one order, from complaints or refund requests, add up to
// at most what it cost: each complaint used to be checked on its own, so
// two complaints could give back twice the order.
func insertComplaintRefund(ctx context.Context, tx pgx.Tx, complaintID, orderID string, amount float64, actor, kind, payer string) error {
	if err := lockOrderForRefund(ctx, tx, orderID); err != nil {
		return fmt.Errorf("record refund: %w", err)
	}
	var total, given float64
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT total_amount FROM orders WHERE id = $1), 0)::float8,
  coalesce((SELECT sum(f.amount) FROM refunds f WHERE f.order_id = $1 AND `+liveRefundSQL+`), 0)::float8`,
		orderID).Scan(&total, &given); err != nil {
		return fmt.Errorf("record refund: %w", err)
	}
	if total > 0 && given+amount > total+0.001 {
		return fmt.Errorf("%w: %.2f was already refunded on this order, %.2f is left", ErrBadRefund, given,
			math.Max(total-given, 0))
	}
	_, err := tx.Exec(ctx, `
INSERT INTO refunds (id, user_id, amount, reason, status, refund_date, created_on, last_updated_on, created_by, order_id,
  origin, paid_by, payer_id, decided_by, decided_on)
SELECT $1, c.user_id, $2, 'Complaint ' || c.id, 'approved', localtimestamp, localtimestamp, localtimestamp,
       (SELECT id FROM users WHERE id = $4), $3, 'complaint', nullif($6, ''), nullif($7, ''), $4, localtimestamp
FROM complaints c WHERE c.id = $5`, GetIdToRecord("RFND"), amount, orderID, actor, complaintID, kind, payer)
	if err != nil {
		return fmt.Errorf("record refund: %w", err)
	}
	return nil
}

// PartnerAskTrdin hands an open complaint to the support desk, with the
// partner's side of the story.
func (r *ComplaintCaseRepository) PartnerAskTrdin(ctx context.Context, scope VendorScope, id, actor, reply string) error {
	c, err := r.PartnerCase(ctx, scope, id)
	if err != nil {
		return err
	}
	if c.Stage != StageOpen {
		return ErrCaseClosed
	}
	tag, err := r.db.Exec(ctx, `
UPDATE complaints SET status = 'escalated', escalated_on = localtimestamp, escalated_by = $2,
       partner_reply = coalesce(nullif($3,''), partner_reply), last_updated_on = localtimestamp
WHERE id = $1 AND status IN ('open','investigating')`, id, actor, strings.TrimSpace(reply))
	if err != nil {
		return fmt.Errorf("ask trdin: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrCaseClosed
	}
	return nil
}

// ─── Fleet ───────────────────────────────────────────────────────────────────

// fleetOwns limits complaints to orders the fleet's riders carried.
const fleetOwns = `EXISTS (SELECT 1 FROM delivery_profiles fdp JOIN delivery_vendor_profiles fdv ON fdp.vendor_id = fdv.id
  WHERE fdp.user_id = o.delivery_person_id AND fdv.user_id = $1)`

// FleetCases lists complaints on deliveries by the fleet's riders. The fleet
// sees every line of the order: what was late or cold isn't one seller's.
func (r *ComplaintCaseRepository) FleetCases(ctx context.Context, fleetUserID, stage string) ([]ComplaintCase, error) {
	rows, err := r.db.Query(ctx, caseSelect+` WHERE `+fleetOwns+stageFilter(stage)+` ORDER BY c.created_on DESC LIMIT 200`, fleetUserID)
	if err != nil {
		return nil, fmt.Errorf("fleet complaints: %w", err)
	}
	defer rows.Close()
	out := []ComplaintCase{}
	for rows.Next() {
		c, err := scanCase(rows, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// PartnerRefundsCharged is what refunds on complaints have taken off the
// partner's payouts.
func (r *ComplaintCaseRepository) PartnerRefundsCharged(ctx context.Context, scope VendorScope) (float64, error) {
	var total float64
	if scope.IsEmpty() {
		return 0, nil
	}
	err := r.db.QueryRow(ctx, `SELECT coalesce(sum(refund_amount),0)::float8 FROM complaints
WHERE refund_payer_id = ANY($1) AND refund_paid_by IN ('restaurant','grocery')`, scope.BusinessIDs).Scan(&total)
	if err != nil {
		return 0, fmt.Errorf("refunds charged: %w", err)
	}
	return total, nil
}
