package repository

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OnboardingRepository is admin's Onboarding: partners who began joining
// Trdin but haven't finished, and Trdin's calls and email reminders to them.
type OnboardingRepository struct {
	db *pgxpool.Pool
}

func NewOnboardingRepository(db *pgxpool.Pool) *OnboardingRepository {
	return &OnboardingRepository{db: db}
}

// Where a partner is stuck.
const (
	OnbNoForm     = "no_form"     // signed up, never sent the joining form
	OnbTurnedDown = "turned_down" // Trdin turned the form down
	OnbNotSetUp   = "not_set_up"  // approved, but not working yet
	// Admin took them off the follow-up list. They come back on their own
	// if they move on a step after that.
	OnbTakenOff = "taken_off"
)

// Why onboarding can't record a contact.
var (
	ErrOnbNotPartner       = errors.New("that account isn't a partner")
	ErrOnbNoEmail          = errors.New("this partner has no email address")
	ErrOnbRemindedRecently = errors.New("a reminder already went to this partner in the last 12 hours")
	ErrOnbBadInput         = errors.New("check the message and try again")
	ErrOnbNoPhone          = errors.New("this partner has no phone number")
	ErrOnbIsTakenOff       = errors.New("this partner was taken off the list, so they aren't sent reminders")
)

// OnbRemindGap is the least time between two reminders to one partner, so
// nobody is sent a pile of emails.
const OnbRemindGap = 12 * time.Hour

// Call outcomes admin can pick after a call.
var onbOutcomes = map[string]bool{"will_finish": true, "needs_help": true, "not_interested": true, "no_answer": true}

// Why admin takes a partner off the list.
var onbTakeOffReasons = map[string]bool{"not_interested": true, "unreachable": true, "mistake": true, "other": true}

// OnbTakeOff is when and why admin took a partner off the list.
type OnbTakeOff struct {
	At     string `json:"at"` // wall-clock, as stored
	Reason string `json:"reason"`
	Note   string `json:"note"`
}

// OnbCall is the latest call to a partner.
type OnbCall struct {
	At      string `json:"at"` // wall-clock, as stored
	Outcome string `json:"outcome"`
	Note    string `json:"note"`
}

// OnbPartner is one partner who hasn't finished joining.
type OnbPartner struct {
	UserID string `json:"user_id"`
	// restaurant | grocery | rider | fleet
	Kind string `json:"kind"`
	Name string `json:"name"`
	// The rider's fleet, or the store's city; "" when unknown.
	Place    string `json:"place"`
	SignedUp string `json:"signed_up"`
	Stage    string `json:"stage"`
	// What exactly is missing: no_form | turned_down | no_store | no_dishes |
	// no_items | no_riders | never_online, or for the joining steps
	// at_<step> (stopped at that step; at_review when only sending is left)
	// and fix_<step> (Trdin asked them to fix that step).
	Step       string `json:"step"`
	StuckSince string `json:"stuck_since"`
	StuckDays  int    `json:"stuck_days"`
	// Why Trdin turned the form down, when it said.
	TurnedDownNote string   `json:"turned_down_note"`
	Email          string   `json:"email"`
	Phone          string   `json:"phone"`
	PartnerID      string   `json:"partner_id"` // the store, fleet or rider profile; "" when none
	LastCall       *OnbCall `json:"last_call"`
	LastReminder   string   `json:"last_reminder"` // wall-clock, "" when never
	// Set when admin took them off the list (Stage is then taken_off).
	TakenOff *OnbTakeOff `json:"taken_off"`

	stuckSince time.Time
}

// OnbWaiting is the sign-ups waiting for Trdin's approval.
type OnbWaiting struct {
	Count      int    `json:"count"`
	OldestKind string `json:"oldest_kind"`
	OldestSent string `json:"oldest_sent"`
}

// OnboardingBoard is the whole Onboarding page.
type OnboardingBoard struct {
	Partners      []OnbPartner   `json:"partners"`
	Counts        map[string]int `json:"counts"`
	ContactedWeek int            `json:"contacted_week"`
	Waiting       OnbWaiting     `json:"waiting"`
}

