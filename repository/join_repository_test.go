package repository

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"dailzo/pkg/storage"

	"github.com/jackc/pgx/v5/pgxpool"
)

// fakeFiles stands in for the object store: key → content type.
type fakeFiles map[string]string

func (f fakeFiles) Stat(_ context.Context, key string) (*storage.Object, error) {
	if ct, ok := f[key]; ok {
		return &storage.Object{ContentType: ct}, nil
	}
	return nil, storage.ErrNotFound
}

// seedPartner makes a partner account of the given kind and removes it, and
// everything its sign-up made, afterwards.
func seedPartner(t *testing.T, pool *pgxpool.Pool, userType string) string {
	t.Helper()
	ctx := context.Background()
	id := GetIdToRecord("TESTUSR")
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, username, email, password, user_type, created_on, last_updated_on)
		VALUES ($1, $1, $2, 'x', $3, localtimestamp, localtimestamp)`, id, id+"@test.local", userType); err != nil {
		t.Fatalf("seed partner: %v", err)
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM approvals WHERE entity_id IN (SELECT id FROM restaurants WHERE created_by = $1
			   UNION ALL SELECT id FROM grocery_profiles WHERE user_id = $1
			   UNION ALL SELECT id FROM delivery_vendor_profiles WHERE user_id = $1)`,
			`DELETE FROM vendor_outlets WHERE restaurant_id IN (SELECT id FROM restaurants WHERE created_by = $1
			   UNION ALL SELECT id FROM grocery_profiles WHERE user_id = $1)`,
			`DELETE FROM restaurant_registrations WHERE user_id = $1`,
			`DELETE FROM restaurants WHERE created_by = $1`,
			`DELETE FROM grocery_profiles WHERE user_id = $1`,
			`DELETE FROM delivery_profiles WHERE user_id = $1`,
			`DELETE FROM delivery_vendor_profiles WHERE user_id = $1`,
			`DELETE FROM vendor_registrations WHERE user_id = $1`,
			`DELETE FROM join_drafts WHERE user_id = $1`,
			`DELETE FROM users WHERE id = $1`,
		} {
			if _, err := pool.Exec(ctx, q, id); err != nil {
				t.Errorf("cleanup %q: %v", q, err)
			}
		}
	})
	return id
}

func saveStep(t *testing.T, r *JoinRepository, uid, role, step string, v map[string]any) *JoinResult {
	t.Helper()
	res, err := r.Save(context.Background(), uid, role, step, v)
	if err != nil {
		t.Fatalf("save %s: %v", step, err)
	}
	return res
}

