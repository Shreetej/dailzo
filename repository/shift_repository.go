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

// Rider shifts are set by Trdin admin: common shifts every fleet uses, and
// optionally a fleet's own shifts in their place. Riders book them up to a
// week ahead; each fleet gets "riders per fleet" places on each shift, and
// riders without a fleet share one set of places. Shifts never stop a rider
// going online at other times.

var (
	ErrShiftInvalid     = errors.New("shift is not valid")
	ErrShiftNotFound    = errors.New("shift not found")
	ErrShiftFull        = errors.New("no places left on this shift")
	ErrShiftOverlap     = errors.New("you have another shift booked at that time")
	ErrShiftStarted     = errors.New("this shift has already started")
	ErrShiftTooFar      = errors.New("shifts can be booked up to 7 days ahead")
	ErrShiftNotBookable = errors.New("this shift can't be booked")
	ErrNotBooked        = errors.New("you haven't booked this shift")
	ErrRiderNotActive   = errors.New("your account can't book shifts right now")
	ErrFleetNotFound    = errors.New("fleet not found")
	ErrFleetUsesCommon  = errors.New("this fleet uses the common shifts")
)

// shiftDays is how far ahead riders see and book shifts: today and 6 more.
const shiftDays = 7

// Shift is one shift as Trdin set it. Days are ISO weekdays (1 = Monday).
// A shift whose end is not after its start ends on the next day.
type Shift struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Days           []int  `json:"days"`
	Start          string `json:"start"`
	End            string `json:"end"`
	RidersPerFleet int    `json:"riders_per_fleet"`
	On             bool   `json:"on"`
	FleetID        string `json:"fleet_id,omitempty"`
}

// ShiftInput is admin's form.
type ShiftInput struct {
	Name           string `json:"name"`
	Days           []int  `json:"days"`
	Start          string `json:"start"`
	End            string `json:"end"`
	RidersPerFleet int    `json:"riders_per_fleet"`
	On             bool   `json:"on"`
}

// ShiftFleet is a fleet as the shifts screens list it.
type ShiftFleet struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	City      string `json:"city"`
	Riders    int    `json:"riders"`
	OwnShifts bool   `json:"own_shifts"`
}

// ShiftOverview is admin's Rider shifts screen.
type ShiftOverview struct {
	Common        []Shift      `json:"common"`
	Fleets        []ShiftFleet `json:"fleets"`
	NoFleetRiders int          `json:"no_fleet_riders"`
}

// FleetShiftsAdmin is admin's view of one fleet's shifts: its own when it
// has them, else the common ones.
type FleetShiftsAdmin struct {
	Fleet  ShiftFleet `json:"fleet"`
	Shifts []Shift    `json:"shifts"`
}

// RiderShiftSlot is one shift on one day, as the rider sees it.
// State: book | booked | full | started.
type RiderShiftSlot struct {
	ShiftID    string `json:"shift_id"`
	Name       string `json:"name"`
	Start      string `json:"start"`
	End        string `json:"end"`
	State      string `json:"state"`
	PlacesLeft int    `json:"places_left"`
	CanCancel  bool   `json:"can_cancel"`
}

// ShiftDay is one day of the week ahead.
type ShiftDay[T any] struct {
	Date   string `json:"date"`
	Shifts []T    `json:"shifts"`
}

// RiderShiftWeek is the Earnings tab's SHIFTS card.
type RiderShiftWeek struct {
	HasShifts bool                       `json:"has_shifts"`
	Days      []ShiftDay[RiderShiftSlot] `json:"days"`
}

// FleetShiftSlot is one shift on one day, with who of the fleet booked it.
type FleetShiftSlot struct {
	ShiftID string         `json:"shift_id"`
	Name    string         `json:"name"`
	Start   string         `json:"start"`
	End     string         `json:"end"`
	On      bool           `json:"on"`
	Places  int            `json:"places"`
	Booked  []FleetBooking `json:"booked"`
}

// FleetBooking is a rider who booked a shift.
type FleetBooking struct {
	RiderID string `json:"rider_id"`
	Name    string `json:"name"`
}

// FleetShiftWeek is the fleet owner's view-only Shifts screen.
type FleetShiftWeek struct {
	FleetName string                     `json:"fleet_name"`
	OwnShifts bool                       `json:"own_shifts"`
	HasShifts bool                       `json:"has_shifts"`
	Days      []ShiftDay[FleetShiftSlot] `json:"days"`
}

