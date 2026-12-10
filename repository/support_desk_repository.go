package repository

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

// Who works the support desk.
const (
	DeskAdmin      = "admin"
	DeskSupervisor = "support_supervisor"
	DeskAgent      = "support_agent"
)

var (
	// ErrNotStaff: the caller isn't on Trdin's team.
	ErrNotStaff = errors.New("not on the Trdin team")
	// ErrOverLimit: the refund is more than the caller may give.
	ErrOverLimit = errors.New("refund is over your limit")
	// ErrNotYours: another agent has this complaint.
	ErrNotYours = errors.New("another agent has this complaint")
	// ErrInvalidStaff: the new team member's details don't work.
	ErrInvalidStaff = errors.New("invalid team member")
)

// Culprits a complaint can be put down to.
var deskCulprits = []string{"restaurant", "grocery", "rider", "customer", "trdin", "nobody"}

// DeskSettings is how the desk shares work and its default limits.
type DeskSettings struct {
	AssignMode            string  `json:"assign_mode"` // auto | pick
	UnansweredMinutes     int     `json:"unanswered_minutes"`
	AgentRefundLimit      float64 `json:"agent_refund_limit"`
	SupervisorRefundLimit float64 `json:"supervisor_refund_limit"`
	MoveChatsOnBreak      bool    `json:"move_chats_on_break"`
	KeepComplaintsOnBreak bool    `json:"keep_complaints_on_break"`
}

// StaffMember is one person on the support team with today's numbers.
type StaffMember struct {
	UserID          string   `json:"user_id"`
	Name            string   `json:"name"`
	Email           string   `json:"email"`
	Phone           string   `json:"phone"`
	Role            string   `json:"role"` // agent | supervisor
	Languages       []string `json:"languages"`
	Handles         []string `json:"handles"`
	RefundLimit     float64  `json:"refund_limit"`
	Status          string   `json:"status"`
	IsActive        bool     `json:"is_active"`
	ChatsNow        int      `json:"chats_now"`
	ComplaintsNow   int      `json:"complaints_now"`
	ChatsToday      int      `json:"chats_today"`
	ComplaintsToday int      `json:"complaints_today"`
	RefundsToday    float64  `json:"refunds_today"`
	FirstReplySecs  *float64 `json:"first_reply_secs"`
}

// StaffInput is what admin types to add someone.
type StaffInput struct {
	Name        string   `json:"name"`
	Email       string   `json:"email"`
	Phone       string   `json:"phone"`
	Languages   []string `json:"languages"`
	Handles     []string `json:"handles"`
	RefundLimit float64  `json:"refund_limit"`
	Role        string   `json:"role"` // agent | supervisor | admin
}

// DeskOverview is the supervisor's (and admin's) view of the desk right now.
type DeskOverview struct {
	OpenComplaints   int             `json:"open_complaints"`
	Overdue          int             `json:"overdue"`
	AgentsOnline     int             `json:"agents_online"`
	AgentsOnBreak    int             `json:"agents_on_break"`
	Agents           int             `json:"agents"`
	ChatsWaiting     int             `json:"chats_waiting"`
	ChatsWithBot     int             `json:"chats_with_bot"`
	ChatsResolved    int             `json:"chats_resolved"`
	LongestWaitMins  *int            `json:"longest_wait_mins"`
	ClosedToday      int             `json:"closed_today"`
	RefundsToday     float64         `json:"refunds_today"`
	AvgCloseMins     *int            `json:"avg_close_mins"`
	SentToAdmin      int             `json:"sent_to_admin"`
	NeedsYou         []ComplaintCase `json:"needs_you"`
	ChatsSentToAdmin int             `json:"chats_sent_to_admin"`
}

// SupportDeskRepository runs Trdin's support team: its people and their
// status, the complaints they take and decide, and what goes up to admin.
type SupportDeskRepository struct {
	db *pgxpool.Pool
}

