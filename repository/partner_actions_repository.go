package repository

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Trdin acts on any restaurant, grocery, fleet or rider: warn, suspend (for a
// time or until lifted), stop new orders, hold payouts, or take a rider out
// of their fleet. A fleet suspends its own riders. Every action carries a
// reason the partner sees, can be appealed once, and only Trdin can undo a
// Trdin decision. A rider Trdin reinstated on appeal can't be suspended by
// their fleet again; the fleet reports them to Trdin instead.

var (
	ErrPartnerNotFound   = errors.New("partner not found")
	ErrBadAction         = errors.New("this action is not valid")
	ErrActionLive        = errors.New("this is already in place")
	ErrActionNotFound    = errors.New("action not found")
	ErrActionClosed      = errors.New("this has already been lifted")
	ErrAlreadyAppealed   = errors.New("you have already appealed this")
	ErrNotAppealable     = errors.New("this can't be appealed")
	ErrNoAppeal          = errors.New("there is no appeal to decide")
	ErrTrdinDecision     = errors.New("only Trdin can lift this")
	ErrOverruledByTrdin  = errors.New("Trdin reinstated this rider after an appeal; report them to Trdin instead")
	ErrRiderHoldsOrder   = errors.New("rider has an order in progress")
	ErrStoreNotAvailable = errors.New("this store isn't taking orders right now")
	ErrFleetSuspended    = errors.New("your fleet is suspended by Trdin")
	ErrRiderSuspended    = errors.New("you are suspended")
)

// PartnerTypes Trdin acts on, and what it can do to each.
var partnerActionsAllowed = map[string][]string{
	"restaurant": {"warn", "stop_orders", "suspend", "hold_payouts"},
	"grocery":    {"warn", "stop_orders", "suspend", "hold_payouts"},
	"fleet":      {"warn", "suspend", "hold_payouts"},
	"rider":      {"warn", "suspend", "remove_from_fleet"},
}

// PartnerAction is one entry of a partner's history with Trdin or their fleet.
type PartnerAction struct {
	ID             string     `json:"id"`
	PartnerType    string     `json:"partner_type"`
	PartnerID      string     `json:"partner_id"`
	PartnerName    string     `json:"partner_name,omitempty"`
	Action         string     `json:"action"`
	ByRole         string     `json:"by_role"`
	ByName         string     `json:"by_name,omitempty"`
	Reason         string     `json:"reason"`
	Note           string     `json:"note,omitempty"`
	EndsOn         *time.Time `json:"ends_on"`
	LiftedOn       *time.Time `json:"lifted_on"`
	LiftReason     string     `json:"lift_reason,omitempty"`
	AcknowledgedOn *time.Time `json:"acknowledged_on"`
	Appeal         string     `json:"appeal,omitempty"`
	AppealedOn     *time.Time `json:"appealed_on"`
	AppealDecision string     `json:"appeal_decision,omitempty"`
	DecidedOn      *time.Time `json:"decided_on"`
	CreatedOn      time.Time  `json:"created_on"`
	// Live: a suspension, stop or hold still in force, or a warning not yet
	// acknowledged.
	Live bool `json:"live"`
}

// ActInput is admin's form.
type ActInput struct {
	Action string `json:"action"`
	// Days the action lasts; 0 is until Trdin lifts it. Not used for a
	// warning or removal from a fleet.
	Days   int    `json:"days"`
	Reason string `json:"reason"`
	Note   string `json:"note"`
}

type PartnerActionsRepository struct {
	db *pgxpool.Pool
}

func NewPartnerActionsRepository(db *pgxpool.Pool) *PartnerActionsRepository {
	return &PartnerActionsRepository{db: db}
}

func (r *PartnerActionsRepository) WallNow(ctx context.Context) (time.Time, error) {
	return wallNow(ctx, r.db)
}

// liveActionSQL is true for an action of a still in force at localtimestamp.
const liveActionSQL = `(a.lifted_on IS NULL AND (a.ends_on IS NULL OR a.ends_on > localtimestamp))`

const actionCols = `a.id, a.partner_type, a.partner_id, a.action, a.by_role,
  coalesce((SELECT nullif(trim(concat_ws(' ', u.first_name, u.last_name)), '') FROM users u WHERE u.id = a.by_user),
           (SELECT company_name FROM delivery_vendor_profiles v WHERE v.user_id = a.by_user), ''),
  a.reason, coalesce(a.note, ''), a.ends_on, a.lifted_on, coalesce(a.lift_reason, ''), a.acknowledged_on,
  coalesce(a.appeal, ''), a.appealed_on, coalesce(a.appeal_decision, ''), a.decided_on, a.created_on,
  CASE WHEN a.action = 'warn' THEN a.acknowledged_on IS NULL
       WHEN a.action = 'remove_from_fleet' THEN false ELSE ` + liveActionSQL + ` END`

func scanActions(rows pgx.Rows) ([]PartnerAction, error) {
	defer rows.Close()
	out := []PartnerAction{}
	for rows.Next() {
		var a PartnerAction
		if err := rows.Scan(&a.ID, &a.PartnerType, &a.PartnerID, &a.Action, &a.ByRole, &a.ByName, &a.Reason, &a.Note,
			&a.EndsOn, &a.LiftedOn, &a.LiftReason, &a.AcknowledgedOn, &a.Appeal, &a.AppealedOn, &a.AppealDecision,
			&a.DecidedOn, &a.CreatedOn, &a.Live); err != nil {
			return nil, fmt.Errorf("scan action: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// partnerRef is a partner's owner and current state.
type partnerRef struct {
	typ, id, name, ownerUserID string
	active                     bool
}

// legacySuspensionType is partner_suspensions' name for each type.
func legacySuspensionType(typ string) string {
	switch typ {
	case "fleet":
		return "delivery_vendor"
	case "rider":
		return "delivery"
	}
	return typ
}

func partnerTable(typ string) (table, ownerCol, nameCol string) {
	switch typ {
	case "restaurant":
		return "restaurants", "created_by", "name"
	case "grocery":
		return "grocery_profiles", "user_id", "store_name"
	case "fleet":
		return "delivery_vendor_profiles", "user_id", "company_name"
	case "rider":
		return "delivery_profiles", "user_id", "name"
	}
	return "", "", ""
}

func loadPartner(ctx context.Context, db queryRowDB, typ, id string) (partnerRef, error) {
	p := partnerRef{typ: typ, id: id}
	table, owner, name := partnerTable(typ)
	if table == "" {
		return p, fmt.Errorf("%w: unknown partner type", ErrBadAction)
	}
	err := db.QueryRow(ctx, `SELECT coalesce(`+name+`, ''), coalesce(`+owner+`, ''), coalesce(is_active, true) FROM `+table+` WHERE id = $1`, id).
		Scan(&p.name, &p.ownerUserID, &p.active)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrPartnerNotFound
	}
	if err != nil {
		return p, fmt.Errorf("read partner: %w", err)
	}
	return p, nil
}

// setActive switches a partner on or off. A rider switched off also goes
// offline.
func setActive(ctx context.Context, tx pgx.Tx, typ, id string, on bool) error {
	table, _, _ := partnerTable(typ)
	q := `UPDATE ` + table + ` SET is_active = $2, last_updated_on = localtimestamp WHERE id = $1`
	if typ == "rider" && !on {
		q = `UPDATE delivery_profiles SET is_active = false, is_online = false, last_updated_on = localtimestamp WHERE id = $1 AND $2 = false`
	}
	if _, err := tx.Exec(ctx, q, id, on); err != nil {
		return fmt.Errorf("switch partner: %w", err)
	}
	if typ == "rider" && !on {
		if _, err := tx.Exec(ctx, `UPDATE rider_online_sessions SET ended_on = localtimestamp
WHERE rider_id = (SELECT user_id FROM delivery_profiles WHERE id = $1) AND ended_on IS NULL`, id); err != nil {
			return fmt.Errorf("switch partner: %w", err)
		}
	}
	if typ == "fleet" && !on {
		// The fleet's riders can't go online while it's suspended.
		if _, err := tx.Exec(ctx, `UPDATE delivery_profiles SET is_online = false WHERE vendor_id = $1`, id); err != nil {
			return fmt.Errorf("switch partner: %w", err)
		}
	}
	return nil
}

func hasLive(ctx context.Context, tx pgx.Tx, typ, id, action, exceptID string) (bool, error) {
	var live bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type = $1 AND a.partner_id = $2
  AND a.action = $3 AND a.id <> $4 AND `+liveActionSQL+`)`, typ, id, action, exceptID).Scan(&live)
	if err != nil {
		return false, fmt.Errorf("check live actions: %w", err)
	}
	return live, nil
}

// Act is Trdin acting on a partner.
func (r *PartnerActionsRepository) Act(ctx context.Context, adminID, typ, id string, in ActInput) (PartnerAction, error) {
	allowed, ok := partnerActionsAllowed[typ]
	if !ok || !slices.Contains(allowed, in.Action) {
		return PartnerAction{}, fmt.Errorf("%w: %s can't be done to a %s", ErrBadAction, in.Action, typ)
	}
	in.Reason, in.Note = strings.TrimSpace(in.Reason), strings.TrimSpace(in.Note)
	if in.Reason == "" || len([]rune(in.Reason)) > 500 || len([]rune(in.Note)) > 1000 {
		return PartnerAction{}, fmt.Errorf("%w: give a reason of up to 500 letters", ErrBadAction)
	}
	if in.Days < 0 || in.Days > 365 {
		return PartnerAction{}, fmt.Errorf("%w: days are 0 to 365", ErrBadAction)
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return PartnerAction{}, fmt.Errorf("act on partner: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	p, err := loadPartner(ctx, tx, typ, id)
	if err != nil {
		return PartnerAction{}, err
	}
	if in.Action != "warn" && in.Action != "remove_from_fleet" {
		live, err := hasLive(ctx, tx, typ, id, in.Action, "")
		if err != nil {
			return PartnerAction{}, err
		}
		if live {
			return PartnerAction{}, ErrActionLive
		}
	}
	var endsOn *time.Time
	if in.Days > 0 && in.Action != "warn" && in.Action != "remove_from_fleet" {
		now, err := wallNow(ctx, tx)
		if err != nil {
			return PartnerAction{}, err
		}
		e := now.AddDate(0, 0, in.Days)
		endsOn = &e
	}
	actionID := GetIdToRecord("PACT")
	var released []func(queryRowDB)
	switch in.Action {
	case "suspend":
		if typ == "rider" {
			if released, err = releaseRiderOrders(ctx, tx, p.ownerUserID); err != nil {
				return PartnerAction{}, err
			}
		}
		if err := setActive(ctx, tx, typ, id, false); err != nil {
			return PartnerAction{}, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO partner_suspensions (id, partner_id, partner_type, reason, suspended_by,
  suspended_on, suspension_end_date, is_permanent) VALUES ($1, $2, $3, $4, $5, localtimestamp, $6, false)`,
			GetIdToRecord("SUSP"), id, legacySuspensionType(typ), in.Reason, adminID, endsOn); err != nil {
			return PartnerAction{}, fmt.Errorf("log suspension: %w", err)
		}
	case "remove_from_fleet":
		var fleet string
		if err := tx.QueryRow(ctx, `SELECT coalesce(vendor_id, '') FROM delivery_profiles WHERE id = $1`, id).Scan(&fleet); err != nil {
			return PartnerAction{}, fmt.Errorf("remove from fleet: %w", err)
		}
		if fleet == "" {
			return PartnerAction{}, fmt.Errorf("%w: this rider has no fleet", ErrBadAction)
		}
		if released, err = releaseRiderOrders(ctx, tx, p.ownerUserID); err != nil {
			return PartnerAction{}, err
		}
		now, err := wallNow(ctx, tx)
		if err != nil {
			return PartnerAction{}, err
		}
		if err := CancelRiderBookings(ctx, tx, id, "left_fleet", now); err != nil {
			return PartnerAction{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE delivery_profiles SET vendor_id = NULL, is_online = false, last_updated_on = localtimestamp
WHERE id = $1`, id); err != nil {
			return PartnerAction{}, fmt.Errorf("remove from fleet: %w", err)
		}
		in.Note = strings.TrimSpace(in.Note + "\nFleet: " + fleet)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO partner_actions (id, partner_type, partner_id, action, by_role, by_user, reason, note, ends_on)
VALUES ($1, $2, $3, $4, 'trdin', $5, $6, nullif($7, ''), $8)`, actionID, typ, id, in.Action, adminID, in.Reason, in.Note, endsOn); err != nil {
		return PartnerAction{}, fmt.Errorf("act on partner: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return PartnerAction{}, fmt.Errorf("act on partner: %w", err)
	}
	for _, f := range released {
		f(r.db)
	}
	notify(ctx, r.db, p.ownerUserID, actionTitle(in.Action), in.Reason)
	return r.action(ctx, actionID)
}

func actionTitle(action string) string {
	switch action {
	case "warn":
		return "Warning from Trdin"
	case "suspend":
		return "Suspended by Trdin"
	case "stop_orders":
		return "Trdin stopped new orders"
	case "hold_payouts":
		return "Trdin is holding your payouts"
	case "remove_from_fleet":
		return "Removed from your fleet"
	}
	return "Message from Trdin"
}

// releaseRiderOrders takes the rider's open orders off them (inside tx) and
// returns what to tell people after the commit.
func releaseRiderOrders(ctx context.Context, tx pgx.Tx, riderUserID string) ([]func(queryRowDB), error) {
	rows, err := tx.Query(ctx, `SELECT id FROM orders WHERE delivery_person_id = $1 AND status NOT IN ('delivered', 'cancelled')`, riderUserID)
	if err != nil {
		return nil, fmt.Errorf("rider's orders: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("rider's orders: %w", err)
	}
	var after []func(queryRowDB)
	for _, id := range ids {
		o, err := lockOrder(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		rider, err := releaseOrderTx(ctx, tx, id, "admin", "trdin_released", o)
		if err != nil {
			return nil, err
		}
		after = append(after, func(db queryRowDB) { notifyReleased(context.Background(), db, "trdin_released", o, rider) })
	}
	return after, nil
}

func (r *PartnerActionsRepository) action(ctx context.Context, id string) (PartnerAction, error) {
	rows, err := r.db.Query(ctx, `SELECT `+actionCols+` FROM partner_actions a WHERE a.id = $1`, id)
	if err != nil {
		return PartnerAction{}, fmt.Errorf("read action: %w", err)
	}
	list, err := scanActions(rows)
	if err != nil {
		return PartnerAction{}, err
	}
	if len(list) == 0 {
		return PartnerAction{}, ErrActionNotFound
	}
	return list[0], nil
}

// liftTx ends a live action: a lifted suspension switches the partner back
// on unless another suspension still holds.
func liftTx(ctx context.Context, tx pgx.Tx, a PartnerAction, by, reason string) error {
	tag, err := tx.Exec(ctx, `UPDATE partner_actions SET lifted_on = localtimestamp, lifted_by = nullif($2, ''), lift_reason = $3
WHERE id = $1 AND lifted_on IS NULL`, a.ID, by, reason)
	if err != nil {
		return fmt.Errorf("lift action: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrActionClosed
	}
	if a.Action != "suspend" {
		return nil
	}
	still, err := hasLive(ctx, tx, a.PartnerType, a.PartnerID, "suspend", a.ID)
	if err != nil {
		return err
	}
	if still {
		return nil
	}
	if err := setActive(ctx, tx, a.PartnerType, a.PartnerID, true); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE partner_suspensions SET reinstated_on = localtimestamp, reinstated_by = nullif($3, '')
WHERE partner_id = $1 AND partner_type = $2 AND reinstated_on IS NULL`, a.PartnerID, legacySuspensionType(a.PartnerType), by); err != nil {
		return fmt.Errorf("close suspension: %w", err)
	}
	return nil
}

// Lift is Trdin ending a suspension, stop or hold early (its own or a
// fleet's).
func (r *PartnerActionsRepository) Lift(ctx context.Context, adminID, actionID string) error {
	a, err := r.action(ctx, actionID)
	if err != nil {
		return err
	}
	if !a.Live || a.Action == "warn" {
		return ErrActionClosed
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("lift action: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := liftTx(ctx, tx, a, adminID, "trdin"); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("lift action: %w", err)
	}
	p, err := loadPartner(ctx, r.db, a.PartnerType, a.PartnerID)
	if err != nil {
		// Lifted and saved; only the phone notice is lost.
		log.Printf("lift %s: tell partner: %v", actionID, err)
		return nil
	}
	notify(ctx, r.db, p.ownerUserID, "Trdin lifted it", "Trdin lifted: "+a.Reason)
	return nil
}

// liftEnded lifts every action whose time is up.
func (r *OrderControlRepository) liftEnded(ctx context.Context) error {
	rows, err := r.db.Query(ctx, `SELECT `+actionCols+` FROM partner_actions a
WHERE a.lifted_on IS NULL AND a.ends_on IS NOT NULL AND a.ends_on <= localtimestamp`)
	if err != nil {
		return fmt.Errorf("ended actions: %w", err)
	}
	list, err := scanActions(rows)
	if err != nil {
		return err
	}
	for _, a := range list {
		tx, err := r.db.Begin(ctx)
		if err != nil {
			return fmt.Errorf("lift ended action: %w", err)
		}
		err = liftTx(ctx, tx, a, "", "ended")
		if err == nil {
			err = tx.Commit(ctx)
		}
		_ = tx.Rollback(ctx)
		if err != nil && !errors.Is(err, ErrActionClosed) {
			return err
		}
	}
	return nil
}

// History is a partner's actions, newest first.
func (r *PartnerActionsRepository) History(ctx context.Context, typ, id string) ([]PartnerAction, error) {
	rows, err := r.db.Query(ctx, `SELECT `+actionCols+` FROM partner_actions a WHERE a.partner_type = $1 AND a.partner_id = $2
ORDER BY a.created_on DESC, a.id DESC`, typ, id)
	if err != nil {
		return nil, fmt.Errorf("partner history: %w", err)
	}
	return scanActions(rows)
}

// Appeals lists appeals waiting for Trdin, oldest first.
func (r *PartnerActionsRepository) Appeals(ctx context.Context) ([]PartnerAction, error) {
	rows, err := r.db.Query(ctx, `SELECT `+actionCols+`,
  coalesce((SELECT name FROM restaurants WHERE a.partner_type = 'restaurant' AND id = a.partner_id),
           (SELECT store_name FROM grocery_profiles WHERE a.partner_type = 'grocery' AND id = a.partner_id),
           (SELECT company_name FROM delivery_vendor_profiles WHERE a.partner_type = 'fleet' AND id = a.partner_id),
           (SELECT name FROM delivery_profiles WHERE a.partner_type = 'rider' AND id = a.partner_id), '')
FROM partner_actions a WHERE a.appealed_on IS NOT NULL AND a.appeal_decision IS NULL ORDER BY a.appealed_on`)
	if err != nil {
		return nil, fmt.Errorf("appeals: %w", err)
	}
	defer rows.Close()
	out := []PartnerAction{}
	for rows.Next() {
		var a PartnerAction
		if err := rows.Scan(&a.ID, &a.PartnerType, &a.PartnerID, &a.Action, &a.ByRole, &a.ByName, &a.Reason, &a.Note,
			&a.EndsOn, &a.LiftedOn, &a.LiftReason, &a.AcknowledgedOn, &a.Appeal, &a.AppealedOn, &a.AppealDecision,
			&a.DecidedOn, &a.CreatedOn, &a.Live, &a.PartnerName); err != nil {
			return nil, fmt.Errorf("scan appeal: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DecideAppeal is Trdin keeping or undoing what was appealed. Undoing a
// fleet's suspension overrules the fleet.
func (r *PartnerActionsRepository) DecideAppeal(ctx context.Context, adminID, actionID string, reinstate bool) error {
	a, err := r.action(ctx, actionID)
	if err != nil {
		return err
	}
	if a.AppealedOn == nil || a.AppealDecision != "" {
		return ErrNoAppeal
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("decide appeal: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	decision := "kept"
	if reinstate {
		decision = "reinstated"
		if a.Live && a.Action != "warn" {
			if err := liftTx(ctx, tx, a, adminID, "appeal"); err != nil {
				return err
			}
		}
		if a.Action == "warn" {
			if _, err := tx.Exec(ctx, `UPDATE partner_actions SET acknowledged_on = coalesce(acknowledged_on, localtimestamp) WHERE id = $1`, a.ID); err != nil {
				return fmt.Errorf("decide appeal: %w", err)
			}
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE partner_actions SET appeal_decision = $2, decided_on = localtimestamp, decided_by = $3
WHERE id = $1 AND appeal_decision IS NULL`, a.ID, decision, adminID)
	if err != nil {
		return fmt.Errorf("decide appeal: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNoAppeal
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("decide appeal: %w", err)
	}
	if p, err := loadPartner(ctx, r.db, a.PartnerType, a.PartnerID); err == nil {
		if reinstate {
			notify(ctx, r.db, p.ownerUserID, "Your appeal was accepted", "Trdin reinstated you.")
		} else {
			notify(ctx, r.db, p.ownerUserID, "Your appeal was turned down", "Trdin kept it in place.")
		}
	}
	return nil
}

// ---------------------------------------------------------------- the partner's side

// partnersOf lists the partner records a user owns, as (type, id).
func partnersOf(ctx context.Context, db rowsQuerier, userID string) ([][2]string, error) {
	rows, err := db.Query(ctx, `SELECT 'restaurant', id FROM restaurants WHERE trim(created_by) = trim($1)
UNION ALL SELECT 'grocery', id FROM grocery_profiles WHERE user_id = $1
UNION ALL SELECT 'fleet', id FROM delivery_vendor_profiles WHERE user_id = $1
UNION ALL SELECT 'rider', id FROM delivery_profiles WHERE user_id = $1`, userID)
	if err != nil {
		return nil, fmt.Errorf("partner records: %w", err)
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var p [2]string
		if err := rows.Scan(&p[0], &p[1]); err != nil {
			return nil, fmt.Errorf("scan partner record: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Notices are what a partner's Home shows from Trdin or their fleet: live
// suspensions, stops and holds, and warnings not yet acknowledged. The
// private note for Trdin is left out.
func (r *PartnerActionsRepository) Notices(ctx context.Context, userID string) ([]PartnerAction, error) {
	mine, err := partnersOf(ctx, r.db, userID)
	if err != nil {
		return nil, err
	}
	out := []PartnerAction{}
	for _, p := range mine {
		rows, err := r.db.Query(ctx, `SELECT `+actionCols+` FROM partner_actions a WHERE a.partner_type = $1 AND a.partner_id = $2
  AND ((a.action = 'warn' AND a.acknowledged_on IS NULL)
       OR (a.action IN ('suspend', 'stop_orders', 'hold_payouts') AND `+liveActionSQL+`))
ORDER BY a.created_on DESC`, p[0], p[1])
		if err != nil {
			return nil, fmt.Errorf("notices: %w", err)
		}
		list, err := scanActions(rows)
		if err != nil {
			return nil, err
		}
		for i := range list {
			list[i].Note = ""
		}
		out = append(out, list...)
	}
	// The rider's fleet being suspended stops them too.
	var fleetID string
	if err := r.db.QueryRow(ctx, `SELECT coalesce(vendor_id, '') FROM delivery_profiles WHERE user_id = $1`, userID).Scan(&fleetID); err == nil && fleetID != "" {
		rows, err := r.db.Query(ctx, `SELECT `+actionCols+` FROM partner_actions a WHERE a.partner_type = 'fleet' AND a.partner_id = $1
  AND a.action = 'suspend' AND `+liveActionSQL, fleetID)
		if err != nil {
			return nil, fmt.Errorf("notices: %w", err)
		}
		list, err := scanActions(rows)
		if err != nil {
			return nil, err
		}
		for i := range list {
			list[i].Note, list[i].Reason, list[i].Action = "", "", "fleet_suspended"
		}
		out = append(out, list...)
	}
	return out, nil
}

// ownAction reads an action that is about one of the user's partner records.
func (r *PartnerActionsRepository) ownAction(ctx context.Context, userID, actionID string) (PartnerAction, error) {
	a, err := r.action(ctx, actionID)
	if err != nil {
		return a, err
	}
	mine, err := partnersOf(ctx, r.db, userID)
	if err != nil {
		return a, err
	}
	if !slices.Contains(mine, [2]string{a.PartnerType, a.PartnerID}) {
		return a, ErrActionNotFound
	}
	return a, nil
}

// Acknowledge is the partner tapping "I understand" on a warning.
func (r *PartnerActionsRepository) Acknowledge(ctx context.Context, userID, actionID string) error {
	a, err := r.ownAction(ctx, userID, actionID)
	if err != nil {
		return err
	}
	if a.Action != "warn" {
		return fmt.Errorf("%w: only warnings are acknowledged", ErrBadAction)
	}
	if _, err := r.db.Exec(ctx, `UPDATE partner_actions SET acknowledged_on = coalesce(acknowledged_on, localtimestamp) WHERE id = $1`, a.ID); err != nil {
		return fmt.Errorf("acknowledge: %w", err)
	}
	return nil
}

// Appeal is the partner asking Trdin to undo a live suspension, stop, hold
// or warning. Each can be appealed once.
func (r *PartnerActionsRepository) Appeal(ctx context.Context, userID, actionID, text string) error {
	text = strings.TrimSpace(text)
	if text == "" || len([]rune(text)) > 1000 {
		return fmt.Errorf("%w: write your appeal (up to 1000 letters)", ErrBadAction)
	}
	a, err := r.ownAction(ctx, userID, actionID)
	if err != nil {
		return err
	}
	if !a.Live || a.Action == "remove_from_fleet" {
		return ErrNotAppealable
	}
	tag, err := r.db.Exec(ctx, `UPDATE partner_actions SET appeal = $2, appealed_on = localtimestamp
WHERE id = $1 AND appealed_on IS NULL`, a.ID, text)
	if err != nil {
		return fmt.Errorf("appeal: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrAlreadyAppealed
	}
	return nil
}

// ---------------------------------------------------------------- fleets

// FleetSuspendRider is a fleet suspending one of its riders: any order they
// hold must be taken off them first, and a rider Trdin reinstated on appeal
// can only be suspended by Trdin.
func (r *PartnerActionsRepository) FleetSuspendRider(ctx context.Context, fleetUserID, riderProfileID, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || len([]rune(reason)) > 500 {
		return fmt.Errorf("%w: give a reason of up to 500 letters", ErrBadAction)
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("suspend rider: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var riderUser string
	var active bool
	err = tx.QueryRow(ctx, `SELECT dp.user_id, dp.is_active FROM delivery_profiles dp JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id
WHERE dp.id = $1 AND v.user_id = $2 FOR UPDATE OF dp`, riderProfileID, fleetUserID).Scan(&riderUser, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotYourRider
	}
	if err != nil {
		return fmt.Errorf("suspend rider: %w", err)
	}
	var overruled bool
	// Trdin reinstating the rider on appeal, from the fleet's suspension or
	// Trdin's own, is Trdin's decision: the fleet reports them to Trdin.
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM partner_actions WHERE partner_type = 'rider' AND partner_id = $1
  AND action = 'suspend' AND appeal_decision = 'reinstated')`, riderProfileID).Scan(&overruled); err != nil {
		return fmt.Errorf("suspend rider: %w", err)
	}
	if overruled {
		return ErrOverruledByTrdin
	}
	if !active {
		return ErrActionLive
	}
	var holding int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM orders WHERE delivery_person_id = $1 AND status NOT IN ('delivered', 'cancelled')`,
		riderUser).Scan(&holding); err != nil {
		return fmt.Errorf("suspend rider: %w", err)
	}
	if holding > 0 {
		return ErrRiderHoldsOrder
	}
	if err := setActive(ctx, tx, "rider", riderProfileID, false); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO partner_suspensions (id, partner_id, partner_type, reason, suspended_by, suspended_on)
VALUES ($1, $2, 'delivery', $3, $4, localtimestamp)`, GetIdToRecord("SUSP"), riderProfileID, reason, fleetUserID); err != nil {
		return fmt.Errorf("log suspension: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO partner_actions (id, partner_type, partner_id, action, by_role, by_user, reason)
VALUES ($1, 'rider', $2, 'suspend', 'fleet', $3, $4)`, GetIdToRecord("PACT"), riderProfileID, fleetUserID, reason); err != nil {
		return fmt.Errorf("suspend rider: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("suspend rider: %w", err)
	}
	notify(ctx, r.db, riderUser, "Suspended by your fleet", reason)
	return nil
}

// FleetReinstateRider lifts the fleet's own suspension of its rider. A
// suspension by Trdin stays: only Trdin lifts it.
func (r *PartnerActionsRepository) FleetReinstateRider(ctx context.Context, fleetUserID, riderProfileID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("reinstate rider: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var kyc string
	err = tx.QueryRow(ctx, `SELECT coalesce(dp.kyc_status, '') FROM delivery_profiles dp JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id
WHERE dp.id = $1 AND v.user_id = $2 FOR UPDATE OF dp`, riderProfileID, fleetUserID).Scan(&kyc)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotYourRider
	}
	if err != nil {
		return fmt.Errorf("reinstate rider: %w", err)
	}
	trdin, err := r.liveSuspensionsBy(ctx, tx, riderProfileID, "trdin")
	if err != nil {
		return err
	}
	if len(trdin) > 0 {
		return ErrTrdinDecision
	}
	mine, err := r.liveSuspensionsBy(ctx, tx, riderProfileID, "fleet")
	if err != nil {
		return err
	}
	for _, a := range mine {
		if err := liftTx(ctx, tx, a, fleetUserID, "fleet"); err != nil {
			return err
		}
	}
	if len(mine) == 0 {
		// A suspension from before actions were recorded. Only one the
		// fleet itself made can be lifted here: one by Trdin (or anyone
		// else) is Trdin's decision.
		var others bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM partner_suspensions
WHERE partner_id = $1 AND partner_type = 'delivery' AND reinstated_on IS NULL
  AND trim(coalesce(suspended_by, '')) <> trim($2))`, riderProfileID, fleetUserID).Scan(&others); err != nil {
			return fmt.Errorf("reinstate rider: %w", err)
		}
		if others {
			return ErrTrdinDecision
		}
		tag, err := tx.Exec(ctx, `UPDATE delivery_profiles SET is_active = true, last_updated_on = localtimestamp
WHERE id = $1 AND is_active = false AND kyc_status = 'verified'`, riderProfileID)
		if err != nil {
			return fmt.Errorf("reinstate rider: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrActionClosed
		}
		if _, err := tx.Exec(ctx, `UPDATE partner_suspensions SET reinstated_on = localtimestamp, reinstated_by = $2
WHERE partner_id = $1 AND partner_type = 'delivery' AND reinstated_on IS NULL`, riderProfileID, fleetUserID); err != nil {
			return fmt.Errorf("reinstate rider: %w", err)
		}
	}
	return tx.Commit(ctx)
}

func (r *PartnerActionsRepository) liveSuspensionsBy(ctx context.Context, tx pgx.Tx, riderProfileID, by string) ([]PartnerAction, error) {
	rows, err := tx.Query(ctx, `SELECT `+actionCols+` FROM partner_actions a WHERE a.partner_type = 'rider' AND a.partner_id = $1
  AND a.action = 'suspend' AND a.by_role = $2 AND `+liveActionSQL, riderProfileID, by)
	if err != nil {
		return nil, fmt.Errorf("rider suspensions: %w", err)
	}
	return scanActions(rows)
}

// ---------------------------------------------------------------- enforcement

// SellerTakingOrders tells whether the seller of a restaurant or grocery
// store id can take new orders: not suspended and orders not stopped by Trdin.
func SellerTakingOrders(ctx context.Context, db queryRowDB, sellerID string) (bool, error) {
	if strings.TrimSpace(sellerID) == "" {
		return true, nil
	}
	var stopped bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type IN ('restaurant', 'grocery')
  AND a.partner_id = $1 AND a.action IN ('stop_orders', 'suspend') AND `+liveActionSQL+`)`, sellerID).Scan(&stopped)
	if err != nil {
		return false, fmt.Errorf("check store: %w", err)
	}
	return !stopped, nil
}

// PayoutsHeld tells whether Trdin holds payouts for a partner record.
func PayoutsHeld(ctx context.Context, db queryRowDB, typ, id string) (bool, error) {
	var held bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type = $1 AND a.partner_id = $2
  AND a.action = 'hold_payouts' AND `+liveActionSQL+`)`, typ, id).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("check payout hold: %w", err)
	}
	return held, nil
}

// RiderFleetSuspended tells whether the rider's fleet is suspended by Trdin.
func RiderFleetSuspended(ctx context.Context, db queryRowDB, riderUserID string) (bool, error) {
	var s bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM delivery_profiles dp JOIN partner_actions a
  ON a.partner_type = 'fleet' AND a.partner_id = dp.vendor_id AND a.action = 'suspend' AND `+liveActionSQL+`
WHERE dp.user_id = $1)`, riderUserID).Scan(&s)
	if err != nil {
		return false, fmt.Errorf("check fleet: %w", err)
	}
	return s, nil
}
