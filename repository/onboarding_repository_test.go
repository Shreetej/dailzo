package repository

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestClassifyOnboarding(t *testing.T) {
	signed := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	approvedOn := time.Date(2026, 10, 5, 9, 0, 0, 0, time.UTC)
	rejectedOn := time.Date(2026, 10, 7, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		f           onbFacts
		stage, step string
		since       time.Time
		listed      bool
	}{
		{"signed up, no form", onbFacts{UserType: "restaurant", UserOn: signed},
			OnbNoForm, OnbNoForm, signed, true},
		{"form waiting for Trdin", onbFacts{UserType: "grocery", UserOn: signed, RegStatus: "submitted", RegOn: &approvedOn},
			"", "", time.Time{}, false},
		{"profile waiting for Trdin", onbFacts{UserType: "delivery_vendor", UserOn: signed, ProfileID: "F1", PendingApproval: true},
			"", "", time.Time{}, false},
		{"turned down", onbFacts{UserType: "delivery_vendor", UserOn: signed, RegStatus: "rejected", RegOn: &approvedOn, RejectedOn: &rejectedOn},
			OnbTurnedDown, OnbTurnedDown, rejectedOn, true},
		{"approved, no store yet", onbFacts{UserType: "restaurant", UserOn: signed, RegStatus: "approved", RegOn: &approvedOn},
			OnbNotSetUp, "no_store", approvedOn, true},
		{"restaurant with no dishes", onbFacts{UserType: "restaurant", UserOn: signed, RegStatus: "approved", RegOn: &approvedOn, ProfileID: "R1", ProfileKYC: "verified"},
			OnbNotSetUp, "no_dishes", approvedOn, true},
		{"grocery with no items", onbFacts{UserType: "grocery", UserOn: signed, ProfileID: "G1", ProfileKYC: "verified", ProfileOn: &approvedOn},
			OnbNotSetUp, "no_items", approvedOn, true},
		{"fleet with no riders", onbFacts{UserType: "delivery_vendor", UserOn: signed, RegStatus: "approved", RegOn: &approvedOn, ProfileID: "F1"},
			OnbNotSetUp, "no_riders", approvedOn, true},
		{"rider never online", onbFacts{UserType: "delivery_partner", UserOn: signed, ProfileID: "D1", ProfileKYC: "verified"},
			OnbNotSetUp, "never_online", signed, true},
		{"working rider", onbFacts{UserType: "delivery_partner", UserOn: signed, ProfileID: "D1", ProfileKYC: "verified", Work: 3},
			"", "", time.Time{}, false},
		{"working restaurant", onbFacts{UserType: "restaurant", UserOn: signed, RegStatus: "approved", ProfileID: "R1", Work: 12},
			"", "", time.Time{}, false},
	}
	for _, c := range cases {
		stage, step, since, listed := classifyOnboarding(c.f)
		if stage != c.stage || step != c.step || listed != c.listed || !since.Equal(c.since) {
			t.Errorf("%s: got (%q, %q, %v, %v), want (%q, %q, %v, %v)",
				c.name, stage, step, since, listed, c.stage, c.step, c.since, c.listed)
		}
	}
}