func NewSupportDeskRepository(db *pgxpool.Pool) *SupportDeskRepository {
	return &SupportDeskRepository{db: db}
}

// Settings reads how the desk works.
func (r *SupportDeskRepository) Settings(ctx context.Context) (DeskSettings, error) {
	var s DeskSettings
	err := r.db.QueryRow(ctx, `SELECT assign_mode, unanswered_minutes, agent_refund_limit::float8, supervisor_refund_limit::float8,
  move_chats_on_break, keep_complaints_on_break FROM support_settings WHERE id = 1`).Scan(
		&s.AssignMode, &s.UnansweredMinutes, &s.AgentRefundLimit, &s.SupervisorRefundLimit, &s.MoveChatsOnBreak, &s.KeepComplaintsOnBreak)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeskSettings{AssignMode: "auto", UnansweredMinutes: 3, AgentRefundLimit: 100, SupervisorRefundLimit: 500, MoveChatsOnBreak: true}, nil
	}
	if err != nil {
		return s, fmt.Errorf("desk settings: %w", err)
	}
	return s, nil
}

// SaveSettings changes how the desk works (admin).
func (r *SupportDeskRepository) SaveSettings(ctx context.Context, adminID string, s DeskSettings) error {
	if (s.AssignMode != "auto" && s.AssignMode != "pick") || s.UnansweredMinutes < 1 || s.UnansweredMinutes > 60 ||
		s.AgentRefundLimit < 0 || s.SupervisorRefundLimit < s.AgentRefundLimit {
		return fmt.Errorf("%w: settings", ErrInvalidStaff)
	}
	_, err := r.db.Exec(ctx, `INSERT INTO support_settings (id, assign_mode, unanswered_minutes, agent_refund_limit, supervisor_refund_limit,
  move_chats_on_break, keep_complaints_on_break, updated_on, updated_by) VALUES (1,$1,$2,$3,$4,$5,$6,localtimestamp,$7)
ON CONFLICT (id) DO UPDATE SET assign_mode=$1, unanswered_minutes=$2, agent_refund_limit=$3, supervisor_refund_limit=$4,
  move_chats_on_break=$5, keep_complaints_on_break=$6, updated_on=localtimestamp, updated_by=$7`,
		s.AssignMode, s.UnansweredMinutes, s.AgentRefundLimit, s.SupervisorRefundLimit, s.MoveChatsOnBreak, s.KeepComplaintsOnBreak, adminID)
	if err != nil {
		return fmt.Errorf("save desk settings: %w", err)
	}
	return nil
}

// Role says how the caller works the desk, and the most they may refund on
// one complaint (negative: no limit).
func (r *SupportDeskRepository) Role(ctx context.Context, userID string) (string, float64, error) {
	var userType string
	var limit *float64
	var active *bool
	err := r.db.QueryRow(ctx, `SELECT coalesce(u.user_type,''), s.refund_limit::float8, s.is_active
FROM users u LEFT JOIN support_staff s ON s.user_id = u.id WHERE u.id = $1`, userID).Scan(&userType, &limit, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, ErrNotStaff
	}
	if err != nil {
		return "", 0, fmt.Errorf("desk role: %w", err)
	}
	switch userType {
	case DeskAdmin:
		return DeskAdmin, -1, nil
	case DeskSupervisor, DeskAgent:
		if active != nil && !*active {
			return "", 0, ErrNotStaff
		}
		if userType == DeskSupervisor {
			st, err := r.Settings(ctx)
			if err != nil {
				return "", 0, err
			}
			l := st.SupervisorRefundLimit
			if limit != nil && *limit > l {
				l = *limit
			}
			return DeskSupervisor, l, nil
		}
		if limit == nil {
			st, err := r.Settings(ctx)
			if err != nil {
				return "", 0, err
			}
			return DeskAgent, st.AgentRefundLimit, nil
		}
		return DeskAgent, *limit, nil
	}
	return "", 0, ErrNotStaff
}