func doc(file string, extra map[string]any) map[string]any {
	m := map[string]any{"file": file, "name": "photo.jpg"}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestJoinRestaurantFromStepsToFix(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	uid := seedPartner(t, pool, "restaurant")
	files := fakeFiles{}
	r := NewJoinRepository(pool, files)
	r.now = func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }

	// About you: wrong answers are refused by field and the step isn't done.
	res := saveStep(t, r, uid, "restaurant", "about", map[string]any{
		"full_name": "Faisal", "mobile": "11 234 5678", "id_number": "1012345671", "junk": "ignored"})
	for _, k := range []string{"full_name", "mobile", "id_number"} {
		if _, ok := res.Problems[k]; !ok {
			t.Errorf("about: %s should be refused, problems %v", k, res.Problems)
		}
	}
	if slices.Contains(res.Draft.StepsDone, "about") || res.Draft.Data["junk"] != nil {
		t.Fatalf("about: done %v, junk kept %v", res.Draft.StepsDone, res.Draft.Data["junk"])
	}
	res = saveStep(t, r, uid, "restaurant", "about", map[string]any{
		"full_name": "Faisal  Al-Harbi", "mobile": "055 123 4567", "id_number": "1012345672"})
	if len(res.Problems) > 0 || res.Draft.Data["mobile"] != "+966551234567" || res.Draft.Data["full_name"] != "Faisal Al-Harbi" {
		t.Fatalf("about: problems %v, data %v", res.Problems, res.Draft.Data)
	}

	res = saveStep(t, r, uid, "restaurant", "business", map[string]any{
		"business_name": "Saffron House", "cuisines": []any{"indian", "pakistani"}, "order_phone": "11 234 5678",
		"prep_time": "15-25", "cover": "/api/v1/media/product/someoneelse/x.jpg"})
	if _, ok := res.Problems["cover"]; !ok || len(res.Problems) != 1 {
		t.Fatalf("business: another account's photo should be the only problem: %v", res.Problems)
	}
	res = saveStep(t, r, uid, "restaurant", "business", map[string]any{"cover": nil})
	if len(res.Problems) > 0 {
		t.Fatalf("business: %v", res.Problems)
	}

	res = saveStep(t, r, uid, "restaurant", "location", map[string]any{
		"short_address": "rrrd2929", "building_no": "2929", "district": "Al Olaya",
		"street": "Prince Mohammed bin Abdulaziz Rd", "lat": 24.6911, "lng": 46.6852, "opens": "11:00", "closes": "23:30"})
	if len(res.Problems) > 0 || res.Draft.Data["short_address"] != "RRRD2929" || res.Draft.Data["city"] != "riyadh" {
		t.Fatalf("location: %v %v", res.Problems, res.Draft.Data)
	}

	key := func(n string) string { return "kyc/" + uid + "/" + n + ".jpg" }
	res = saveStep(t, r, uid, "restaurant", "documents", map[string]any{
		"iban": "SA03 8000 0000 6080 1016 7519", "account_name": "Saffron House Trading Est.",
		"docs": map[string]any{
			"cr":     doc(key("cr"), map[string]any{"number": "1010987654"}),
			"vat":    map[string]any{"registered": false},
			"balady": doc("", map[string]any{"number": "41029384756", "expiry": "2026-12-01"}),
		}})
	if _, ok := res.Problems["docs.balady.expiry"]; !ok {
		t.Errorf("documents: a run-out licence should be refused: %v", res.Problems)
	}
	for _, m := range []string{"docs.balady.file", "docs.owner_id.file", "docs.iban_letter.file"} {
		if !slices.Contains(res.Missing, m) {
			t.Errorf("documents: %s should be missing: %v", m, res.Missing)
		}
	}

	// Sending now lists what's left.
	sent, err := r.Submit(ctx, uid, "restaurant")
	if !errors.Is(err, ErrJoinNotReady) || !slices.Contains(sent.Missing, "docs.balady.file") ||
		!slices.Contains(sent.Missing, "step.documents") {
		t.Fatalf("early send: %v, missing %v", err, sent)
	}

	res = saveStep(t, r, uid, "restaurant", "documents", map[string]any{"docs": map[string]any{
		"balady":      doc(key("balady"), map[string]any{"expiry": "2027-08-18"}),
		"owner_id":    doc(key("id"), nil),
		"iban_letter": doc(key("letter"), nil),
	}})
	if len(res.Problems) > 0 || len(res.Missing) > 0 || !slices.Contains(res.Draft.StepsDone, "documents") {
		t.Fatalf("documents: %v %v %v", res.Problems, res.Missing, res.Draft.StepsDone)
	}

	// A document that never reached the store stops the send.
	for _, n := range []string{"cr", "balady", "id"} {
		files[key(n)] = "image/jpeg"
	}
	if sent, err := r.Submit(ctx, uid, "restaurant"); !errors.Is(err, ErrJoinNotReady) || sent.Problems["docs.iban_letter.file"].En == "" {
		t.Fatalf("send with a lost file: %v %v", err, sent)
	}
	files[key("letter")] = "application/pdf"

	sent, err = r.Submit(ctx, uid, "restaurant")
	if err != nil || sent.Draft.Status != "submitted" {
		t.Fatalf("send: %v %+v", err, sent)
	}
	var restID, cuisines, kyc, account string
	var lat float64
	if err := pool.QueryRow(ctx, `SELECT r.id, r.cuisines, r.kyc_status, r.latitude, rr.payload->>'account_status'
		FROM restaurants r JOIN restaurant_registrations rr ON rr.id = r.id AND rr.user_id = $1
		WHERE r.created_by = $1`, uid).Scan(&restID, &cuisines, &kyc, &lat, &account); err != nil {
		t.Fatalf("restaurant made: %v", err)
	}
	if cuisines != "Indian, Pakistani" || kyc != "pending" || lat != 24.6911 || account != "pending" {
		t.Errorf("restaurant: %q %q %v %q", cuisines, kyc, lat, account)
	}
	var pin string
	if err := pool.QueryRow(ctx, `SELECT address->>'latitude' FROM vendor_outlets WHERE restaurant_id = $1`, restID).Scan(&pin); err != nil || pin != "24.691100" {
		t.Errorf("outlet pin %q: %v", pin, err)
	}
	var approvalID string
	if err := pool.QueryRow(ctx, `SELECT id FROM approvals WHERE entity_id = $1 AND status = 'pending'`, restID).Scan(&approvalID); err != nil {
		t.Fatalf("approval queued: %v", err)
	}

	// Sent: no more changes.
	if _, err := r.Save(ctx, uid, "restaurant", "about", map[string]any{"full_name": "Someone Else"}); !errors.Is(err, ErrJoinLocked) {
		t.Errorf("change after sending: %v", err)
	}

	// Trdin's view: the answers and the documents' keys.
	app, err := r.Application(ctx, approvalID)
	if err != nil || app.Role != "restaurant" || app.Files["cr"] != key("cr") || app.Data["business_name"] != "Saffron House" {
		t.Fatalf("application: %v %+v", err, app)
	}

	// Trdin asks for one fix.
	if _, err := r.AskFix(ctx, approvalID, "documents", "no", "ADMIN"); !errors.Is(err, ErrFixNote) {
		t.Errorf("fix without a note: %v", err)
	}
	if _, err := r.AskFix(ctx, approvalID, "payment", "The CR photo is cut off", "ADMIN"); !errors.Is(err, ErrJoinStep) {
		t.Errorf("fix of no step: %v", err)
	}
	if fix, err := r.AskFix(ctx, approvalID, "documents", "The CR photo is cut off at the bottom.", "ADMIN"); err != nil || fix.Email == "" || fix.Role != "restaurant" {
		t.Fatalf("ask fix: %v", err)
	}
	d, err := r.Draft(ctx, uid, "restaurant")
	if err != nil || d.Status != "needs_fix" || d.Fix == nil || d.Fix.Step != "documents" || slices.Contains(d.StepsDone, "documents") {
		t.Fatalf("after fix asked: %v %+v", err, d)
	}
	if sent, err := r.Submit(ctx, uid, "restaurant"); !errors.Is(err, ErrJoinNotReady) || !slices.Contains(sent.Missing, "step.documents") {
		t.Fatalf("sent without going through the step to fix: %v %+v", err, sent)
	}

	// Fixed and sent again: the same restaurant, queued again.
	files[key("cr2")] = "image/png"
	saveStep(t, r, uid, "restaurant", "documents", map[string]any{"docs": map[string]any{"cr": doc(key("cr2"), nil)}})
	if _, err := r.Submit(ctx, uid, "restaurant"); err != nil {
		t.Fatalf("send again: %v", err)
	}
	var n, pending int
	if err := pool.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE a.status = 'pending')
		FROM restaurants r JOIN approvals a ON a.entity_id = r.id WHERE r.created_by = $1`, uid).Scan(&n, &pending); err != nil {
		t.Fatal(err)
	}
	var restaurants int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM restaurants WHERE created_by = $1`, uid).Scan(&restaurants); err != nil {
		t.Fatal(err)
	}
	if restaurants != 1 || pending != 1 || n != 2 {
		t.Errorf("after sending again: %d restaurants, %d approvals, %d pending", restaurants, n, pending)
	}
	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM vendor_registrations WHERE user_id = $1`, uid).Scan(&status); err != nil || status != "submitted" {
		t.Errorf("registration %q: %v", status, err)
	}
}

func TestJoinRiderAndFleet(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	files := fakeFiles{}
	r := NewJoinRepository(pool, files)
	r.now = func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }

	// A fleet joins.
	fleetUser := seedPartner(t, pool, "delivery_vendor")
	fk := func(n string) string {
		k := "kyc/" + fleetUser + "/" + n + ".pdf"
		files[k] = "application/pdf"
		return k
	}
	res := saveStep(t, r, fleetUser, "delivery_vendor", "company", map[string]any{
		"company_name": "Riyadh Express Logistics Co.", "full_name": "Omar Al-Qahtani", "id_number": "1012345672",
		"mobile": "50 111 2233", "office_address": "Al Malaz, King Abdullah Rd"})
	if len(res.Problems) > 0 {
		t.Fatalf("company: %v", res.Problems)
	}
	res = saveStep(t, r, fleetUser, "delivery_vendor", "documents", map[string]any{
		"iban": "SA0380000000608010167519", "account_name": "Riyadh Express Logistics Co.",
		"docs": map[string]any{
			"cr":          doc(fk("cr"), map[string]any{"number": "1010555123"}),
			"vat":         doc(fk("vat"), map[string]any{"number": "310987654300003"}),
			"owner_id":    doc(fk("id"), nil),
			"iban_letter": doc(fk("letter"), nil),
		}})
	if len(res.Problems) > 0 || len(res.Missing) > 0 {
		t.Fatalf("fleet documents: %v %v", res.Problems, res.Missing)
	}
	if _, err := r.Submit(ctx, fleetUser, "delivery_vendor"); err != nil {
		t.Fatalf("fleet send: %v", err)
	}
	var fleetID, invite, iban, vat string
	if err := pool.QueryRow(ctx, `SELECT id, invite_code, bank_details->>'iban', kyc_documents->'vat'->>'number'
		FROM delivery_vendor_profiles WHERE user_id = $1`, fleetUser).Scan(&fleetID, &invite, &iban, &vat); err != nil {
		t.Fatalf("fleet made: %v", err)
	}
	if iban != "SA0380000000608010167519" || vat != "310987654300003" || invite == "" {
		t.Errorf("fleet: %q %q %q", iban, vat, invite)
	}

	// A rider can't join a fleet that isn't approved yet.
	rider := seedPartner(t, pool, "delivery_partner")
	res = saveStep(t, r, rider, "delivery_partner", "about", map[string]any{
		"full_name": "Salman Rahman", "mobile": "56 987 6543", "id_number": "2234567897", "invite_code": invite})
	if _, ok := res.Problems["invite_code"]; !ok {
		t.Fatalf("unapproved fleet's code accepted: %v", res.Problems)
	}
	if _, err := pool.Exec(ctx, `UPDATE delivery_vendor_profiles SET is_active = true WHERE id = $1`, fleetID); err != nil {
		t.Fatal(err)
	}
	res = saveStep(t, r, rider, "delivery_partner", "about", map[string]any{"invite_code": invite, "id_number": "1012345672"})
	if len(res.Problems) > 0 || res.Draft.Data["fleet_name"] != "Riyadh Express Logistics Co." {
		t.Fatalf("rider about: %v %v", res.Problems, res.Draft.Data)
	}
	rk := func(n string) string { k := "kyc/" + rider + "/" + n + ".jpg"; files[k] = "image/jpeg"; return k }
	// Right answers but a document not attached: the step isn't done.
	res = saveStep(t, r, rider, "delivery_partner", "vehicle", map[string]any{
		"vehicle_type": "motorbike", "plate_number": "abc 1234", "docs": map[string]any{
			"istimara":        doc("", map[string]any{"expiry": "2027-05-01"}),
			"driving_licence": doc(rk("lic"), map[string]any{"number": "1012345672", "expiry": "2029-03-02"}),
			"owner_id":        doc(rk("id"), nil),
		}})
	if len(res.Problems) > 0 || !slices.Equal(res.Missing, []string{"docs.istimara.file"}) || slices.Contains(res.Draft.StepsDone, "vehicle") {
		t.Fatalf("rider vehicle without istimara: %v %v %v", res.Problems, res.Missing, res.Draft.StepsDone)
	}
	res = saveStep(t, r, rider, "delivery_partner", "vehicle", map[string]any{
		"vehicle_type": "motorbike", "plate_number": "abc 1234", "docs": map[string]any{
			"istimara":        doc(rk("ist"), map[string]any{"expiry": "2027-05-01"}),
			"driving_licence": doc(rk("lic"), map[string]any{"number": "1012345672", "expiry": "2029-03-02"}),
			"owner_id":        doc(rk("id"), nil),
		}})
	if len(res.Problems) > 0 || len(res.Missing) > 0 {
		t.Fatalf("rider vehicle: %v %v", res.Problems, res.Missing)
	}
	if _, err := r.Submit(ctx, rider, "delivery_partner"); !errors.Is(err, ErrJoinNotReady) {
		t.Fatalf("rider sent without bank: %v", err)
	}
	saveStep(t, r, rider, "delivery_partner", "bank", map[string]any{"iban": "SA0380000000608010167519", "account_name": "Salman Rahman"})
	if _, err := r.Submit(ctx, rider, "delivery_partner"); err != nil {
		t.Fatalf("rider send: %v", err)
	}
	var vendor, plate, riderIBAN, kyc string
	if err := pool.QueryRow(ctx, `SELECT vendor_id, vehicle_number, bank_details->>'iban', kyc_status FROM delivery_profiles
		WHERE user_id = $1`, rider).Scan(&vendor, &plate, &riderIBAN, &kyc); err != nil {
		t.Fatalf("rider made: %v", err)
	}
	if vendor != fleetID || plate != "ABC 1234" || riderIBAN != "SA0380000000608010167519" || kyc != "pending" {
		t.Errorf("rider: %q %q %q %q", vendor, plate, riderIBAN, kyc)
	}
}

func TestJoinGroceryChoices(t *testing.T) {
	pool := testDB(t)
	uid := seedPartner(t, pool, "grocery")
	r := NewJoinRepository(pool, fakeFiles{})
	res := saveStep(t, r, uid, "grocery", "business", map[string]any{
		"business_name": "Al Noor Mini Market", "store_type": "kirana", "store_size": "small",
		"order_phone": "11 456 7890", "delivers": true, "service_area": "3km", "card_payments": true})
	if _, ok := res.Problems["store_type"]; !ok || len(res.Problems) != 1 {
		t.Fatalf("an Indian store type in Saudi should be refused alone: %v", res.Problems)
	}
	res = saveStep(t, r, uid, "grocery", "business", map[string]any{"store_type": "baqala"})
	if len(res.Problems) > 0 {
		t.Fatalf("grocery business: %v", res.Problems)
	}
	// Onboarding names the first step they haven't finished.
	board, err := NewOnboardingRepository(pool).Board(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range board.Partners {
		if p.UserID == uid {
			found = true
			if p.Step != "at_about" || p.Name != "Al Noor Mini Market" {
				t.Errorf("onboarding: step %q, name %q", p.Step, p.Name)
			}
		}
	}
	if !found {
		t.Error("grocery part-way through joining isn't on Onboarding")
	}
	if _, err := r.Save(context.Background(), uid, "grocery", "vehicle", nil); !errors.Is(err, ErrJoinStep) {
		t.Errorf("a rider's step for a grocery: %v", err)
	}
	if _, err := r.Save(context.Background(), uid, "customer", "about", nil); !errors.Is(err, ErrJoinRole) {
		t.Errorf("a customer joining: %v", err)
	}
}
