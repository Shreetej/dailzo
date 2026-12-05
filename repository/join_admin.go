package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"dailzo/pkg/market"

	"github.com/jackc/pgx/v5"
)

// What Trdin sees of a sign-up, and asking the partner to fix one part.

var (
	ErrApprovalNotFound = errors.New("approval not found or already decided")
	ErrFixNote          = errors.New("say what needs fixing, in 5 to 500 characters")
)

// approvalOwner resolves a pending (or needs-fix) approval to the partner
// account behind it and their kind.
func approvalOwner(ctx context.Context, q rowQuerier, approvalID string, statuses []string) (userID, role, status string, err error) {
	err = q.QueryRow(ctx, `SELECT a.status,
		  CASE a.entity_type WHEN 'delivery_vendor' THEN 'delivery_vendor' ELSE a.entity_type END,
		  coalesce((SELECT created_by FROM restaurants WHERE id = a.entity_id AND a.entity_type = 'restaurant'),
		           (SELECT user_id FROM grocery_profiles WHERE id = a.entity_id AND a.entity_type = 'grocery'),
		           (SELECT user_id FROM delivery_vendor_profiles WHERE id = a.entity_id AND a.entity_type = 'delivery_vendor'), '')
		FROM approvals a WHERE a.id = $1 AND a.status = ANY($2) AND `+approvalLive, approvalID, statuses).
		Scan(&status, &role, &userID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && userID == "") {
		return "", "", "", ErrApprovalNotFound
	}
	if err != nil {
		return "", "", "", fmt.Errorf("approval owner: %w", err)
	}
	return userID, role, status, nil
}

// joinStepTitles name each step as the partner app does, for emails.
var joinStepTitles = map[string]market.Text{
	"about":     {En: "About you", Ar: "عنك"},
	"company":   {En: "Your company", Ar: "شركتك"},
	"location":  {En: "Location and opening hours", Ar: "الموقع وساعات العمل"},
	"documents": {En: "Documents and bank", Ar: "المستندات والحساب البنكي"},
	"vehicle":   {En: "Vehicle and documents", Ar: "المركبة والمستندات"},
	"bank":      {En: "Bank account", Ar: "الحساب البنكي"},
}

// JoinStepTitle is a step's name for this kind of partner.
func JoinStepTitle(role, step string) market.Text {
	if step == "business" {
		if role == "restaurant" {
			return market.Text{En: "Your restaurant", Ar: "مطعمك"}
		}
		return market.Text{En: "Your store", Ar: "متجرك"}
	}
	if t, ok := joinStepTitles[step]; ok {
		return t
	}
	return market.Text{En: step, Ar: step}
}

// FixAsked is who to tell about a change Trdin asked for.
type FixAsked struct {
	Email, Role, Step, Note string
}

// AskFix sends a pending sign-up back to the partner with what to change.
// Only that step reopens; everything else they sent is kept.
func (r *JoinRepository) AskFix(ctx context.Context, approvalID, step, note, reviewerID string) (*FixAsked, error) {
	note = strings.TrimSpace(note)
	if n := len([]rune(note)); n < 5 || n > 500 {
		return nil, ErrFixNote
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("ask fix: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	userID, role, _, err := approvalOwner(ctx, tx, approvalID, []string{"pending"})
	if err != nil {
		return nil, err
	}
	if !slices.Contains(JoinSteps[role], step) {
		return nil, ErrJoinStep
	}
	out := &FixAsked{Role: role, Step: step, Note: note}
	if err := tx.QueryRow(ctx, `SELECT coalesce(email, '') FROM users WHERE id = $1`, userID).Scan(&out.Email); err != nil {
		return nil, fmt.Errorf("ask fix: %w", err)
	}
	now := r.now()
	if _, err := tx.Exec(ctx, `UPDATE approvals SET status = 'needs_fix', fix_step = $2, notes = $3,
		reviewed_at = $4, reviewed_by = $5, last_updated_on = $4 WHERE id = $1`,
		approvalID, step, note, now, reviewerID); err != nil {
		return nil, fmt.Errorf("ask fix: %w", err)
	}
	tag, err := tx.Exec(ctx, `UPDATE vendor_registrations SET status = 'needs_fix', fix_step = $2, fix_note = $3,
		fix_on = $4, last_updated_on = $4 WHERE user_id = $1`, userID, step, note, now)
	if err != nil {
		return nil, fmt.Errorf("ask fix: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrApprovalNotFound
	}
	// The step must be done again before the sign-up can be sent.
	if _, err := tx.Exec(ctx, `UPDATE join_drafts SET steps_done = array_remove(steps_done, $2) WHERE user_id = $1`,
		userID, step); err != nil {
		return nil, fmt.Errorf("ask fix: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("ask fix: %w", err)
	}
	return out, nil
}

// JoinApplication is a sign-up as Trdin reviews it.
type JoinApplication struct {
	ApprovalID string         `json:"approval_id"`
	Status     string         `json:"status"`
	Role       string         `json:"role"`
	Country    string         `json:"country"`
	Email      string         `json:"email"`
	SentOn     string         `json:"sent_on"`
	Data       map[string]any `json:"data"`
	// Files are the document keys, by document code, for the caller to turn
	// into short-lived links.
	Files map[string]string `json:"-"`
}

// Application returns what the partner sent for an approval.
func (r *JoinRepository) Application(ctx context.Context, approvalID string) (*JoinApplication, error) {
	userID, role, status, err := approvalOwner(ctx, r.db, approvalID, []string{"pending", "needs_fix"})
	if err != nil {
		return nil, err
	}
	var raw []byte
	var country *string
	var sent time.Time
	var email string
	err = r.db.QueryRow(ctx, `SELECT v.payload, v.country, v.last_updated_on, coalesce(u.email, '')
		FROM vendor_registrations v JOIN users u ON u.id = v.user_id WHERE v.user_id = $1`, userID).
		Scan(&raw, &country, &sent, &email)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrApprovalNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("application: %w", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("application: %w", err)
	}
	app := &JoinApplication{ApprovalID: approvalID, Status: status, Role: role, Email: email,
		SentOn: sent.Format(wallLayout), Data: map[string]any{}, Files: map[string]string{}}
	if country != nil {
		app.Country = *country
	}
	// Sign-ups sent before the steps keep only the old form's fields.
	if a, ok := payload["application"].(map[string]any); ok {
		app.Data = a
	} else {
		app.Data = payload
	}
	if docs, ok := app.Data["docs"].(map[string]any); ok {
		for code, d := range docs {
			if m, ok := d.(map[string]any); ok {
				if f, _ := m["file"].(string); strings.HasPrefix(f, "kyc/"+userID+"/") {
					app.Files[code] = f
				}
				delete(m, "file")
			}
		}
	}
	return app, nil
}