// The page lists real partners who haven't finished, and calls and reminders
// are recorded only when they're real.
func TestOnboardingBoard(t *testing.T) {
	pool := testDB(t)
	repo := NewOnboardingRepository(pool)
	ctx := context.Background()
	admin := seedTestUser(t, pool)
	customer := seedTestUser(t, pool)
	grocer := seedTestUser(t, pool)
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, `DELETE FROM onboarding_contacts WHERE user_id = ANY($1)`, []string{grocer, customer}); err != nil {
			t.Errorf("cleanup contacts: %v", err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM vendor_registrations WHERE user_id = $1`, grocer); err != nil {
			t.Errorf("cleanup registration: %v", err)
		}
	})
	// A grocer who signed up 9 days ago and never sent the form.
	if _, err := pool.Exec(ctx, `UPDATE users SET user_type = 'grocery', mobileno = '966500000001',
		created_on = localtimestamp - interval '9 days' WHERE id = $1`, grocer); err != nil {
		t.Fatalf("make grocer: %v", err)
	}

	find := func() *OnbPartner {
		t.Helper()
		b, err := repo.Board(ctx)
		if err != nil {
			t.Fatalf("Board: %v", err)
		}
		for i := range b.Partners {
			if b.Partners[i].UserID == grocer {
				return &b.Partners[i]
			}
			if b.Partners[i].UserID == customer {
				t.Errorf("a customer is listed")
			}
		}
		return nil
	}
	p := find()
	if p == nil {
		t.Fatal("the grocer isn't listed")
	}
	if p.Kind != "grocery" || p.Stage != OnbNoForm || p.StuckDays != 9 || p.LastCall != nil || p.LastReminder != "" {
		t.Fatalf("grocer = %+v", *p)
	}

	// Calls: only to partners, only with a known outcome.
	if err := repo.RecordCall(ctx, admin, customer, "will_finish", ""); !errors.Is(err, ErrOnbNotPartner) {
		t.Errorf("call a customer: err = %v", err)
	}
	if err := repo.RecordCall(ctx, admin, grocer, "made_up", ""); !errors.Is(err, ErrOnbBadInput) {
		t.Errorf("unknown outcome: err = %v", err)
	}
	if err := repo.RecordCall(ctx, admin, grocer, "needs_help", "  Can't find the form  "); err != nil {
		t.Fatalf("RecordCall: %v", err)
	}

	// Reminders: nothing is recorded when the email fails or the subject
	// could carry extra mail headers.
	var sent []string
	ok := func(to, subject, body string) error { sent = append(sent, to+"|"+subject); return nil }
	broken := func(string, string, string) error { return errors.New("smtp down") }
	if err := repo.Remind(ctx, admin, grocer, "Hi\r\nBcc: x@y.z", "body", ok); !errors.Is(err, ErrOnbBadInput) {
		t.Errorf("header in subject: err = %v", err)
	}
	if err := repo.Remind(ctx, admin, grocer, "Finish joining", "Please send the form", broken); err == nil {
		t.Error("a failed email was reported as sent")
	}
	if p := find(); p.LastReminder != "" {
		t.Errorf("a failed email was recorded: %+v", *p)
	}
	if err := repo.Remind(ctx, admin, grocer, "Finish joining", "Please send the form", ok); err != nil {
		t.Fatalf("Remind: %v", err)
	}
	if err := repo.Remind(ctx, admin, grocer, "Again", "Again", ok); !errors.Is(err, ErrOnbRemindedRecently) {
		t.Errorf("second reminder: err = %v", err)
	}
	if len(sent) != 1 || sent[0] != grocer+"@test.local|Finish joining" {
		t.Errorf("sent = %v", sent)
	}

	p = find()
	if p.LastCall == nil || p.LastCall.Outcome != "needs_help" || p.LastCall.Note != "Can't find the form" || p.LastReminder == "" {
		t.Errorf("after contact = %+v (call %+v)", *p, p.LastCall)
	}
	b, err := repo.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if b.ContactedWeek < 1 {
		t.Errorf("contacted this week = %d", b.ContactedWeek)
	}

	// Taking a partner off the list: only with a known reason, "other"
	// needs a note, and only partners.
	if err := repo.TakeOff(ctx, admin, grocer, "bored", ""); !errors.Is(err, ErrOnbBadInput) {
		t.Errorf("unknown reason: err = %v", err)
	}
	if err := repo.TakeOff(ctx, admin, grocer, "other", "  "); !errors.Is(err, ErrOnbBadInput) {
		t.Errorf("other with no note: err = %v", err)
	}
	if err := repo.TakeOff(ctx, admin, customer, "not_interested", ""); !errors.Is(err, ErrOnbNotPartner) {
		t.Errorf("take off a customer: err = %v", err)
	}
	allBefore := b.Counts["all"]
	for range 2 { // the second changes nothing
		if err := repo.TakeOff(ctx, admin, grocer, "not_interested", "Opening a shop elsewhere"); err != nil {
			t.Fatalf("TakeOff: %v", err)
		}
	}
	var offRows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM onboarding_contacts WHERE user_id = $1 AND kind = 'taken_off'`, grocer).Scan(&offRows); err != nil {
		t.Fatal(err)
	}
	if offRows != 1 {
		t.Errorf("taken off twice: %d rows", offRows)
	}
	b, err = repo.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p = find()
	if p.Stage != OnbTakenOff || p.TakenOff == nil || p.TakenOff.Reason != "not_interested" ||
		p.TakenOff.Note != "Opening a shop elsewhere" || p.Step != OnbNoForm {
		t.Errorf("after taking off = %+v (%+v)", *p, p.TakenOff)
	}
	if b.Counts["all"] != allBefore-1 || b.Counts[OnbTakenOff] < 1 {
		t.Errorf("counts after taking off = %v (all was %d)", b.Counts, allBefore)
	}
	// Nobody who said no gets reminders, even after the 12 hours.
	if _, err := pool.Exec(ctx, `UPDATE onboarding_contacts SET created_on = created_on - interval '1 day'
		WHERE user_id = $1 AND kind = 'reminder'`, grocer); err != nil {
		t.Fatal(err)
	}
	if err := repo.Remind(ctx, admin, grocer, "Finish joining", "Please", ok); !errors.Is(err, ErrOnbIsTakenOff) {
		t.Errorf("remind someone taken off: err = %v", err)
	}

	// Put back: on the list again and reminders allowed.
	if err := repo.PutBack(ctx, admin, grocer); err != nil {
		t.Fatalf("PutBack: %v", err)
	}
	if p := find(); p.Stage != OnbNoForm || p.TakenOff != nil {
		t.Errorf("after putting back = %+v", *p)
	}
	if err := repo.Remind(ctx, admin, grocer, "Finish joining", "Please", ok); err != nil {
		t.Errorf("remind after putting back: %v", err)
	}

	// Taken off, then they move on a step: back on the list by themselves.
	if err := repo.TakeOff(ctx, admin, grocer, "unreachable", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO vendor_registrations (user_id, user_type, payload, status, created_on, last_updated_on)
		VALUES ($1, 'grocery', '{"store_name":"Test Grocer"}', 'approved', localtimestamp, localtimestamp + interval '1 minute')`, grocer); err != nil {
		t.Fatalf("approve grocer: %v", err)
	}
	if p := find(); p.Stage != OnbNotSetUp || p.TakenOff != nil {
		t.Errorf("after moving on = %+v", *p)
	}
	off, err := takenOff(ctx, pool, grocer)
	if err != nil || off {
		t.Errorf("takenOff after moving on = %v, %v", off, err)
	}
}