// onbFacts is what the database knows about one partner account.
type onbFacts struct {
	UserID, UserType, Email, Phone, FullName, Username, FormName string
	UserOn                                                       time.Time
	RegStatus                                                    string
	RegOn                                                        *time.Time
	ProfileID, ProfileName, ProfileKYC, Place                    string
	ProfileOn                                                    *time.Time
	Work                                                         int
	PendingApproval                                              bool
	RejectedNote                                                 string
	RejectedOn                                                   *time.Time
	// The joining steps done so far, when they were last saved, and the
	// step Trdin asked them to fix.
	JoinDone []string
	JoinOn   *time.Time
	FixStep  string
}

// onbKind names a partner account type the way admin reads it.
func onbKind(userType string) string {
	switch userType {
	case "delivery_partner", "delivery":
		return "rider"
	case "delivery_vendor":
		return "fleet"
	default:
		return userType
	}
}

func firstTime(ts ...*time.Time) time.Time {
	for _, t := range ts {
		if t != nil && !t.IsZero() {
			return *t
		}
	}
	return time.Time{}
}

// classifyOnboarding decides whether a partner belongs on Onboarding, and
// if so where they're stuck and since when. Partners waiting for Trdin's
// approval aren't listed (they're counted apart), nor are working ones.
func classifyOnboarding(f onbFacts) (stage, step string, since time.Time, listed bool) {
	kyc := strings.ToLower(f.ProfileKYC)
	reg := strings.ToLower(f.RegStatus)
	approved := reg == "approved" || kyc == "verified" || kyc == "approved"
	switch {
	case reg == "rejected" || kyc == "rejected":
		return OnbTurnedDown, OnbTurnedDown, firstTime(f.RejectedOn, f.RegOn, &f.UserOn), true
	case reg == "needs_fix":
		// Trdin asked them to fix a part; it's their turn.
		return OnbNoForm, "fix_" + f.FixStep, firstTime(f.RegOn, &f.UserOn), true
	case f.PendingApproval || reg == "submitted" || reg == "pending":
		return "", "", time.Time{}, false
	case !approved:
		// Partially filled in: name the step they stopped at.
		if f.JoinOn != nil {
			for _, s := range JoinSteps[f.UserType] {
				if !slices.Contains(f.JoinDone, s) {
					return OnbNoForm, "at_" + s, firstTime(f.JoinOn, &f.UserOn), true
				}
			}
			return OnbNoForm, "at_review", firstTime(f.JoinOn, &f.UserOn), true
		}
		return OnbNoForm, OnbNoForm, firstTime(f.RegOn, &f.UserOn), true
	}
	since = firstTime(f.RegOn, f.ProfileOn, &f.UserOn)
	if f.ProfileID == "" {
		return OnbNotSetUp, "no_store", since, true
	}
	if f.Work > 0 {
		return "", "", time.Time{}, false
	}
	switch f.UserType {
	case "restaurant":
		step = "no_dishes"
	case "grocery":
		step = "no_items"
	case "delivery_vendor":
		step = "no_riders"
	case "delivery_partner":
		step = "never_online"
	default:
		return "", "", time.Time{}, false
	}
	return OnbNotSetUp, step, since, true
}

// onbName is the best name Trdin has for a partner.
func onbName(f onbFacts) string {
	for _, n := range []string{f.ProfileName, f.FormName, f.FullName, f.Username, f.Email, f.Phone} {
		if s := strings.TrimSpace(n); s != "" {
			return s
		}
	}
	return f.UserID
}

const wallLayout = "2006-01-02T15:04:05"

// partnerTypes are the accounts Onboarding is about.
var partnerTypes = []string{"restaurant", "grocery", "delivery_partner", "delivery_vendor"}