type ShiftRepository struct {
	db *pgxpool.Pool
}

func NewShiftRepository(db *pgxpool.Pool) *ShiftRepository {
	return &ShiftRepository{db: db}
}

// WallNow is the market's wall-clock time, as every timestamp here is kept.
func (r *ShiftRepository) WallNow(ctx context.Context) (time.Time, error) {
	return wallNow(ctx, r.db)
}

type queryRowDB interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// wallNow reads localtimestamp: the wall clock every stored time uses.
func wallNow(ctx context.Context, db queryRowDB) (time.Time, error) {
	var now time.Time
	if err := db.QueryRow(ctx, `SELECT localtimestamp`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("read the time: %w", err)
	}
	return now, nil
}

// ---------------------------------------------------------------- validation

func parseClock(s string) (time.Duration, bool) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, false
	}
	return time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute, true
}

func (in *ShiftInput) clean() error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len([]rune(in.Name)) > 40 {
		return fmt.Errorf("%w: give it a name of up to 40 letters", ErrShiftInvalid)
	}
	days := []int{}
	for _, d := range in.Days {
		if d < 1 || d > 7 {
			return fmt.Errorf("%w: days are 1 (Monday) to 7 (Sunday)", ErrShiftInvalid)
		}
		if !slices.Contains(days, d) {
			days = append(days, d)
		}
	}
	if len(days) == 0 {
		return fmt.Errorf("%w: pick at least one day", ErrShiftInvalid)
	}
	sort.Ints(days)
	in.Days = days
	s, okS := parseClock(in.Start)
	e, okE := parseClock(in.End)
	if !okS || !okE {
		return fmt.Errorf("%w: times are HH:MM", ErrShiftInvalid)
	}
	if s == e {
		return fmt.Errorf("%w: the shift must end at a different time", ErrShiftInvalid)
	}
	in.Start, in.End = fmtClock(s), fmtClock(e)
	if in.RidersPerFleet < 1 || in.RidersPerFleet > 500 {
		return fmt.Errorf("%w: riders per fleet is 1 to 500", ErrShiftInvalid)
	}
	return nil
}

func fmtClock(d time.Duration) string {
	return fmt.Sprintf("%02d:%02d", int(d.Hours()), int(d.Minutes())%60)
}

// isoDay is the ISO weekday of a date: 1 = Monday … 7 = Sunday.
func isoDay(t time.Time) int {
	d := int(t.Weekday())
	if d == 0 {
		return 7
	}
	return d
}

func dayOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// span is when a shift runs on a date: start to end, past midnight if needed.
func (s Shift) span(date time.Time) (time.Time, time.Time) {
	st, _ := parseClock(s.Start)
	en, _ := parseClock(s.End)
	d := dayOnly(date)
	start, end := d.Add(st), d.Add(en)
	if !end.After(start) {
		end = end.Add(24 * time.Hour)
	}
	return start, end
}

func (s Shift) runsOn(date time.Time) bool {
	return slices.Contains(s.Days, isoDay(date))
}

// ---------------------------------------------------------------- reads

const shiftCols = `s.id, s.name, s.days, to_char(s.start_time, 'HH24:MI'), to_char(s.end_time, 'HH24:MI'),
	coalesce(s.max_partners, 0), coalesce(s.is_active, false), coalesce(s.fleet_id, '')`

