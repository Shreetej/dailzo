package repository

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// Trdin sets common shifts; riders book them a week ahead with places per
// fleet (riders without a fleet share one set), never two at once, and can
// cancel until the shift starts. Admin edits cancel bookings that no longer
// fit; a fleet can get its own shifts and go back to the common ones.
func TestShifts(t *testing.T) {
	pool := testDB(t)
	repo := NewShiftRepository(pool)
	ctx := context.Background()

	admin, owner, ua, ub, uc := GetIdToRecord("SHUSR"), GetIdToRecord("SHUSR"), GetIdToRecord("SHUSR"), GetIdToRecord("SHUSR"), GetIdToRecord("SHUSR")
	fleet, pa, pb, pc := GetIdToRecord("SHFLT"), GetIdToRecord("SHDP"), GetIdToRecord("SHDP"), GetIdToRecord("SHDP")
	users := []string{admin, owner, ua, ub, uc}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM delivery_shift_bookings WHERE delivery_person_id = ANY($1)`, []string{pa, pb, pc})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_shifts WHERE created_by = $1 OR fleet_id = $2`, admin, fleet)
		_, _ = pool.Exec(bg, `DELETE FROM delivery_profiles WHERE id = ANY($1)`, []string{pa, pb, pc})
		_, _ = pool.Exec(bg, `DELETE FROM delivery_vendor_profiles WHERE id = $1`, fleet)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, users)
	})
	for _, u := range users {
		exec(`INSERT INTO users (id, username) VALUES ($1, $1)`, u)
	}
	exec(`INSERT INTO delivery_vendor_profiles (id, user_id, company_name, phone, city, invite_code) VALUES ($1, $2, 'Shift Fleet', '5550002', 'Mumbai', 'SH-TEST')`, fleet, owner)
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone, vendor_id) VALUES ($1, $3, 'Rider A', '1', $5), ($2, $4, 'Rider B', '2', $5)`, pa, pb, ua, ub, fleet)
	exec(`INSERT INTO delivery_profiles (id, user_id, name, phone) VALUES ($1, $2, 'Rider C', '3')`, pc, uc)

	// Thursday 3 Dec 2026, 10:00 wall clock.
	thu := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	const dThu, dFri, dSat = "2026-12-03", "2026-12-04", "2026-12-05"
	every := []int{1, 2, 3, 4, 5, 6, 7}

	// Bad forms.
	for _, bad := range []ShiftInput{
		{Name: "", Days: every, Start: "12:00", End: "15:00", RidersPerFleet: 1},
		{Name: "x", Days: nil, Start: "12:00", End: "15:00", RidersPerFleet: 1},
		{Name: "x", Days: []int{8}, Start: "12:00", End: "15:00", RidersPerFleet: 1},
		{Name: "x", Days: every, Start: "25:00", End: "15:00", RidersPerFleet: 1},
		{Name: "x", Days: every, Start: "12:00", End: "12:00", RidersPerFleet: 1},
		{Name: "x", Days: every, Start: "12:00", End: "15:00", RidersPerFleet: 0},
	} {
		if _, err := repo.CreateShift(ctx, admin, "", bad); !errors.Is(err, ErrShiftInvalid) {
			t.Errorf("bad shift %+v: %v", bad, err)
		}
	}

	// Before any shift: the fleet uses common shifts and riders see none of ours.
	ov, err := repo.Overview(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.IndexFunc(ov.Fleets, func(f ShiftFleet) bool { return f.ID == fleet }); i < 0 || ov.Fleets[i].OwnShifts || ov.Fleets[i].Riders != 2 || ov.Fleets[i].City != "Mumbai" {
		t.Errorf("fleet in overview: %+v", ov.Fleets)
	}
	if ov.NoFleetRiders < 1 {
		t.Errorf("riders without a fleet = %d", ov.NoFleetRiders)
	}

	add := func(fleetID string, in ShiftInput) Shift {
		t.Helper()
		s, err := repo.CreateShift(ctx, admin, fleetID, in)
		if err != nil {
			t.Fatalf("add %s: %v", in.Name, err)
		}
		return s
	}
	lunch := add("", ShiftInput{Name: " Lunch ", Days: []int{7, 1, 2, 3, 4, 5, 6, 1}, Start: "12:00", End: "15:00", RidersPerFleet: 2, On: true})
	if lunch.Name != "Lunch" || !slices.Equal(lunch.Days, every) {
		t.Errorf("cleaned shift: %+v", lunch)
	}
	evening := add("", ShiftInput{Name: "Evening", Days: []int{1, 2, 3, 4, 5}, Start: "18:00", End: "23:00", RidersPerFleet: 1, On: true})
	late := add("", ShiftInput{Name: "Late night", Days: []int{5, 6}, Start: "23:00", End: "02:00", RidersPerFleet: 1, On: true})
	early := add("", ShiftInput{Name: "Early", Days: []int{6}, Start: "01:00", End: "03:00", RidersPerFleet: 5, On: true})
	dinner := add("", ShiftInput{Name: "Dinner", Days: every, Start: "20:00", End: "22:00", RidersPerFleet: 5, On: true})
	breakfast := add("", ShiftInput{Name: "Breakfast", Days: every, Start: "07:00", End: "10:00", RidersPerFleet: 2, On: false})

	slot := func(user, date, shiftID string, at time.Time) (RiderShiftSlot, bool) {
		t.Helper()
		w, err := repo.RiderWeek(ctx, user, at)
		if err != nil {
			t.Fatal(err)
		}
		if len(w.Days) != 7 || w.Days[0].Date != at.Format("2006-01-02") || !w.HasShifts {
			t.Fatalf("week: %+v", w)
		}
		for _, d := range w.Days {
			if d.Date != date {
				continue
			}
			for _, s := range d.Shifts {
				if s.ShiftID == shiftID {
					return s, true
				}
			}
		}
		return RiderShiftSlot{}, false
	}

	// What riders see: off shifts and days a shift doesn't run are left out.
	if s, ok := slot(ua, dThu, lunch.ID, thu); !ok || s.State != "book" || s.PlacesLeft != 2 || s.Start != "12:00" {
		t.Errorf("lunch Thu: %+v %v", s, ok)
	}
	if _, ok := slot(ua, dThu, breakfast.ID, thu); ok {
		t.Error("an off shift shows to riders")
	}
	if _, ok := slot(ua, dSat, evening.ID, thu); ok {
		t.Error("Evening shows on Saturday")
	}

	// Booking.
	if err := repo.Book(ctx, ua, lunch.ID, dThu, thu); err != nil {
		t.Fatal(err)
	}
	if err := repo.Book(ctx, ua, lunch.ID, dThu, thu); err != nil {
		t.Errorf("booking twice should be a no-op: %v", err)
	}
	if s, _ := slot(ua, dThu, lunch.ID, thu); s.State != "booked" || !s.CanCancel || s.PlacesLeft != 1 {
		t.Errorf("after booking: %+v", s)
	}
	if s, _ := slot(ub, dThu, lunch.ID, thu); s.State != "book" || s.PlacesLeft != 1 {
		t.Errorf("fleet mate sees: %+v", s)
	}
	// Riders without a fleet have their own places.
	if s, _ := slot(uc, dThu, lunch.ID, thu); s.PlacesLeft != 2 {
		t.Errorf("rider without a fleet sees: %+v", s)
	}

	// Full: Evening has 1 place per fleet.
	if err := repo.Book(ctx, ua, evening.ID, dThu, thu); err != nil {
		t.Fatal(err)
	}
	if err := repo.Book(ctx, ub, evening.ID, dThu, thu); !errors.Is(err, ErrShiftFull) {
		t.Errorf("full shift: %v", err)
	}
	if s, _ := slot(ub, dThu, evening.ID, thu); s.State != "full" {
		t.Errorf("full shows as %+v", s)
	}
	if err := repo.Book(ctx, uc, evening.ID, dThu, thu); err != nil {
		t.Errorf("rider without a fleet can't take their own place: %v", err)
	}

	// Two at once: Dinner (8–10 PM) is inside Evening (6–11 PM).
	if err := repo.Book(ctx, ua, dinner.ID, dThu, thu); !errors.Is(err, ErrShiftOverlap) {
		t.Errorf("overlap: %v", err)
	}
	// Past midnight: Late night Fri 11 PM–2 AM runs into Early Sat 1–3 AM.
	if err := repo.Book(ctx, ub, late.ID, dFri, thu); err != nil {
		t.Fatal(err)
	}
	if err := repo.Book(ctx, ub, early.ID, dSat, thu); !errors.Is(err, ErrShiftOverlap) {
		t.Errorf("overlap past midnight: %v", err)
	}

	// Started, too far, not bookable, suspended.
	at13 := thu.Add(3 * time.Hour)
	if err := repo.Book(ctx, ub, lunch.ID, dThu, at13); !errors.Is(err, ErrShiftStarted) {
		t.Errorf("book started: %v", err)
	}
	if s, _ := slot(ub, dThu, lunch.ID, at13); s.State != "started" {
		t.Errorf("started shows as %+v", s)
	}
	if s, _ := slot(ua, dThu, lunch.ID, at13); s.State != "booked" || s.CanCancel {
		t.Errorf("booked and started: %+v", s)
	}
	if err := repo.CancelBooking(ctx, ua, lunch.ID, dThu, at13); !errors.Is(err, ErrShiftStarted) {
		t.Errorf("cancel after start: %v", err)
	}
	if err := repo.Book(ctx, ua, lunch.ID, "2026-12-10", thu); !errors.Is(err, ErrShiftTooFar) {
		t.Errorf("8th day: %v", err)
	}
	if err := repo.Book(ctx, ua, lunch.ID, "2026-12-02", thu); !errors.Is(err, ErrShiftTooFar) {
		t.Errorf("yesterday: %v", err)
	}
	if err := repo.Book(ctx, ua, evening.ID, dSat, thu); !errors.Is(err, ErrShiftNotBookable) {
		t.Errorf("day it doesn't run: %v", err)
	}
	if err := repo.Book(ctx, ua, breakfast.ID, dFri, thu); !errors.Is(err, ErrShiftNotBookable) {
		t.Errorf("off shift: %v", err)
	}
	if err := repo.Book(ctx, ua, "SHFTnope", dFri, thu); !errors.Is(err, ErrShiftNotFound) {
		t.Errorf("unknown shift: %v", err)
	}
	exec(`UPDATE delivery_profiles SET is_active = false WHERE id = $1`, pc)
	if err := repo.Book(ctx, uc, lunch.ID, dFri, thu); !errors.Is(err, ErrRiderNotActive) {
		t.Errorf("suspended rider: %v", err)
	}
	exec(`UPDATE delivery_profiles SET is_active = true WHERE id = $1`, pc)

	// Cancel, then book again.
	if err := repo.CancelBooking(ctx, ub, lunch.ID, dThu, thu); !errors.Is(err, ErrNotBooked) {
		t.Errorf("cancel what isn't booked: %v", err)
	}
	if err := repo.CancelBooking(ctx, ua, lunch.ID, dThu, thu); err != nil {
		t.Fatal(err)
	}
	if s, _ := slot(ua, dThu, lunch.ID, thu); s.State != "book" || s.PlacesLeft != 2 {
		t.Errorf("after cancel: %+v", s)
	}
	if err := repo.Book(ctx, ua, lunch.ID, dThu, thu); err != nil {
		t.Errorf("book again after cancel: %v", err)
	}

	// The fleet owner sees who booked.
	fw, err := repo.FleetWeek(ctx, owner, thu)
	if err != nil {
		t.Fatal(err)
	}
	if fw.FleetName != "Shift Fleet" || fw.OwnShifts || !fw.HasShifts || len(fw.Days) != 7 {
		t.Fatalf("fleet week: %+v", fw)
	}
	found := false
	for _, s := range fw.Days[0].Shifts {
		if s.ShiftID == lunch.ID {
			found = len(s.Booked) == 1 && s.Booked[0].Name == "Rider A" && s.Places == 2
		}
		if s.ShiftID == breakfast.ID && s.On {
			t.Error("fleet sees breakfast as on")
		}
	}
	if !found {
		t.Errorf("fleet Thursday: %+v", fw.Days[0].Shifts)
	}
	if _, err := repo.FleetWeek(ctx, ua, thu); !errors.Is(err, ErrFleetNotFound) {
		t.Errorf("not a fleet: %v", err)
	}

	// Editing: Lunch stops running on Friday and has 1 place. A and B both
	// booked Friday lunch: Friday's bookings go; Saturday keeps the first.
	if err := repo.Book(ctx, ua, lunch.ID, dFri, thu); err != nil {
		t.Fatal(err)
	}
	if err := repo.Book(ctx, ua, lunch.ID, dSat, thu); err != nil {
		t.Fatal(err)
	}
	if err := repo.Book(ctx, ub, lunch.ID, dSat, thu); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.UpdateShift(ctx, lunch.ID, ShiftInput{Name: "Lunch", Days: []int{1, 2, 3, 4, 6, 7}, Start: "12:00", End: "15:00", RidersPerFleet: 1, On: true}, thu); err != nil {
		t.Fatal(err)
	}
	status := func(profile, shiftID, date string) string {
		t.Helper()
		var s string
		if err := pool.QueryRow(ctx, `SELECT status || coalesce('/' || cancel_reason, '') FROM delivery_shift_bookings WHERE delivery_person_id = $1 AND shift_id = $2 AND date = $3`,
			profile, shiftID, date).Scan(&s); err != nil {
			return "none"
		}
		return s
	}
	if got := status(pa, lunch.ID, dFri); got != "cancelled/shift_changed" {
		t.Errorf("Friday lunch after the day went: %s", got)
	}
	if a, b := status(pa, lunch.ID, dSat), status(pb, lunch.ID, dSat); a != "booked" || b != "cancelled/shift_changed" {
		t.Errorf("Saturday lunch with 1 place: A %s, B %s", a, b)
	}
	if got := status(pa, lunch.ID, dThu); got != "booked" {
		t.Errorf("Thursday lunch: %s", got)
	}
	// An edit that leaves a booking clashing with the rider's other booking
	// cancels the edited shift's booking. An edit that changes nothing
	// cancels nothing.
	if err := repo.Book(ctx, ua, dinner.ID, dFri, thu); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.UpdateShift(ctx, evening.ID, ShiftInput{Name: "Evening", Days: []int{1, 2, 3, 4, 5}, Start: "18:00", End: "23:00", RidersPerFleet: 1, On: true}, thu); err != nil {
		t.Fatal(err)
	}
	if got := status(pa, evening.ID, dThu); got != "booked" {
		t.Errorf("unchanged edit cancelled a booking: %s", got)
	}
	exec(`INSERT INTO delivery_shift_bookings (id, shift_id, delivery_person_id, date, status, fleet_id) VALUES ($1, $2, $3, $4, 'booked', $5)`,
		GetIdToRecord("SHBK"), evening.ID, pa, dFri, fleet)
	if _, err := repo.UpdateShift(ctx, dinner.ID, ShiftInput{Name: "Dinner", Days: every, Start: "21:00", End: "22:30", RidersPerFleet: 5, On: true}, thu); err != nil {
		t.Fatal(err)
	}
	if got := status(pa, dinner.ID, dFri); got != "cancelled/shift_changed" {
		t.Errorf("dinner moved into the rider's Evening: %s", got)
	}

	// A fleet gets its own shifts: copies of the common ones, bookings moved.
	if _, err := repo.CreateShift(ctx, admin, fleet, ShiftInput{Name: "Own", Days: every, Start: "09:00", End: "11:00", RidersPerFleet: 1, On: true}); !errors.Is(err, ErrFleetUsesCommon) {
		t.Errorf("add own shift to a common fleet: %v", err)
	}
	if err := repo.SetFleetMode(ctx, admin, fleet, true, thu); err != nil {
		t.Fatal(err)
	}
	fa, err := repo.FleetForAdmin(ctx, fleet)
	if err != nil {
		t.Fatal(err)
	}
	ownLunch := ""
	for _, s := range fa.Shifts {
		if s.FleetID != fleet {
			t.Errorf("own shifts lists %+v", s)
		}
		if s.Name == "Lunch" && s.RidersPerFleet == 1 {
			ownLunch = s.ID
		}
	}
	if !fa.Fleet.OwnShifts || ownLunch == "" {
		t.Fatalf("own shifts: %+v", fa)
	}
	if s, ok := slot(ua, dThu, ownLunch, thu); !ok || s.State != "booked" {
		t.Errorf("A's lunch on the fleet's copy: %+v %v", s, ok)
	}
	if _, ok := slot(ua, dThu, lunch.ID, thu); ok {
		t.Error("the fleet's rider still sees the common lunch")
	}
	if _, ok := slot(uc, dThu, lunch.ID, thu); !ok {
		t.Error("a rider without a fleet lost the common lunch")
	}
	// Admin edits the fleet's own shifts, and common edits don't touch them.
	extra := add(fleet, ShiftInput{Name: "Fleet morning", Days: every, Start: "09:00", End: "11:00", RidersPerFleet: 3, On: true})
	if err := repo.Book(ctx, ub, extra.ID, dFri, thu); err != nil {
		t.Fatal(err)
	}
	if err := repo.Book(ctx, uc, extra.ID, dFri, thu); !errors.Is(err, ErrShiftNotBookable) {
		t.Errorf("another fleet's shift: %v", err)
	}

	// Back to common: lunch returns to the common lunch, the fleet-only shift
	// is gone and its booking cancelled.
	if err := repo.SetFleetMode(ctx, admin, fleet, false, thu); err != nil {
		t.Fatal(err)
	}
	if got := status(pa, lunch.ID, dThu); got != "booked" {
		t.Errorf("A's lunch back on the common shift: %s", got)
	}
	if got := status(pb, extra.ID, dFri); got != "cancelled/fleet_changed" {
		t.Errorf("fleet-only shift booking: %s", got)
	}
	if fa, _ := repo.FleetForAdmin(ctx, fleet); fa.Fleet.OwnShifts || slices.ContainsFunc(fa.Shifts, func(s Shift) bool { return s.FleetID != "" }) {
		t.Errorf("back on common: %+v", fa)
	}

	// Deleting cancels bookings that haven't started.
	if err := repo.DeleteShift(ctx, late.ID, thu); err != nil {
		t.Fatal(err)
	}
	if got := status(pb, late.ID, dFri); got != "cancelled/shift_deleted" {
		t.Errorf("deleted shift's booking: %s", got)
	}
	if _, ok := slot(ub, dFri, late.ID, thu); ok {
		t.Error("deleted shift still shows")
	}
	if err := repo.DeleteShift(ctx, late.ID, thu); !errors.Is(err, ErrShiftNotFound) {
		t.Errorf("delete twice: %v", err)
	}

	// Leaving the fleet frees the rider's places.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := CancelRiderBookings(ctx, tx, pa, "left_fleet", thu); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if got := status(pa, lunch.ID, dSat); got != "cancelled/left_fleet" {
		t.Errorf("after leaving the fleet: %s", got)
	}
}