const onbFactsSQL = `
SELECT u.id, u.user_type, coalesce(u.email, ''),
  coalesce(nullif(trim(u.mobileno), ''), nullif(trim(p.phone), ''), v.payload->>'mobile_no', ''),
  trim(coalesce(u.first_name, '') || ' ' || coalesce(u.last_name, '')), coalesce(u.username, ''),
  coalesce(u.created_on, localtimestamp),
  coalesce(v.status, ''), v.last_updated_on,
  coalesce(v.payload->>'restaurant_name', v.payload->>'store_name', v.payload->>'company_name',
    jd.data->>'business_name', jd.data->>'company_name', ''),
  coalesce(p.id, ''), coalesce(p.name, ''), coalesce(p.kyc, ''), coalesce(p.place, ''), p.created_on, coalesce(p.work, 0)::int,
  EXISTS (SELECT 1 FROM approvals a WHERE a.status = 'pending' AND p.id IS NOT NULL AND a.entity_id = p.id),
  coalesce(rj.notes, ''), rj.reviewed_at,
  coalesce(jd.steps_done, '{}'), jd.last_updated_on, coalesce(v.fix_step, ''),
  localtimestamp
FROM users u
LEFT JOIN vendor_registrations v ON v.user_id = u.id
LEFT JOIN join_drafts jd ON jd.user_id = u.id
LEFT JOIN LATERAL (
  SELECT * FROM (
    SELECT r.id, r.name, r.kyc_status AS kyc, ''::text AS place, r.phone_number AS phone, r.created_on,
      (SELECT count(*) FROM food_products f JOIN restaurants r2 ON r2.id = f.restaurant_id WHERE r2.created_by = u.id) AS work
    FROM restaurants r WHERE u.user_type = 'restaurant' AND r.created_by = u.id
    UNION ALL
    SELECT g.id, g.store_name, g.kyc_status, coalesce(g.city, ''), g.phone, g.created_on,
      (SELECT count(*) FROM food_products f WHERE f.outlet_id = g.id)
    FROM grocery_profiles g WHERE u.user_type = 'grocery' AND g.user_id = u.id
    UNION ALL
    SELECT dv.id, dv.company_name, dv.kyc_status, coalesce(dv.city, ''), dv.phone, dv.created_on,
      (SELECT count(*) FROM delivery_profiles d WHERE d.vendor_id = dv.id)
    FROM delivery_vendor_profiles dv WHERE u.user_type = 'delivery_vendor' AND dv.user_id = u.id
    UNION ALL
    SELECT d.id, d.name, d.kyc_status,
      coalesce((SELECT nullif(dv.company_name, '') FROM delivery_vendor_profiles dv WHERE dv.id = d.vendor_id), d.city, ''),
      d.phone, d.created_on,
      (SELECT count(*) FROM rider_online_sessions s WHERE s.rider_id = u.id)
    FROM delivery_profiles d WHERE u.user_type = 'delivery_partner' AND d.user_id = u.id
  ) x ORDER BY created_on NULLS LAST LIMIT 1
) p ON true
LEFT JOIN LATERAL (
  SELECT a.notes, a.reviewed_at FROM approvals a
  WHERE a.status = 'rejected' AND p.id IS NOT NULL AND a.entity_id = p.id
  ORDER BY a.reviewed_at DESC NULLS LAST LIMIT 1
) rj ON true
WHERE u.user_type = ANY($1) AND ($2::text = '' OR u.id = $2::text)`

func scanOnbFacts(row pgx.Row) (f onbFacts, now time.Time, err error) {
	if err = row.Scan(&f.UserID, &f.UserType, &f.Email, &f.Phone, &f.FullName, &f.Username, &f.UserOn,
		&f.RegStatus, &f.RegOn, &f.FormName,
		&f.ProfileID, &f.ProfileName, &f.ProfileKYC, &f.Place, &f.ProfileOn, &f.Work,
		&f.PendingApproval, &f.RejectedNote, &f.RejectedOn, &f.JoinDone, &f.JoinOn, &f.FixStep, &now); err != nil {
		return f, now, fmt.Errorf("onboarding partner: %w", err)
	}
	return f, now, nil
}