func scanShifts(rows pgx.Rows) ([]Shift, error) {
	defer rows.Close()
	out := []Shift{}
	for rows.Next() {
		var s Shift
		var days []int16
		if err := rows.Scan(&s.ID, &s.Name, &days, &s.Start, &s.End, &s.RidersPerFleet, &s.On, &s.FleetID); err != nil {
			return nil, fmt.Errorf("scan shift: %w", err)
		}
		for _, d := range days {
			s.Days = append(s.Days, int(d))
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// shiftsFor lists the live shifts of a fleet ("" for the common ones).
func shiftsFor(ctx context.Context, db rowsQuerier, fleetID string) ([]Shift, error) {
	rows, err := db.Query(ctx, `SELECT `+shiftCols+` FROM delivery_shifts s
WHERE s.deleted_on IS NULL AND coalesce(s.fleet_id, '') = $1
ORDER BY s.start_time, s.name`, fleetID)
	if err != nil {
		return nil, fmt.Errorf("list shifts: %w", err)
	}
	return scanShifts(rows)
}

// rowsQuerier is a pool or a transaction.
type rowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (r *ShiftRepository) getShift(ctx context.Context, q pgx.Tx, id string, lock bool) (Shift, error) {
	sql := `SELECT ` + shiftCols + ` FROM delivery_shifts s WHERE s.id = $1 AND s.deleted_on IS NULL`
	if lock {
		sql += ` FOR UPDATE`
	}
	rows, err := q.Query(ctx, sql, id)
	if err != nil {
		return Shift{}, fmt.Errorf("read shift: %w", err)
	}
	list, err := scanShifts(rows)
	if err != nil {
		return Shift{}, err
	}
	if len(list) == 0 {
		return Shift{}, ErrShiftNotFound
	}
	return list[0], nil
}

// Overview is admin's Rider shifts screen: the common shifts, every fleet
// with which shifts it uses, and how many riders have no fleet.
func (r *ShiftRepository) Overview(ctx context.Context) (ShiftOverview, error) {
	var out ShiftOverview
	common, err := shiftsFor(ctx, r.db, "")
	if err != nil {
		return out, err
	}
	out.Common = common
	fleets, err := r.fleets(ctx, "")
	if err != nil {
		return out, err
	}
	out.Fleets = fleets
	if err := r.db.QueryRow(ctx, `SELECT count(*) FROM delivery_profiles WHERE vendor_id IS NULL AND is_active`).
		Scan(&out.NoFleetRiders); err != nil {
		return out, fmt.Errorf("count riders without a fleet: %w", err)
	}
	return out, nil
}

func (r *ShiftRepository) fleets(ctx context.Context, id string) ([]ShiftFleet, error) {
	rows, err := r.db.Query(ctx, `SELECT v.id, coalesce(v.company_name, ''), coalesce(v.city, ''),
  (SELECT count(*) FROM delivery_profiles dp WHERE dp.vendor_id = v.id AND dp.is_active)::int, v.own_shifts
FROM delivery_vendor_profiles v WHERE $1 = '' OR v.id = $1
ORDER BY v.company_name`, id)
	if err != nil {
		return nil, fmt.Errorf("list fleets: %w", err)
	}
	defer rows.Close()
	out := []ShiftFleet{}
	for rows.Next() {
		var f ShiftFleet
		if err := rows.Scan(&f.ID, &f.Name, &f.City, &f.Riders, &f.OwnShifts); err != nil {
			return nil, fmt.Errorf("scan fleet: %w", err)
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// FleetForAdmin is one fleet's shifts for admin.
func (r *ShiftRepository) FleetForAdmin(ctx context.Context, fleetID string) (FleetShiftsAdmin, error) {
	var out FleetShiftsAdmin
	list, err := r.fleets(ctx, fleetID)
	if err != nil {
		return out, err
	}
	if len(list) == 0 {
		return out, ErrFleetNotFound
	}
	out.Fleet = list[0]
	own := ""
	if out.Fleet.OwnShifts {
		own = fleetID
	}
	out.Shifts, err = shiftsFor(ctx, r.db, own)
	return out, err
}

// ---------------------------------------------------------------- admin edits

// CreateShift adds a common shift (fleetID "") or one to a fleet that has
// its own shifts.
func (r *ShiftRepository) CreateShift(ctx context.Context, adminID, fleetID string, in ShiftInput) (Shift, error) {
	if err := in.clean(); err != nil {
		return Shift{}, err
	}
	if fleetID != "" {
		var own bool
		err := r.db.QueryRow(ctx, `SELECT own_shifts FROM delivery_vendor_profiles WHERE id = $1`, fleetID).Scan(&own)
		if errors.Is(err, pgx.ErrNoRows) {
			return Shift{}, ErrFleetNotFound
		}
		if err != nil {
			return Shift{}, fmt.Errorf("read fleet: %w", err)
		}
		if !own {
			return Shift{}, ErrFleetUsesCommon
		}
	}
	id := GetIdToRecord("SHFT")
	if _, err := r.db.Exec(ctx, `INSERT INTO delivery_shifts
  (id, name, days, start_time, end_time, max_partners, is_active, fleet_id, created_by, created_on, last_updated_on)
VALUES ($1, $2, $3, $4::time, $5::time, $6, $7, nullif($8, ''), $9, localtimestamp, localtimestamp)`,
		id, in.Name, toInt16s(in.Days), in.Start, in.End, in.RidersPerFleet, in.On, fleetID, adminID); err != nil {
		return Shift{}, fmt.Errorf("add shift: %w", err)
	}
	return Shift{ID: id, Name: in.Name, Days: in.Days, Start: in.Start, End: in.End,
		RidersPerFleet: in.RidersPerFleet, On: in.On, FleetID: fleetID}, nil
}

func toInt16s(in []int) []int16 {
	out := make([]int16, len(in))
	for i, v := range in {
		out[i] = int16(v)
	}
	return out
}

// UpdateShift saves admin's changes, then cancels bookings that no longer
// fit: on a day the shift no longer runs, beyond the new number of places
// (latest bookings first), or now clashing with the rider's other shift.
func (r *ShiftRepository) UpdateShift(ctx context.Context, id string, in ShiftInput, now time.Time) (Shift, error) {
	if err := in.clean(); err != nil {
		return Shift{}, err
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return Shift{}, fmt.Errorf("edit shift: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	old, err := r.getShift(ctx, tx, id, true)
	if err != nil {
		return Shift{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE delivery_shifts SET name = $2, days = $3, start_time = $4::time, end_time = $5::time,
  max_partners = $6, is_active = $7, last_updated_on = localtimestamp WHERE id = $1`,
		id, in.Name, toInt16s(in.Days), in.Start, in.End, in.RidersPerFleet, in.On); err != nil {
		return Shift{}, fmt.Errorf("edit shift: %w", err)
	}
	updated := Shift{ID: id, Name: in.Name, Days: in.Days, Start: in.Start, End: in.End,
		RidersPerFleet: in.RidersPerFleet, On: in.On, FleetID: old.FleetID}
	if err := reconcileBookings(ctx, tx, updated, now); err != nil {
		return Shift{}, err
	}
	return updated, tx.Commit(ctx)
}

type bookingRow struct {
	id      string
	rider   string
	date    time.Time
	group   string
	created time.Time
}

func futureBookings(ctx context.Context, tx pgx.Tx, shiftID string, now time.Time) ([]bookingRow, error) {
	rows, err := tx.Query(ctx, `SELECT b.id, b.delivery_person_id, b.date, coalesce(b.fleet_id, ''), coalesce(b.created_on, localtimestamp)
FROM delivery_shift_bookings b WHERE b.shift_id = $1 AND b.status = 'booked' AND b.date >= $2::date - 1
ORDER BY b.created_on, b.id`, shiftID, now)
	if err != nil {
		return nil, fmt.Errorf("read bookings: %w", err)
	}
	defer rows.Close()
	var out []bookingRow
	for rows.Next() {
		var b bookingRow
		if err := rows.Scan(&b.id, &b.rider, &b.date, &b.group, &b.created); err != nil {
			return nil, fmt.Errorf("scan booking: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func cancelBooking(ctx context.Context, tx pgx.Tx, id, reason string) error {
	if _, err := tx.Exec(ctx, `UPDATE delivery_shift_bookings SET status = 'cancelled', cancelled_on = localtimestamp,
  cancel_reason = $2 WHERE id = $1 AND status = 'booked'`, id, reason); err != nil {
		return fmt.Errorf("cancel booking: %w", err)
	}
	return nil
}

func reconcileBookings(ctx context.Context, tx pgx.Tx, s Shift, now time.Time) error {
	list, err := futureBookings(ctx, tx, s.ID, now)
	if err != nil {
		return err
	}
	taken := map[string]int{}
	for _, b := range list {
		start, _ := s.span(b.date)
		if !start.After(now) {
			continue // already started: it stands as it was
		}
		key := b.date.Format("2006-01-02") + "|" + b.group
		switch {
		case !s.runsOn(b.date), taken[key] >= s.RidersPerFleet:
			if err := cancelBooking(ctx, tx, b.id, "shift_changed"); err != nil {
				return err
			}
			continue
		}
		clash, err := riderClash(ctx, tx, b.rider, s, b.date, b.id)
		if err != nil {
			return err
		}
		if clash {
			if err := cancelBooking(ctx, tx, b.id, "shift_changed"); err != nil {
				return err
			}
			continue
		}
		taken[key]++
	}
	return nil
}

// riderClash tells whether the rider has another booked shift that overlaps
// s on date (leaving out the booking skipID).
func riderClash(ctx context.Context, tx pgx.Tx, riderProfileID string, s Shift, date time.Time, skipID string) (bool, error) {
	rows, err := tx.Query(ctx, `SELECT b.id, b.date, `+shiftCols+` FROM delivery_shift_bookings b
JOIN delivery_shifts s ON s.id = b.shift_id
WHERE b.delivery_person_id = $1 AND b.status = 'booked' AND b.date BETWEEN $2::date - 1 AND $2::date + 1 AND b.id <> $3`,
		riderProfileID, date, skipID)
	if err != nil {
		return false, fmt.Errorf("check other shifts: %w", err)
	}
	defer rows.Close()
	start, end := s.span(date)
	for rows.Next() {
		var other Shift
		var id string
		var d time.Time
		var days []int16
		if err := rows.Scan(&id, &d, &other.ID, &other.Name, &days, &other.Start, &other.End,
			&other.RidersPerFleet, &other.On, &other.FleetID); err != nil {
			return false, fmt.Errorf("scan other shift: %w", err)
		}
		os, oe := other.span(d)
		if start.Before(oe) && os.Before(end) {
			return true, nil
		}
	}
	return false, rows.Err()
}

// DeleteShift removes a shift; bookings that haven't started are cancelled.
func (r *ShiftRepository) DeleteShift(ctx context.Context, id string, now time.Time) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("delete shift: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	s, err := r.getShift(ctx, tx, id, true)
	if err != nil {
		return err
	}
	list, err := futureBookings(ctx, tx, id, now)
	if err != nil {
		return err
	}
	for _, b := range list {
		if start, _ := s.span(b.date); start.After(now) {
			if err := cancelBooking(ctx, tx, b.id, "shift_deleted"); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE delivery_shifts SET deleted_on = localtimestamp, is_active = false,
  last_updated_on = localtimestamp WHERE id = $1`, id); err != nil {
		return fmt.Errorf("delete shift: %w", err)
	}
	return tx.Commit(ctx)
}

// SetFleetMode gives a fleet its own shifts (a copy of the common ones, with
// its riders' bookings carried over) or puts it back on the common shifts
// (bookings move to the common shift with the same times where it runs that
// day and has room; the rest are cancelled).
func (r *ShiftRepository) SetFleetMode(ctx context.Context, adminID, fleetID string, own bool, now time.Time) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("change fleet shifts: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var current bool
	err = tx.QueryRow(ctx, `SELECT own_shifts FROM delivery_vendor_profiles WHERE id = $1 FOR UPDATE`, fleetID).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrFleetNotFound
	}
	if err != nil {
		return fmt.Errorf("read fleet: %w", err)
	}
	if current == own {
		return nil
	}
	common, err := shiftsFor(ctx, tx, "")
	if err != nil {
		return err
	}
	if own {
		for _, c := range common {
			copyID := GetIdToRecord("SHFT")
			if _, err := tx.Exec(ctx, `INSERT INTO delivery_shifts
  (id, name, days, start_time, end_time, max_partners, is_active, fleet_id, created_by, created_on, last_updated_on)
VALUES ($1, $2, $3, $4::time, $5::time, $6, $7, $8, $9, localtimestamp, localtimestamp)`,
				copyID, c.Name, toInt16s(c.Days), c.Start, c.End, c.RidersPerFleet, c.On, fleetID, adminID); err != nil {
				return fmt.Errorf("copy shift: %w", err)
			}
			if err := moveBookings(ctx, tx, c.ID, copyID, fleetID); err != nil {
				return err
			}
		}
	} else {
		mine, err := shiftsFor(ctx, tx, fleetID)
		if err != nil {
			return err
		}
		for _, s := range mine {
			list, err := futureBookings(ctx, tx, s.ID, now)
			if err != nil {
				return err
			}
			for _, b := range list {
				target := ""
				for _, c := range common {
					if c.On && c.Start == s.Start && c.End == s.End && c.runsOn(b.date) {
						var n int
						if err := tx.QueryRow(ctx, `SELECT count(*) FROM delivery_shift_bookings WHERE shift_id = $1 AND date = $2
  AND status = 'booked' AND coalesce(fleet_id, '') = $3`, c.ID, b.date, fleetID).Scan(&n); err != nil {
							return fmt.Errorf("count places: %w", err)
						}
						if n < c.RidersPerFleet {
							target = c.ID
						}
						break
					}
				}
				if start, _ := s.span(b.date); target == "" && start.After(now) {
					if err := cancelBooking(ctx, tx, b.id, "fleet_changed"); err != nil {
						return err
					}
					continue
				}
				if target != "" {
					if err := moveBooking(ctx, tx, b.id, target); err != nil {
						return err
					}
				}
			}
			if _, err := tx.Exec(ctx, `UPDATE delivery_shifts SET deleted_on = localtimestamp, is_active = false,
  last_updated_on = localtimestamp WHERE id = $1`, s.ID); err != nil {
				return fmt.Errorf("remove fleet shift: %w", err)
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE delivery_vendor_profiles SET own_shifts = $2, last_updated_on = localtimestamp WHERE id = $1`,
		fleetID, own); err != nil {
		return fmt.Errorf("change fleet shifts: %w", err)
	}
	return tx.Commit(ctx)
}

// moveBookings moves a fleet's live bookings from one shift to another.
func moveBookings(ctx context.Context, tx pgx.Tx, fromShift, toShift, fleetID string) error {
	if _, err := tx.Exec(ctx, `UPDATE delivery_shift_bookings SET shift_id = $2
WHERE shift_id = $1 AND status = 'booked' AND coalesce(fleet_id, '') = $3`, fromShift, toShift, fleetID); err != nil {
		return fmt.Errorf("move bookings: %w", err)
	}
	return nil
}

func moveBooking(ctx context.Context, tx pgx.Tx, bookingID, toShift string) error {
	// A cancelled booking the rider once had on the target would block the
	// move (one row per rider, shift and day).
	if _, err := tx.Exec(ctx, `DELETE FROM delivery_shift_bookings o USING delivery_shift_bookings b
WHERE b.id = $1 AND o.shift_id = $2 AND o.delivery_person_id = b.delivery_person_id AND o.date = b.date
  AND o.status = 'cancelled'`, bookingID, toShift); err != nil {
		return fmt.Errorf("move booking: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE delivery_shift_bookings SET shift_id = $2 WHERE id = $1`, bookingID, toShift); err != nil {
		return fmt.Errorf("move booking: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------- riders

type riderShiftInfo struct {
	profileID string
	fleetID   string
	ownShifts bool
	active    bool
}

func riderInfo(ctx context.Context, db queryRowDB, riderUserID string) (riderShiftInfo, error) {
	var i riderShiftInfo
	err := db.QueryRow(ctx, `SELECT dp.id, coalesce(dp.vendor_id, ''), coalesce(v.own_shifts, false), dp.is_active
FROM delivery_profiles dp LEFT JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id
WHERE dp.user_id = $1`, riderUserID).Scan(&i.profileID, &i.fleetID, &i.ownShifts, &i.active)
	if errors.Is(err, pgx.ErrNoRows) {
		return i, ErrDeliveryProfileNotFound
	}
	if err != nil {
		return i, fmt.Errorf("read rider: %w", err)
	}
	return i, nil
}

// shiftSource is whose shifts a rider of this fleet books.
func (i riderShiftInfo) shiftSource() string {
	if i.fleetID != "" && i.ownShifts {
		return i.fleetID
	}
	return ""
}

// RiderWeek is the rider's next 7 days of shifts with places and bookings.
func (r *ShiftRepository) RiderWeek(ctx context.Context, riderUserID string, now time.Time) (RiderShiftWeek, error) {
	out := RiderShiftWeek{Days: []ShiftDay[RiderShiftSlot]{}}
	info, err := riderInfo(ctx, r.db, riderUserID)
	if err != nil {
		return out, err
	}
	shifts, err := shiftsFor(ctx, r.db, info.shiftSource())
	if err != nil {
		return out, err
	}
	today := dayOnly(now)
	last := today.AddDate(0, 0, shiftDays-1)
	counts, mine, err := r.bookingCounts(ctx, today, last, info.fleetID, info.profileID)
	if err != nil {
		return out, err
	}
	for i := 0; i < shiftDays; i++ {
		d := today.AddDate(0, 0, i)
		day := ShiftDay[RiderShiftSlot]{Date: d.Format("2006-01-02"), Shifts: []RiderShiftSlot{}}
		for _, s := range shifts {
			key := s.ID + "|" + day.Date
			booked := mine[key]
			if !s.runsOn(d) || (!s.On && !booked) {
				continue
			}
			start, _ := s.span(d)
			slot := RiderShiftSlot{ShiftID: s.ID, Name: s.Name, Start: s.Start, End: s.End,
				PlacesLeft: max(0, s.RidersPerFleet-counts[key])}
			switch {
			case booked:
				slot.State, slot.CanCancel = "booked", start.After(now)
			case !start.After(now):
				slot.State = "started"
			case slot.PlacesLeft == 0:
				slot.State = "full"
			default:
				slot.State = "book"
			}
			day.Shifts = append(day.Shifts, slot)
		}
		if len(day.Shifts) > 0 {
			out.HasShifts = true
		}
		out.Days = append(out.Days, day)
	}
	return out, nil
}

// bookingCounts counts live bookings per shift and day in one group of
// places, and which of them are the rider's.
func (r *ShiftRepository) bookingCounts(ctx context.Context, from, to time.Time, fleetID, riderProfileID string) (map[string]int, map[string]bool, error) {
	rows, err := r.db.Query(ctx, `SELECT shift_id, to_char(date, 'YYYY-MM-DD'), delivery_person_id FROM delivery_shift_bookings
WHERE status = 'booked' AND date BETWEEN $1 AND $2 AND coalesce(fleet_id, '') = $3`, from, to, fleetID)
	if err != nil {
		return nil, nil, fmt.Errorf("read bookings: %w", err)
	}
	defer rows.Close()
	counts, mine := map[string]int{}, map[string]bool{}
	for rows.Next() {
		var shift, date, rider string
		if err := rows.Scan(&shift, &date, &rider); err != nil {
			return nil, nil, fmt.Errorf("scan booking: %w", err)
		}
		counts[shift+"|"+date]++
		if rider == riderProfileID {
			mine[shift+"|"+date] = true
		}
	}
	return counts, mine, rows.Err()
}

// Book takes one of the rider's fleet's places on a shift on a date.
func (r *ShiftRepository) Book(ctx context.Context, riderUserID, shiftID, date string, now time.Time) error {
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		return fmt.Errorf("%w: date is YYYY-MM-DD", ErrShiftInvalid)
	}
	today := dayOnly(now)
	if d.Before(today) || d.After(today.AddDate(0, 0, shiftDays-1)) {
		return ErrShiftTooFar
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("book shift: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	info, err := riderInfo(ctx, tx, riderUserID)
	if err != nil {
		return err
	}
	if !info.active {
		return ErrRiderNotActive
	}
	// Locking the shift makes bookings on it take turns, so two riders can't
	// both take its last place.
	s, err := r.getShift(ctx, tx, shiftID, true)
	if err != nil {
		return err
	}
	if s.FleetID != info.shiftSource() || !s.On || !s.runsOn(d) {
		return ErrShiftNotBookable
	}
	if start, _ := s.span(d); !start.After(now) {
		return ErrShiftStarted
	}
	var already bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM delivery_shift_bookings WHERE shift_id = $1 AND date = $2
  AND delivery_person_id = $3 AND status = 'booked')`, shiftID, d, info.profileID).Scan(&already); err != nil {
		return fmt.Errorf("book shift: %w", err)
	}
	if already {
		return nil
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM delivery_shift_bookings WHERE shift_id = $1 AND date = $2
  AND status = 'booked' AND coalesce(fleet_id, '') = $3`, shiftID, d, info.fleetID).Scan(&n); err != nil {
		return fmt.Errorf("count places: %w", err)
	}
	if n >= s.RidersPerFleet {
		return ErrShiftFull
	}
	clash, err := riderClash(ctx, tx, info.profileID, s, d, "")
	if err != nil {
		return err
	}
	if clash {
		return ErrShiftOverlap
	}
	if _, err := tx.Exec(ctx, `INSERT INTO delivery_shift_bookings (id, shift_id, delivery_person_id, date, status, fleet_id, created_on)
VALUES ($1, $2, $3, $4, 'booked', nullif($5, ''), localtimestamp)
ON CONFLICT (shift_id, delivery_person_id, date) DO UPDATE SET status = 'booked', fleet_id = EXCLUDED.fleet_id,
  cancelled_on = NULL, cancel_reason = NULL, created_on = localtimestamp`,
		GetIdToRecord("SHBK"), shiftID, info.profileID, d, info.fleetID); err != nil {
		return fmt.Errorf("book shift: %w", err)
	}
	return tx.Commit(ctx)
}

// CancelBooking gives the place back, until the shift starts.
func (r *ShiftRepository) CancelBooking(ctx context.Context, riderUserID, shiftID, date string, now time.Time) error {
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		return fmt.Errorf("%w: date is YYYY-MM-DD", ErrShiftInvalid)
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("cancel booking: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	info, err := riderInfo(ctx, tx, riderUserID)
	if err != nil {
		return err
	}
	var id string
	var s Shift
	var days []int16
	err = tx.QueryRow(ctx, `SELECT b.id, `+shiftCols+` FROM delivery_shift_bookings b JOIN delivery_shifts s ON s.id = b.shift_id
WHERE b.shift_id = $1 AND b.date = $2 AND b.delivery_person_id = $3 AND b.status = 'booked'`, shiftID, d, info.profileID).
		Scan(&id, &s.ID, &s.Name, &days, &s.Start, &s.End, &s.RidersPerFleet, &s.On, &s.FleetID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotBooked
	}
	if err != nil {
		return fmt.Errorf("cancel booking: %w", err)
	}
	if start, _ := s.span(d); !start.After(now) {
		return ErrShiftStarted
	}
	if err := cancelBooking(ctx, tx, id, "rider"); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CancelRiderBookings cancels a rider's bookings that haven't started, for
// when they leave their fleet (their places belonged to it).
func CancelRiderBookings(ctx context.Context, tx pgx.Tx, riderProfileID, reason string, now time.Time) error {
	rows, err := tx.Query(ctx, `SELECT b.id, b.date, `+shiftCols+` FROM delivery_shift_bookings b JOIN delivery_shifts s ON s.id = b.shift_id
WHERE b.delivery_person_id = $1 AND b.status = 'booked' AND b.date >= $2::date - 1`, riderProfileID, now)
	if err != nil {
		return fmt.Errorf("read rider bookings: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		var d time.Time
		var s Shift
		var days []int16
		if err := rows.Scan(&id, &d, &s.ID, &s.Name, &days, &s.Start, &s.End, &s.RidersPerFleet, &s.On, &s.FleetID); err != nil {
			rows.Close()
			return fmt.Errorf("scan rider booking: %w", err)
		}
		if start, _ := s.span(d); start.After(now) {
			ids = append(ids, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read rider bookings: %w", err)
	}
	for _, id := range ids {
		if err := cancelBooking(ctx, tx, id, reason); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------- fleet owner

// FleetWeek is the fleet owner's next 7 days: each shift, its places and
// which of their riders booked it.
func (r *ShiftRepository) FleetWeek(ctx context.Context, fleetUserID string, now time.Time) (FleetShiftWeek, error) {
	out := FleetShiftWeek{Days: []ShiftDay[FleetShiftSlot]{}}
	var fleetID string
	err := r.db.QueryRow(ctx, `SELECT id, coalesce(company_name, ''), own_shifts FROM delivery_vendor_profiles WHERE user_id = $1`,
		fleetUserID).Scan(&fleetID, &out.FleetName, &out.OwnShifts)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrFleetNotFound
	}
	if err != nil {
		return out, fmt.Errorf("read fleet: %w", err)
	}
	source := ""
	if out.OwnShifts {
		source = fleetID
	}
	shifts, err := shiftsFor(ctx, r.db, source)
	if err != nil {
		return out, err
	}
	today := dayOnly(now)
	rows, err := r.db.Query(ctx, `SELECT b.shift_id, to_char(b.date, 'YYYY-MM-DD'), dp.id, dp.name
FROM delivery_shift_bookings b JOIN delivery_profiles dp ON dp.id = b.delivery_person_id
WHERE b.status = 'booked' AND b.date BETWEEN $1 AND $2 AND b.fleet_id = $3
ORDER BY b.created_on`, today, today.AddDate(0, 0, shiftDays-1), fleetID)
	if err != nil {
		return out, fmt.Errorf("read bookings: %w", err)
	}
	who := map[string][]FleetBooking{}
	for rows.Next() {
		var shift, date string
		var b FleetBooking
		if err := rows.Scan(&shift, &date, &b.RiderID, &b.Name); err != nil {
			rows.Close()
			return out, fmt.Errorf("scan booking: %w", err)
		}
		who[shift+"|"+date] = append(who[shift+"|"+date], b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("read bookings: %w", err)
	}
	for i := 0; i < shiftDays; i++ {
		d := today.AddDate(0, 0, i)
		day := ShiftDay[FleetShiftSlot]{Date: d.Format("2006-01-02"), Shifts: []FleetShiftSlot{}}
		for _, s := range shifts {
			if !s.runsOn(d) {
				continue
			}
			booked := who[s.ID+"|"+day.Date]
			if booked == nil {
				booked = []FleetBooking{}
			}
			day.Shifts = append(day.Shifts, FleetShiftSlot{ShiftID: s.ID, Name: s.Name, Start: s.Start, End: s.End,
				On: s.On, Places: s.RidersPerFleet, Booked: booked})
		}
		if len(day.Shifts) > 0 {
			out.HasShifts = true
		}
		out.Days = append(out.Days, day)
	}
	return out, nil
}