// randomPassword is never shown to anyone: new team members set their own
// with "Forgot password".
func randomPassword() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// AddStaff creates a team member's account. They set their password with
// "Forgot password" on the Trdin team sign-in.
func (r *SupportDeskRepository) AddStaff(ctx context.Context, adminID string, in StaffInput) (string, error) {
	in.Name, in.Email, in.Phone = strings.TrimSpace(in.Name), strings.ToLower(strings.TrimSpace(in.Email)), strings.TrimSpace(in.Phone)
	if in.Name == "" || len(in.Name) > 80 {
		return "", fmt.Errorf("%w: name", ErrInvalidStaff)
	}
	if _, err := mail.ParseAddress(in.Email); err != nil {
		return "", fmt.Errorf("%w: email", ErrInvalidStaff)
	}
	userType := map[string]string{"agent": DeskAgent, "supervisor": DeskSupervisor, "admin": DeskAdmin}[in.Role]
	if userType == "" {
		return "", fmt.Errorf("%w: role", ErrInvalidStaff)
	}
	if in.RefundLimit < 0 || in.RefundLimit > 100000 {
		return "", fmt.Errorf("%w: refund limit", ErrInvalidStaff)
	}
	langs := cleanList(in.Languages, []string{"en", "ar", "hi"})
	if len(langs) == 0 {
		langs = []string{"en"}
	}
	handles := cleanList(in.Handles, []string{"chats", "complaints", "partner_help"})
	if userType != DeskAdmin && len(handles) == 0 {
		return "", fmt.Errorf("%w: what they handle", ErrInvalidStaff)
	}
	var taken bool
	if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE lower(email) = $1)`, in.Email).Scan(&taken); err != nil {
		return "", fmt.Errorf("add staff: %w", err)
	}
	if taken {
		return "", ErrEmailTaken
	}
	pw, err := randomPassword()
	if err != nil {
		return "", fmt.Errorf("add staff: %w", err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), 12)
	if err != nil {
		return "", fmt.Errorf("add staff: %w", err)
	}
	first, last, _ := strings.Cut(in.Name, " ")
	id := GetIdToRecord("USR")
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("add staff: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO users (id, username, first_name, last_name, email, mobileno, password, user_type, created_on, last_updated_on, created_by)
VALUES ($1, $2, $3, nullif($4,''), $2, nullif($5,''), $6, $7, localtimestamp, localtimestamp, $8)`,
		id, in.Email, first, strings.TrimSpace(last), in.Phone, string(hash), userType, adminID); err != nil {
		return "", fmt.Errorf("add staff: %w", err)
	}
	if userType != DeskAdmin {
		role := "agent"
		if userType == DeskSupervisor {
			role = "supervisor"
		}
		if _, err := tx.Exec(ctx, `INSERT INTO support_staff (user_id, role, languages, handles, refund_limit, created_by)
VALUES ($1, $2, $3, $4, $5, $6)`, id, role, langs, handles, in.RefundLimit, adminID); err != nil {
			return "", fmt.Errorf("add staff: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("add staff: %w", err)
	}
	return id, nil
}

func cleanList(in, allowed []string) []string {
	out := []string{}
	for _, v := range in {
		v = strings.ToLower(strings.TrimSpace(v))
		if slices.Contains(allowed, v) && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// UpdateStaff changes a team member's limit, what they handle, or turns
// their account off.
func (r *SupportDeskRepository) UpdateStaff(ctx context.Context, userID string, limit *float64, handles []string, active *bool) error {
	if limit != nil && (*limit < 0 || *limit > 100000) {
		return fmt.Errorf("%w: refund limit", ErrInvalidStaff)
	}
	var h []string
	if handles != nil {
		h = cleanList(handles, []string{"chats", "complaints", "partner_help"})
		if len(h) == 0 {
			return fmt.Errorf("%w: what they handle", ErrInvalidStaff)
		}
	}
	tag, err := r.db.Exec(ctx, `UPDATE support_staff SET refund_limit = coalesce($2, refund_limit), handles = coalesce($3, handles),
  is_active = coalesce($4, is_active), status = CASE WHEN $4 = false THEN 'offline' ELSE status END WHERE user_id = $1`, userID, limit, h, active)
	if err != nil {
		return fmt.Errorf("update staff: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotStaff
	}
	return nil
}

const staffSelect = `
SELECT s.user_id, trim(concat_ws(' ', u.first_name, u.last_name)), coalesce(u.email,''), coalesce(u.mobileno,''), s.role,
  s.languages, s.handles, s.refund_limit::float8, s.status, s.is_active,
  (SELECT count(*) FROM support_conversations c WHERE c.assigned_agent_id = s.user_id AND c.status = 'with_agent')::int,
  (SELECT count(*) FROM complaints c WHERE c.assigned_agent_id = s.user_id AND c.status = 'escalated')::int,
  (SELECT count(*) FROM support_conversations c WHERE c.assigned_agent_id = s.user_id AND c.status = 'resolved'
     AND c.resolved_on >= date_trunc('day', now()))::int,
  (SELECT count(*) FROM complaints c WHERE c.resolved_by = s.user_id AND c.resolved_on >= date_trunc('day', localtimestamp))::int,
  (SELECT coalesce(sum(c.refund_amount),0)::float8 FROM complaints c WHERE c.resolved_by = s.user_id
     AND c.resolved_on >= date_trunc('day', localtimestamp)),
  (SELECT avg(extract(epoch FROM fm.first - c.handed_off_on))::float8 FROM support_conversations c
     CROSS JOIN LATERAL (SELECT min(m.created_on) AS first FROM support_messages m WHERE m.conversation_id = c.id AND m.sender = 'agent') fm
     WHERE c.assigned_agent_id = s.user_id AND c.handed_off_on >= date_trunc('day', now()) AND fm.first IS NOT NULL)
FROM support_staff s JOIN users u ON u.id = s.user_id`

func scanStaff(rows pgx.Rows) ([]StaffMember, error) {
	defer rows.Close()
	out := []StaffMember{}
	for rows.Next() {
		var m StaffMember
		if err := rows.Scan(&m.UserID, &m.Name, &m.Email, &m.Phone, &m.Role, &m.Languages, &m.Handles, &m.RefundLimit,
			&m.Status, &m.IsActive, &m.ChatsNow, &m.ComplaintsNow, &m.ChatsToday, &m.ComplaintsToday, &m.RefundsToday, &m.FirstReplySecs); err != nil {
			return nil, fmt.Errorf("support team: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Team lists the support team, online first.
func (r *SupportDeskRepository) Team(ctx context.Context) ([]StaffMember, error) {
	rows, err := r.db.Query(ctx, staffSelect+` ORDER BY s.is_active DESC, CASE s.status WHEN 'online' THEN 0 WHEN 'break' THEN 1 ELSE 2 END, u.first_name`)
	if err != nil {
		return nil, fmt.Errorf("support team: %w", err)
	}
	return scanStaff(rows)
}

// Me is the caller's own row.
func (r *SupportDeskRepository) Me(ctx context.Context, userID string) (StaffMember, error) {
	rows, err := r.db.Query(ctx, staffSelect+` WHERE s.user_id = $1`, userID)
	if err != nil {
		return StaffMember{}, fmt.Errorf("support me: %w", err)
	}
	list, err := scanStaff(rows)
	if err != nil {
		return StaffMember{}, err
	}
	if len(list) == 0 {
		return StaffMember{}, ErrNotStaff
	}
	return list[0], nil
}

// SetStatus puts the caller online, on a break or offline. Going away hands
// their chats (and, unless kept, complaints) back to the queue.
func (r *SupportDeskRepository) SetStatus(ctx context.Context, userID, status string) error {
	if status != "online" && status != "break" && status != "offline" {
		return fmt.Errorf("%w: status", ErrInvalidStaff)
	}
	st, err := r.Settings(ctx)
	if err != nil {
		return err
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("set status: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `UPDATE support_staff SET status = $2, status_on = localtimestamp WHERE user_id = $1 AND is_active`, userID, status)
	if err != nil {
		return fmt.Errorf("set status: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotStaff
	}
	if status != "online" {
		if st.MoveChatsOnBreak || status == "offline" {
			if _, err := tx.Exec(ctx, `UPDATE support_conversations SET status = 'waiting_agent', assigned_agent_id = NULL, last_updated_on = now()
WHERE assigned_agent_id = $1 AND status = 'with_agent'`, userID); err != nil {
				return fmt.Errorf("set status: %w", err)
			}
		}
		if !st.KeepComplaintsOnBreak || status == "offline" {
			if _, err := tx.Exec(ctx, `UPDATE complaints SET assigned_agent_id = NULL, assigned_on = NULL, last_updated_on = localtimestamp
WHERE assigned_agent_id = $1 AND status = 'escalated' AND NOT needs_admin`, userID); err != nil {
				return fmt.Errorf("set status: %w", err)
			}
		}
	}
	return tx.Commit(ctx)
}

// Desk complaint lists.
const (
	DeskWaiting     = "waiting"       // sent to Trdin, or past the partner's 2 hours; nobody has it
	DeskMine        = "mine"          // the caller has it
	DeskAllOpen     = "open"          // everything not settled
	DeskOverdue     = "overdue"       // past the partner's or the desk's 2 hours
	DeskWithPartner = "with_partner"  // still within the partner's 2 hours
	DeskSentToAdmin = "sent_to_admin" // waiting for admin
	DeskClosed      = "closed"
)

func deskFilter(list string) string {
	overdueOpen := `(c.status IN ('open','investigating') AND c.partner_due_on < localtimestamp)`
	switch list {
	case DeskWaiting:
		return ` WHERE ((c.status = 'escalated' AND NOT c.needs_admin) OR ` + overdueOpen + `) AND c.assigned_agent_id IS NULL`
	case DeskMine:
		return ` WHERE c.assigned_agent_id = $1 AND c.status = 'escalated' AND NOT c.needs_admin`
	case DeskOverdue:
		return ` WHERE ` + overdueOpen + ` OR (c.status = 'escalated' AND NOT c.needs_admin AND c.escalated_on + interval '2 hours' < localtimestamp)`
	case DeskWithPartner:
		return ` WHERE c.status IN ('open','investigating') AND (c.partner_due_on IS NULL OR c.partner_due_on >= localtimestamp)`
	case DeskSentToAdmin:
		return ` WHERE c.status = 'escalated' AND c.needs_admin`
	case DeskClosed:
		return ` WHERE c.status IN ('resolved','closed')`
	}
	return ` WHERE c.status NOT IN ('resolved','closed')`
}

// Cases lists complaints for the desk. userID matters only for "mine".
func (r *SupportDeskRepository) Cases(ctx context.Context, list, userID string) ([]ComplaintCase, error) {
	q := caseSelect + deskFilter(list)
	args := []any{}
	if list == DeskMine {
		args = append(args, userID)
	}
	order := ` ORDER BY coalesce(c.escalated_on, c.partner_due_on, c.created_on) LIMIT 300`
	if list == DeskClosed {
		order = ` ORDER BY c.resolved_on DESC NULLS LAST LIMIT 300`
	}
	rows, err := r.db.Query(ctx, q+order, args...)
	if err != nil {
		return nil, fmt.Errorf("desk complaints: %w", err)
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

// Case is one complaint, for the desk.
func (r *SupportDeskRepository) Case(ctx context.Context, id string) (ComplaintCase, error) {
	return scanCase(r.db.QueryRow(ctx, caseSelect+` WHERE c.id = $1`, id), nil)
}

// Take gives the caller a complaint nobody has. A complaint still with the
// partner but past their 2 hours is moved to Trdin as it's taken.
func (r *SupportDeskRepository) Take(ctx context.Context, userID, id string) error {
	tag, err := r.db.Exec(ctx, `UPDATE complaints SET assigned_agent_id = $2, assigned_on = localtimestamp,
  status = 'escalated', escalated_on = coalesce(escalated_on, localtimestamp), escalated_by = coalesce(escalated_by, 'overdue'),
  last_updated_on = localtimestamp
WHERE id = $1 AND (assigned_agent_id IS NULL OR assigned_agent_id = $2) AND NOT needs_admin
  AND (status = 'escalated' OR (status IN ('open','investigating') AND partner_due_on < localtimestamp))`, id, userID)
	if err != nil {
		return fmt.Errorf("take complaint: %w", err)
	}
	if tag.RowsAffected() == 0 {
		if _, err := r.Case(ctx, id); err != nil {
			return err
		}
		return ErrNotYours
	}
	return nil
}

// Reassign gives a complaint to another agent (supervisor or admin).
func (r *SupportDeskRepository) Reassign(ctx context.Context, id, toAgent string) error {
	var ok bool
	if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM support_staff WHERE user_id = $1 AND is_active)`, toAgent).Scan(&ok); err != nil {
		return fmt.Errorf("reassign: %w", err)
	}
	if !ok {
		return ErrNotStaff
	}
	tag, err := r.db.Exec(ctx, `UPDATE complaints SET assigned_agent_id = $2, assigned_on = localtimestamp,
  status = 'escalated', escalated_on = coalesce(escalated_on, localtimestamp), escalated_by = coalesce(escalated_by, 'supervisor'),
  last_updated_on = localtimestamp WHERE id = $1 AND status NOT IN ('resolved','closed')`, id, toAgent)
	if err != nil {
		return fmt.Errorf("reassign: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrCaseClosed
	}
	return nil
}

// Decision is how the desk settles a complaint.
type Decision struct {
	Culprit string  `json:"culprit"`
	Refund  float64 `json:"refund"`
	Note    string  `json:"note"`
}

// payerFor works out whose payout a refund comes from: the restaurant or
// store that sold the order, the rider's fleet, or Trdin.
func payerFor(ctx context.Context, tx pgx.Tx, orderID, culprit string) (kind, payer string, err error) {
	switch culprit {
	case "restaurant", "grocery":
		// A restaurant order names its restaurant in restaurant_id; a grocery
		// order leaves that empty and names the store in outlet_id.
		err = tx.QueryRow(ctx, `SELECT CASE WHEN EXISTS (SELECT 1 FROM restaurants WHERE id = o.restaurant_id) THEN 'restaurant'
    WHEN EXISTS (SELECT 1 FROM grocery_profiles WHERE id = o.outlet_id) THEN 'grocery' ELSE 'trdin' END,
  CASE WHEN EXISTS (SELECT 1 FROM restaurants WHERE id = o.restaurant_id) THEN o.restaurant_id
    WHEN EXISTS (SELECT 1 FROM grocery_profiles WHERE id = o.outlet_id) THEN o.outlet_id ELSE '' END
FROM orders o WHERE o.id = $1`, orderID).Scan(&kind, &payer)
		if errors.Is(err, pgx.ErrNoRows) || payer == "" {
			return "trdin", "", nil
		}
		return kind, payer, err
	case "rider":
		err = tx.QueryRow(ctx, `SELECT coalesce(dp.vendor_id,'') FROM orders o JOIN delivery_profiles dp ON dp.user_id = o.delivery_person_id
WHERE o.id = $1`, orderID).Scan(&payer)
		if errors.Is(err, pgx.ErrNoRows) || payer == "" {
			return "trdin", "", nil
		}
		return "fleet", payer, err
	}
	return "trdin", "", nil
}

// Decide settles a complaint: who was at fault and the refund. An agent must
// have taken it first; supervisors and admin can settle any. The refund must
// be within the caller's limit and what the customer paid.
func (r *SupportDeskRepository) Decide(ctx context.Context, userID, id string, d Decision) error {
	role, limit, err := r.Role(ctx, userID)
	if err != nil {
		return err
	}
	if !slices.Contains(deskCulprits, d.Culprit) {
		return fmt.Errorf("%w: who was at fault", ErrInvalidStaff)
	}
	if d.Refund < 0 {
		return ErrBadRefund
	}
	if limit >= 0 && d.Refund > limit+0.001 {
		return fmt.Errorf("%w (%.2f)", ErrOverLimit, limit)
	}
	c, err := r.Case(ctx, id)
	if err != nil {
		return err
	}
	if c.Stage == StageResolved {
		return ErrCaseClosed
	}
	if role == DeskAgent && c.AgentID != userID {
		return ErrNotYours
	}
	if c.Stage == StageWithAdmin && role != DeskAdmin {
		return ErrNotYours
	}
	var paid float64
	if c.OrderID == "" {
		// Complaints made without an order can be settled, but a refund
		// belongs to an order: the customer asks for it from that order.
		if d.Refund > 0 {
			return fmt.Errorf("%w: this complaint has no order to refund", ErrBadRefund)
		}
	} else if err := r.db.QueryRow(ctx, `SELECT coalesce(total_amount,0)::float8 FROM orders WHERE id = $1`, c.OrderID).Scan(&paid); err != nil {
		return fmt.Errorf("decide complaint: %w", err)
	}
	if paid > 0 && d.Refund > paid+0.001 {
		return fmt.Errorf("%w: more than the order", ErrBadRefund)
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("decide complaint: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	kind, payer := "", ""
	if d.Refund > 0 {
		if kind, payer, err = payerFor(ctx, tx, c.OrderID, d.Culprit); err != nil {
			return fmt.Errorf("decide complaint: %w", err)
		}
	}
	status := "resolved"
	if d.Refund == 0 && (d.Culprit == "customer" || d.Culprit == "nobody") {
		status = "closed"
	}
	tag, err := tx.Exec(ctx, `UPDATE complaints SET status = $2, culprit = $3, refund_amount = $4, refund_paid_by = nullif($5,''),
  refund_payer_id = nullif($6,''), resolution_notes = nullif($7,''), resolved_on = localtimestamp, resolved_by = $8,
  needs_admin = false, assigned_agent_id = coalesce(assigned_agent_id, $8), last_updated_on = localtimestamp
WHERE id = $1 AND status NOT IN ('resolved','closed')`, id, status, d.Culprit, d.Refund, kind, payer, strings.TrimSpace(d.Note), userID)
	if err != nil {
		return fmt.Errorf("decide complaint: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrCaseClosed
	}
	if d.Refund > 0 {
		if err := insertComplaintRefund(ctx, tx, id, c.OrderID, d.Refund, userID, kind, payer); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// SendToAdmin passes a complaint the caller can't settle up to admin, with
// their suggestion.
func (r *SupportDeskRepository) SendToAdmin(ctx context.Context, userID, id string, d Decision) error {
	if d.Culprit != "" && !slices.Contains(deskCulprits, d.Culprit) {
		return fmt.Errorf("%w: who was at fault", ErrInvalidStaff)
	}
	if d.Refund < 0 {
		return ErrBadRefund
	}
	tag, err := r.db.Exec(ctx, `UPDATE complaints SET needs_admin = true, status = 'escalated',
  escalated_on = coalesce(escalated_on, localtimestamp), escalated_by = coalesce(escalated_by, $2),
  assigned_agent_id = coalesce(assigned_agent_id, $2), assigned_on = coalesce(assigned_on, localtimestamp),
  culprit = coalesce(nullif($3,''), culprit), suggested_refund = $4, agent_suggestion = nullif($5,''), last_updated_on = localtimestamp
WHERE id = $1 AND status NOT IN ('resolved','closed') AND NOT needs_admin`, id, userID, d.Culprit, d.Refund, strings.TrimSpace(d.Note))
	if err != nil {
		return fmt.Errorf("send to admin: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrCaseClosed
	}
	return nil
}

// ChatToAdmin hands a chat to admin with a note, back in the waiting queue.
func (r *SupportDeskRepository) ChatToAdmin(ctx context.Context, userID, convID, note string) error {
	tag, err := r.db.Exec(ctx, `UPDATE support_conversations SET needs_admin = true, admin_note = nullif($3,''),
  status = 'waiting_agent', assigned_agent_id = NULL, last_updated_on = now()
WHERE id = $1 AND status IN ('waiting_agent','with_agent') AND (assigned_agent_id IS NULL OR assigned_agent_id = $2)`, convID, userID, strings.TrimSpace(note))
	if err != nil {
		return fmt.Errorf("chat to admin: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrConversationTaken
	}
	return nil
}

// Overview is the desk right now, for supervisors and admin.
func (r *SupportDeskRepository) Overview(ctx context.Context) (DeskOverview, error) {
	var o DeskOverview
	err := r.db.QueryRow(ctx, `SELECT
  (SELECT count(*) FROM complaints WHERE status NOT IN ('resolved','closed'))::int,
  (SELECT count(*) FROM complaints c WHERE (c.status IN ('open','investigating') AND c.partner_due_on < localtimestamp)
     OR (c.status = 'escalated' AND NOT c.needs_admin AND c.escalated_on + interval '2 hours' < localtimestamp))::int,
  (SELECT count(*) FROM support_staff WHERE is_active AND status = 'online')::int,
  (SELECT count(*) FROM support_staff WHERE is_active AND status = 'break')::int,
  (SELECT count(*) FROM support_staff WHERE is_active)::int,
  (SELECT count(*) FROM support_conversations WHERE status = 'waiting_agent')::int,
  (SELECT count(*) FROM support_conversations WHERE status = 'bot' AND EXISTS (SELECT 1 FROM support_messages m WHERE m.conversation_id = support_conversations.id))::int,
  (SELECT count(*) FROM support_conversations WHERE status = 'resolved')::int,
  (SELECT floor(extract(epoch FROM now() - min(handed_off_on)) / 60)::int FROM support_conversations WHERE status = 'waiting_agent'),
  (SELECT count(*) FROM complaints WHERE status IN ('resolved','closed') AND resolved_on >= date_trunc('day', localtimestamp))::int,
  (SELECT coalesce(sum(refund_amount),0)::float8 FROM complaints WHERE resolved_on >= date_trunc('day', localtimestamp)),
  (SELECT floor(avg(extract(epoch FROM resolved_on - created_on)) / 60)::int FROM complaints
     WHERE resolved_on >= date_trunc('day', localtimestamp)),
  (SELECT count(*) FROM complaints WHERE status = 'escalated' AND needs_admin)::int,
  (SELECT count(*) FROM support_conversations WHERE needs_admin AND status <> 'resolved')::int`).Scan(
		&o.OpenComplaints, &o.Overdue, &o.AgentsOnline, &o.AgentsOnBreak, &o.Agents, &o.ChatsWaiting, &o.ChatsWithBot, &o.ChatsResolved,
		&o.LongestWaitMins, &o.ClosedToday, &o.RefundsToday, &o.AvgCloseMins, &o.SentToAdmin, &o.ChatsSentToAdmin)
	if err != nil {
		return o, fmt.Errorf("desk overview: %w", err)
	}
	o.NeedsYou, err = r.Cases(ctx, DeskOverdue, "")
	return o, err
}