// Board builds the Onboarding page from the partners' real records: who is
// stuck, where, since when, and Trdin's latest calls and reminders.
func (r *OnboardingRepository) Board(ctx context.Context) (OnboardingBoard, error) {
	board := OnboardingBoard{
		Partners: []OnbPartner{},
		Counts:   map[string]int{"all": 0, OnbNoForm: 0, OnbTurnedDown: 0, OnbNotSetUp: 0, OnbTakenOff: 0},
	}
	rows, err := r.db.Query(ctx, onbFactsSQL, partnerTypes, "")
	if err != nil {
		return board, fmt.Errorf("onboarding partners: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		f, now, err := scanOnbFacts(rows)
		if err != nil {
			return board, err
		}
		stage, step, since, listed := classifyOnboarding(f)
		if !listed {
			continue
		}
		days := int(now.Sub(since).Hours() / 24)
		if days < 0 {
			days = 0
		}
		p := OnbPartner{
			UserID: f.UserID, Kind: onbKind(f.UserType), Name: onbName(f), Place: f.Place,
			SignedUp: f.UserOn.Format(wallLayout), Stage: stage, Step: step,
			StuckSince: since.Format(wallLayout), StuckDays: days,
			Email: strings.TrimSpace(f.Email), Phone: strings.TrimSpace(f.Phone), PartnerID: f.ProfileID,
			stuckSince: since,
		}
		if stage == OnbTurnedDown {
			p.TurnedDownNote = strings.TrimSpace(f.RejectedNote)
		}
		board.Partners = append(board.Partners, p)
	}
	if err := rows.Err(); err != nil {
		return board, fmt.Errorf("onboarding partners: %w", err)
	}
	rows.Close()

	if err := r.attachContacts(ctx, board.Partners); err != nil {
		return board, err
	}
	for i := range board.Partners {
		p := &board.Partners[i]
		if p.TakenOff != nil {
			p.Stage = OnbTakenOff
		} else {
			board.Counts["all"]++
		}
		board.Counts[p.Stage]++
	}
	sort.SliceStable(board.Partners, func(i, j int) bool {
		a, b := board.Partners[i], board.Partners[j]
		if a.StuckSince != b.StuckSince {
			return a.StuckSince < b.StuckSince // stuck longest first
		}
		return a.Name < b.Name
	})

	if err := r.db.QueryRow(ctx, `SELECT count(DISTINCT user_id)::int FROM onboarding_contacts
		WHERE kind IN ('call', 'reminder') AND created_on >= localtimestamp - interval '7 days'`).Scan(&board.ContactedWeek); err != nil {
		return board, fmt.Errorf("onboarding contacts this week: %w", err)
	}

	var oldest *time.Time
	if err := r.db.QueryRow(ctx, `SELECT count(*)::int,
		  coalesce((array_agg(entity_type ORDER BY submitted_at NULLS LAST))[1], ''),
		  min(submitted_at)
		FROM approvals a WHERE status = 'pending' AND `+approvalLive).Scan(&board.Waiting.Count, &board.Waiting.OldestKind, &oldest); err != nil {
		return board, fmt.Errorf("onboarding waiting for approval: %w", err)
	}
	board.Waiting.OldestKind = onbKind(board.Waiting.OldestKind)
	if oldest != nil {
		board.Waiting.OldestSent = oldest.Format(wallLayout)
	}
	return board, nil
}

// attachContacts adds each partner's latest call and reminder, and whether
// admin has taken them off the list: taken off and not put back since, and
// not moved on a step since (someone who sends the form after saying no
// is worth following up again).
func (r *OnboardingRepository) attachContacts(ctx context.Context, ps []OnbPartner) error {
	if len(ps) == 0 {
		return nil
	}
	ids := make([]string, len(ps))
	at := make(map[string]int, len(ps))
	for i, p := range ps {
		ids[i] = p.UserID
		at[p.UserID] = i
	}
	rows, err := r.db.Query(ctx, `SELECT DISTINCT ON (user_id, kind) user_id, kind, created_on,
		  coalesce(outcome, ''), note
		FROM onboarding_contacts WHERE user_id = ANY($1)
		ORDER BY user_id, kind, created_on DESC`, ids)
	if err != nil {
		return fmt.Errorf("onboarding contacts: %w", err)
	}
	defer rows.Close()
	off := map[string]struct {
		at   time.Time
		take OnbTakeOff
	}{}
	back := map[string]time.Time{}
	for rows.Next() {
		var uid, kind, outcome, note string
		var on time.Time
		if err := rows.Scan(&uid, &kind, &on, &outcome, &note); err != nil {
			return fmt.Errorf("onboarding contact: %w", err)
		}
		i, ok := at[uid]
		if !ok {
			continue
		}
		switch kind {
		case "call":
			ps[i].LastCall = &OnbCall{At: on.Format(wallLayout), Outcome: outcome, Note: note}
		case "reminder":
			ps[i].LastReminder = on.Format(wallLayout)
		case "taken_off":
			off[uid] = struct {
				at   time.Time
				take OnbTakeOff
			}{on, OnbTakeOff{At: on.Format(wallLayout), Reason: outcome, Note: note}}
		case "put_back":
			back[uid] = on
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("onboarding contacts: %w", err)
	}
	for uid, o := range off {
		p := &ps[at[uid]]
		if b, ok := back[uid]; ok && !b.Before(o.at) {
			continue
		}
		if p.stuckSince.After(o.at) {
			continue
		}
		t := o.take
		p.TakenOff = &t
	}
	return nil
}

// takenOff reports whether the partner is off the list, by the same rule
// as Board: admin took them off, hasn't put them back, and they haven't
// moved on a step since.
func takenOff(ctx context.Context, q rowQuerier, userID string) (bool, error) {
	var kind string
	var on time.Time
	err := q.QueryRow(ctx, `SELECT kind, created_on FROM onboarding_contacts
		WHERE user_id = $1 AND kind IN ('taken_off', 'put_back')
		ORDER BY created_on DESC, id DESC LIMIT 1`, userID).Scan(&kind, &on)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read list state for %s: %w", userID, err)
	}
	if kind != "taken_off" {
		return false, nil
	}
	f, _, err := scanOnbFacts(q.QueryRow(ctx, onbFactsSQL, partnerTypes, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if _, _, since, listed := classifyOnboarding(f); listed && since.After(on) {
		return false, nil
	}
	return true, nil
}

// TakeOff takes a partner off the follow-up list, saying why. They get no
// more reminders; taking off someone already off changes nothing.
func (r *OnboardingRepository) TakeOff(ctx context.Context, adminID, userID, reason, note string) error {
	note = strings.TrimSpace(note)
	if !onbTakeOffReasons[reason] || len([]rune(note)) > 500 || (reason == "other" && note == "") {
		return ErrOnbBadInput
	}
	return r.setListed(ctx, adminID, userID, "taken_off", reason, note)
}

// PutBack puts a partner taken off back on the list.
func (r *OnboardingRepository) PutBack(ctx context.Context, adminID, userID string) error {
	return r.setListed(ctx, adminID, userID, "put_back", "", "")
}

func (r *OnboardingRepository) setListed(ctx context.Context, adminID, userID, kind, reason, note string) error {
	if _, err := r.partnerContact(ctx, userID); err != nil {
		return err
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin %s: %w", kind, err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // a no-op once committed
	// Same lock as reminders: no reminder slips out while admin takes the
	// partner off.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('onboarding_remind:' || $1))`, userID); err != nil {
		return fmt.Errorf("lock %s: %w", kind, err)
	}
	off, err := takenOff(ctx, tx, userID)
	if err != nil {
		return err
	}
	if off == (kind == "taken_off") {
		return nil // already so
	}
	var outcome any
	if reason != "" {
		outcome = reason
	}
	if _, err := tx.Exec(ctx, `INSERT INTO onboarding_contacts (id, user_id, kind, outcome, note, created_by)
		VALUES ($1, $2, $3, $4, $5, $6)`, GetIdToRecord("ONBL"), userID, kind, outcome, note, adminID); err != nil {
		return fmt.Errorf("save %s: %w", kind, err)
	}
	return tx.Commit(ctx)
}

// onbContact is who admin is getting in touch with.
type onbContact struct {
	Email, Phone string
}

func (r *OnboardingRepository) partnerContact(ctx context.Context, userID string) (onbContact, error) {
	var c onbContact
	// The phone is the account's, else the store, fleet or rider profile's,
	// else the one on the joining form: the same one the page shows.
	var found bool
	err := r.db.QueryRow(ctx, `SELECT true, coalesce(trim(u.email), ''),
		  coalesce(nullif(trim(u.mobileno), ''),
		    (SELECT nullif(trim(x.phone), '') FROM (
		      SELECT r.phone_number AS phone, r.created_on FROM restaurants r WHERE r.created_by = u.id
		      UNION ALL SELECT g.phone, g.created_on FROM grocery_profiles g WHERE g.user_id = u.id
		      UNION ALL SELECT dv.phone, dv.created_on FROM delivery_vendor_profiles dv WHERE dv.user_id = u.id
		      UNION ALL SELECT d.phone, d.created_on FROM delivery_profiles d WHERE d.user_id = u.id
		    ) x WHERE nullif(trim(x.phone), '') IS NOT NULL ORDER BY x.created_on NULLS LAST LIMIT 1),
		    (SELECT nullif(trim(v.payload->>'mobile_no'), '') FROM vendor_registrations v WHERE v.user_id = u.id),
		    '')
		FROM users u WHERE u.id = $1 AND u.user_type = ANY($2)`, userID, partnerTypes).Scan(&found, &c.Email, &c.Phone)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrOnbNotPartner
	}
	if err != nil {
		return c, fmt.Errorf("read partner %s: %w", userID, err)
	}
	return c, nil
}

// RecordCall saves how admin's call with a partner went.
func (r *OnboardingRepository) RecordCall(ctx context.Context, adminID, userID, outcome, note string) error {
	note = strings.TrimSpace(note)
	if !onbOutcomes[outcome] || len([]rune(note)) > 500 {
		return ErrOnbBadInput
	}
	c, err := r.partnerContact(ctx, userID)
	if err != nil {
		return err
	}
	if c.Phone == "" {
		return ErrOnbNoPhone
	}
	if _, err := r.db.Exec(ctx, `INSERT INTO onboarding_contacts (id, user_id, kind, outcome, note, sent_to, created_by)
		VALUES ($1, $2, 'call', $3, $4, $5, $6)`, GetIdToRecord("ONBC"), userID, outcome, note, c.Phone, adminID); err != nil {
		return fmt.Errorf("save call: %w", err)
	}
	return nil
}

// Remind emails a partner the reminder admin wrote, then records it. Nothing
// is recorded when the email can't be sent.
func (r *OnboardingRepository) Remind(ctx context.Context, adminID, userID, subject, message string,
	send func(to, subject, body string) error) error {
	subject = strings.TrimSpace(subject)
	message = strings.TrimSpace(message)
	if subject == "" || message == "" || len([]rune(subject)) > 150 || len([]rune(message)) > 4000 ||
		strings.ContainsAny(subject, "\r\n") {
		return ErrOnbBadInput
	}
	c, err := r.partnerContact(ctx, userID)
	if err != nil {
		return err
	}
	if c.Email == "" {
		return ErrOnbNoEmail
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin reminder: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // a no-op once committed
	// One reminder at a time per partner: the lock stops two admins (or two
	// taps) both sending inside the gap.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('onboarding_remind:' || $1))`, userID); err != nil {
		return fmt.Errorf("lock reminder: %w", err)
	}
	var recent bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM onboarding_contacts
		WHERE user_id = $1 AND kind = 'reminder' AND created_on > localtimestamp - make_interval(secs => $2))`,
		userID, OnbRemindGap.Seconds()).Scan(&recent); err != nil {
		return fmt.Errorf("check recent reminder: %w", err)
	}
	if recent {
		return ErrOnbRemindedRecently
	}
	if off, err := takenOff(ctx, tx, userID); err != nil {
		return err
	} else if off {
		return ErrOnbIsTakenOff
	}
	if err := send(c.Email, subject, message); err != nil {
		return fmt.Errorf("send reminder email: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO onboarding_contacts (id, user_id, kind, sent_to, subject, message, created_by)
		VALUES ($1, $2, 'reminder', $3, $4, $5, $6)`, GetIdToRecord("ONBR"), userID, c.Email, subject, message, adminID); err != nil {
		return fmt.Errorf("save reminder: %w", err)
	}
	return tx.Commit(ctx)
}
