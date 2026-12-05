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

	"dailzo/pkg/market"
	"dailzo/pkg/storage"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Partners join in short steps (see canvas p15). What they fill in is kept in
// join_drafts after every step, checked against their country's rules
// (pkg/market). Sending it creates or updates the same records the old
// one-page forms did: the store, fleet or rider profile, the
// vendor_registrations row the app reads its status from, and the approvals
// row Trdin reviews (riders are reviewed by their fleet instead).

var (
	ErrJoinRole     = errors.New("this account doesn't join as a partner")
	ErrJoinStep     = errors.New("no such step")
	ErrJoinLocked   = errors.New("the sign-up has been sent and can't be changed now")
	ErrJoinNotReady = errors.New("some steps aren't finished")
)

// JoinProblems are the answers that were refused, by field: a field key,
// or docs.<code>.number / .expiry / .file.
type JoinProblems map[string]market.Text

// JoinFiles is where uploaded documents are kept (the object store).
type JoinFiles interface {
	Stat(ctx context.Context, key string) (*storage.Object, error)
}

type JoinRepository struct {
	db    *pgxpool.Pool
	files JoinFiles // nil when object storage isn't set up: sending is refused
	now   func() time.Time
}

func NewJoinRepository(db *pgxpool.Pool, files JoinFiles) *JoinRepository {
	return &JoinRepository{db: db, files: files, now: time.Now}
}

// JoinSteps are each kind of partner's steps, in order. The review step
// before sending is the app's; it has nothing of its own to save.
var JoinSteps = map[string][]string{
	"restaurant":       {"about", "business", "location", "documents"},
	"grocery":          {"about", "business", "location", "documents"},
	"delivery_partner": {"about", "vehicle", "bank"},
	"delivery_vendor":  {"company", "documents"},
}

// JoinFix is what Trdin asked the partner to change.
type JoinFix struct {
	Step string `json:"step"`
	Note string `json:"note"`
	On   string `json:"on"`
}

// JoinDraft is a partner's sign-up as the app shows it.
type JoinDraft struct {
	Role      string         `json:"role"`
	Country   string         `json:"country"`
	Steps     []string       `json:"steps"`
	StepsDone []string       `json:"steps_done"`
	Data      map[string]any `json:"data"`
	Email     string         `json:"email"`
	// Status: draft (not sent) | submitted | needs_fix | rejected | approved.
	Status    string   `json:"status"`
	Fix       *JoinFix `json:"fix,omitempty"`
	Note      string   `json:"note,omitempty"` // why it was turned down
	SentOn    string   `json:"sent_on,omitempty"`
	UpdatedOn string   `json:"updated_on,omitempty"`
}

// Missing lists the documents not added yet, as docs.<code>.file keys.
type JoinResult struct {
	Draft    *JoinDraft   `json:"draft"`
	Problems JoinProblems `json:"problems"`
	Missing  []string     `json:"missing"`
}

func joinRole(userType string) error {
	if _, ok := JoinSteps[userType]; !ok {
		return ErrJoinRole
	}
	return nil
}

// ---------- reading ----------

type joinRow struct {
	data      map[string]any
	stepsDone []string
	country   string
	updated   *time.Time
	exists    bool
}

func (r *JoinRepository) loadDraft(ctx context.Context, q rowQuerier, userID string, lock bool) (joinRow, error) {
	var row joinRow
	var raw []byte
	sql := `SELECT data, steps_done, country, last_updated_on FROM join_drafts WHERE user_id = $1`
	if lock {
		sql += ` FOR UPDATE`
	}
	err := q.QueryRow(ctx, sql, userID).Scan(&raw, &row.stepsDone, &row.country, &row.updated)
	if errors.Is(err, pgx.ErrNoRows) {
		return joinRow{data: map[string]any{}, stepsDone: []string{}}, nil
	}
	if err != nil {
		return row, fmt.Errorf("join draft: %w", err)
	}
	row.exists = true
	if err := json.Unmarshal(raw, &row.data); err != nil {
		return row, fmt.Errorf("join draft: %w", err)
	}
	if row.data == nil {
		row.data = map[string]any{}
	}
	return row, nil
}

type joinStatus struct {
	status, note string
	fix          *JoinFix
	sent         *time.Time
}

func (r *JoinRepository) loadStatus(ctx context.Context, q rowQuerier, userID string) (joinStatus, error) {
	var s joinStatus
	var fixStep, fixNote *string
	var fixOn *time.Time
	err := q.QueryRow(ctx, `SELECT v.status, v.fix_step, v.fix_note, v.fix_on, v.last_updated_on,
		  coalesce((SELECT a.notes FROM approvals a
		    WHERE a.status = 'rejected' AND a.entity_id IN (
		      SELECT id FROM restaurants WHERE created_by = v.user_id
		      UNION ALL SELECT id FROM grocery_profiles WHERE user_id = v.user_id
		      UNION ALL SELECT id FROM delivery_vendor_profiles WHERE user_id = v.user_id)
		    ORDER BY a.reviewed_at DESC NULLS LAST LIMIT 1), '')
		FROM vendor_registrations v WHERE v.user_id = $1`, userID).
		Scan(&s.status, &fixStep, &fixNote, &fixOn, &s.sent, &s.note)
	if errors.Is(err, pgx.ErrNoRows) {
		return joinStatus{status: "draft"}, nil
	}
	if err != nil {
		return s, fmt.Errorf("join status: %w", err)
	}
	switch s.status {
	case "submitted", "pending":
		s.status = "submitted"
	case "needs_fix":
		f := &JoinFix{}
		if fixStep != nil {
			f.Step = *fixStep
		}
		if fixNote != nil {
			f.Note = *fixNote
		}
		if fixOn != nil {
			f.On = fixOn.Format(wallLayout)
		}
		s.fix = f
	case "approved", "rejected":
	default:
		s.status = "draft"
	}
	if s.status != "rejected" {
		s.note = ""
	}
	return s, nil
}

func lockedStatus(s string) bool { return s == "submitted" || s == "approved" }

// Draft returns what the partner has filled in so far, with their name and
// mobile from the account when they haven't been typed yet.
func (r *JoinRepository) Draft(ctx context.Context, userID, userType string) (*JoinDraft, error) {
	if err := joinRole(userType); err != nil {
		return nil, err
	}
	row, err := r.loadDraft(ctx, r.db, userID, false)
	if err != nil {
		return nil, err
	}
	st, err := r.loadStatus(ctx, r.db, userID)
	if err != nil {
		return nil, err
	}
	return r.view(ctx, userID, userType, row, st)
}

func (r *JoinRepository) view(ctx context.Context, userID, userType string, row joinRow, st joinStatus) (*JoinDraft, error) {
	var email, first, last, mobile string
	if err := r.db.QueryRow(ctx, `SELECT coalesce(email, ''), coalesce(first_name, ''), coalesce(last_name, ''),
		coalesce(mobileno, '') FROM users WHERE id = $1`, userID).Scan(&email, &first, &last, &mobile); err != nil {
		return nil, fmt.Errorf("join draft account: %w", err)
	}
	data := row.data
	if _, ok := data["full_name"]; !ok {
		if n := strings.TrimSpace(first + " " + last); n != "" {
			data["full_name"] = n
		}
	}
	if _, ok := data["mobile"]; !ok && mobile != "" {
		data["mobile"] = mobile
	}
	country := row.country
	if country == "" {
		country = market.Live().Code
	}
	d := &JoinDraft{
		Role: userType, Country: country, Steps: JoinSteps[userType], StepsDone: row.stepsDone,
		Data: data, Email: email, Status: st.status, Fix: st.fix, Note: st.note,
	}
	if d.StepsDone == nil {
		d.StepsDone = []string{}
	}
	if row.updated != nil {
		d.UpdatedOn = row.updated.Format(wallLayout)
	}
	if st.sent != nil && st.status != "draft" {
		d.SentOn = st.sent.Format(wallLayout)
	}
	return d, nil
}

// ---------- saving a step ----------

// Save keeps one step's answers. Every answer is kept, even a refused one,
// so the partner sees what they typed; the step only counts as done once
// nothing in it is refused. Documents not added yet don't stop the step
// (they're listed as missing) but sending waits for them.
func (r *JoinRepository) Save(ctx context.Context, userID, userType, step string, values map[string]any) (*JoinResult, error) {
	if err := joinRole(userType); err != nil {
		return nil, err
	}
	if !slices.Contains(JoinSteps[userType], step) {
		return nil, ErrJoinStep
	}
	c := market.Live()
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("join save: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `INSERT INTO join_drafts (user_id, user_type, country) VALUES ($1, $2, $3)
		ON CONFLICT (user_id) DO NOTHING`, userID, userType, c.Code); err != nil {
		return nil, fmt.Errorf("join save: %w", err)
	}
	row, err := r.loadDraft(ctx, tx, userID, true)
	if err != nil {
		return nil, err
	}
	st, err := r.loadStatus(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	if lockedStatus(st.status) {
		return nil, ErrJoinLocked
	}

	mergeStep(c, userType, step, row.data, values)
	k := r.check(ctx, tx, c, userID, userType, row.data)
	if err := k.run(step); err != nil {
		return nil, err
	}
	k.keepClean()
	row.stepsDone = slices.DeleteFunc(row.stepsDone, func(s string) bool { return s == step })
	// A step is done only when every answer is right and every required
	// document is attached.
	if len(k.problems) == 0 && len(k.missing) == 0 {
		row.stepsDone = append(row.stepsDone, step)
	}
	raw, err := json.Marshal(row.data)
	if err != nil {
		return nil, fmt.Errorf("join save: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE join_drafts SET data = $2, steps_done = $3, user_type = $4,
		last_updated_on = localtimestamp WHERE user_id = $1`, userID, raw, row.stepsDone, userType); err != nil {
		return nil, fmt.Errorf("join save: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("join save: %w", err)
	}
	row, err = r.loadDraft(ctx, r.db, userID, false)
	if err != nil {
		return nil, err
	}
	d, err := r.view(ctx, userID, userType, row, st)
	if err != nil {
		return nil, err
	}
	return &JoinResult{Draft: d, Problems: k.problems, Missing: k.missing}, nil
}

// stepKeys are the answers a step may change; anything else sent is ignored.
func stepKeys(c *market.Country, role, step string) (keys []string, docs []string) {
	switch step {
	case "about":
		keys = []string{"full_name", "mobile", "id_number"}
		if role == "delivery_partner" {
			keys = append(keys, "invite_code", "city")
		}
	case "company":
		keys = []string{"company_name", "full_name", "id_number", "mobile", "office_address", "city"}
	case "business":
		keys = []string{"business_name", "order_phone", "cover"}
		if role == "restaurant" {
			keys = append(keys, "cuisines", "prep_time")
		} else {
			keys = append(keys, "store_type", "store_size", "delivers", "service_area", "card_payments")
		}
	case "location":
		keys = []string{"city", "lat", "lng", "opens", "closes"}
		for _, f := range c.Address {
			keys = append(keys, f.Key)
		}
	case "vehicle":
		keys = []string{"vehicle_type", "plate_number"}
		for _, d := range c.DocsFor(role) {
			docs = append(docs, d.Code)
		}
	case "documents":
		keys = []string{"iban", "account_name"}
		for _, d := range c.DocsFor(role) {
			docs = append(docs, d.Code)
		}
		if c.PaidByTrdin[role] {
			docs = append(docs, c.IBANLetter.Code)
		}
	case "bank":
		keys = []string{"iban", "account_name"}
	}
	return keys, docs
}

const joinMaxText = 300

// tidy keeps only plain answers of a sane size.
func tidy(v any) (any, bool) {
	switch x := v.(type) {
	case string:
		x = strings.TrimSpace(x)
		if len([]rune(x)) > joinMaxText {
			x = string([]rune(x)[:joinMaxText])
		}
		return x, true
	case bool, float64:
		return x, true
	case []any:
		out := []any{}
		for _, e := range x {
			if s, ok := e.(string); ok && len(out) < 10 {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out, true
	case nil:
		return nil, true
	}
	return nil, false
}

func mergeStep(c *market.Country, role, step string, data, values map[string]any) {
	keys, docs := stepKeys(c, role, step)
	for _, k := range keys {
		if v, ok := values[k]; ok {
			if t, ok := tidy(v); ok {
				if t == nil {
					delete(data, k)
				} else {
					data[k] = t
				}
			}
		}
	}
	if len(docs) == 0 {
		return
	}
	inDocs, _ := values["docs"].(map[string]any)
	stored, _ := data["docs"].(map[string]any)
	if stored == nil {
		stored = map[string]any{}
	}
	for _, code := range docs {
		in, ok := inDocs[code].(map[string]any)
		if !ok {
			continue
		}
		cur, _ := stored[code].(map[string]any)
		if cur == nil {
			cur = map[string]any{}
		}
		for _, k := range []string{"number", "expiry", "file", "name", "registered"} {
			if v, ok := in[k]; ok {
				if t, ok := tidy(v); ok {
					if t == nil {
						delete(cur, k)
					} else {
						cur[k] = t
					}
				}
			}
		}
		stored[code] = cur
	}
	data["docs"] = stored
}

// ---------- checking ----------

// joinQuerier is a pool or a transaction.
type joinQuerier interface {
	rowQuerier
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type joinCheck struct {
	ctx      context.Context
	q        joinQuerier
	c        *market.Country
	userID   string
	role     string
	data     map[string]any
	clean    map[string]any
	problems JoinProblems
	missing  []string
	today    time.Time
	options  map[string]map[string]string
}

func (r *JoinRepository) check(ctx context.Context, q joinQuerier, c *market.Country, userID, role string, data map[string]any) *joinCheck {
	return &joinCheck{ctx: ctx, q: q, c: c, userID: userID, role: role, data: data,
		clean: map[string]any{}, problems: JoinProblems{}, missing: []string{}, today: r.now(),
		options: map[string]map[string]string{}}
}

func (k *joinCheck) str(key string) string {
	s, _ := k.data[key].(string)
	return strings.TrimSpace(s)
}

func (k *joinCheck) refuse(key string, p *market.Text) { k.problems[key] = *p }

// field checks one typed answer against its rule.
func (k *joinCheck) field(f market.Field, required bool) {
	v := k.str(f.Key)
	if v == "" {
		if required {
			k.refuse(f.Key, market.Required())
		}
		return
	}
	clean, p := market.Check(f.Format, v)
	if p != nil {
		k.refuse(f.Key, p)
		return
	}
	k.clean[f.Key] = clean
}

func (k *joinCheck) text(key, format string) {
	k.field(market.Field{Key: key, Format: format}, true)
}

// optionList is a kind's choices in the live country, code → English label.
func (k *joinCheck) optionList(kind string) (map[string]string, error) {
	if m, ok := k.options[kind]; ok {
		return m, nil
	}
	rows, err := k.q.Query(k.ctx, `SELECT DISTINCT ON (code) code, label, is_active FROM option_items
		WHERE set_kind = $1 AND (country IS NULL OR country = $2)
		ORDER BY code, (country IS NULL)`, kind, k.c.Code)
	if err != nil {
		return nil, fmt.Errorf("join options %s: %w", kind, err)
	}
	defer rows.Close()
	m := map[string]string{}
	for rows.Next() {
		var code, label string
		var active bool
		if err := rows.Scan(&code, &label, &active); err != nil {
			return nil, fmt.Errorf("join options %s: %w", kind, err)
		}
		if active {
			m[code] = label
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("join options %s: %w", kind, err)
	}
	k.options[kind] = m
	return m, nil
}

var msgPick = market.Text{En: "Pick one of the choices.", Ar: "اختر أحد الخيارات."}

func (k *joinCheck) option(key, kind string) error {
	v := k.str(key)
	if v == "" {
		k.refuse(key, market.Required())
		return nil
	}
	list, err := k.optionList(kind)
	if err != nil {
		return err
	}
	if _, ok := list[v]; !ok {
		k.refuse(key, &msgPick)
		return nil
	}
	k.clean[key] = v
	return nil
}

func (k *joinCheck) city() {
	v := k.str("city")
	if v == "" && len(k.c.Cities) == 1 {
		v = k.c.Cities[0].Code
	}
	if _, ok := k.c.City(v); !ok {
		k.refuse("city", &msgPick)
		return
	}
	k.clean["city"] = v
}

func (k *joinCheck) location() {
	for _, f := range k.c.Address {
		k.field(f, f.Required)
	}
	k.city()
	lat, okLat := k.data["lat"].(float64)
	lng, okLng := k.data["lng"].(float64)
	if !okLat || !okLng || math.Abs(lat) > 90 || math.Abs(lng) > 180 || (lat == 0 && lng == 0) {
		k.refuse("lat", &market.Text{En: "Put the pin on your shop's door.", Ar: "ضع الدبوس على باب محلك."})
	} else {
		k.clean["lat"], k.clean["lng"] = lat, lng
	}
	for _, key := range []string{"opens", "closes"} {
		v := k.str(key)
		if !hhmm.MatchString(v) {
			k.refuse(key, &market.Text{En: "Pick a time.", Ar: "اختر الوقت."})
			continue
		}
		k.clean[key] = v
	}
	if o, c := k.str("opens"), k.str("closes"); o != "" && o == c {
		k.refuse("closes", &market.Text{En: "Closing time must differ from opening time.", Ar: "يجب أن يختلف وقت الإغلاق عن وقت الفتح."})
	}
}

var msgCover = market.Text{En: "Add the photo again.", Ar: "أضف الصورة مرة أخرى."}

func (k *joinCheck) business() error {
	k.text("business_name", "place")
	k.field(k.c.OrderPhone, true)
	if cover := k.str("cover"); cover != "" {
		if !strings.HasPrefix(cover, "/api/v1/media/product/"+k.userID+"/") || strings.Contains(cover, "..") {
			k.refuse("cover", &msgCover)
		} else {
			k.clean["cover"] = cover
		}
	}
	if k.role == "restaurant" {
		list, err := k.optionList("cuisine")
		if err != nil {
			return err
		}
		picked, _ := k.data["cuisines"].([]any)
		var codes []string
		for _, p := range picked {
			if s, _ := p.(string); s != "" && !slices.Contains(codes, s) {
				if _, ok := list[s]; !ok {
					k.refuse("cuisines", &msgPick)
					return nil
				}
				codes = append(codes, s)
			}
		}
		if len(codes) == 0 || len(codes) > 3 {
			k.refuse("cuisines", &market.Text{En: "Pick 1 to 3 kinds of food.", Ar: "اختر من 1 إلى 3 أنواع طعام."})
		} else {
			k.clean["cuisines"] = codes
		}
		return k.option("prep_time", "prep_time")
	}
	if err := k.option("store_type", "store_type"); err != nil {
		return err
	}
	if err := k.option("store_size", "store_size"); err != nil {
		return err
	}
	delivers, ok := k.data["delivers"].(bool)
	if !ok {
		delivers = true
	}
	k.clean["delivers"] = delivers
	if delivers {
		if err := k.option("service_area", "service_area"); err != nil {
			return err
		}
	}
	card, _ := k.data["card_payments"].(bool)
	k.clean["card_payments"] = card
	return nil
}

var (
	msgFile     = market.Text{En: "Add this document.", Ar: "أضف هذا المستند."}
	msgFileGone = market.Text{En: "This didn't upload. Add it again.", Ar: "لم يُرفع هذا الملف. أضفه مرة أخرى."}
)

func (k *joinCheck) docData(code string) map[string]any {
	docs, _ := k.data["docs"].(map[string]any)
	d, _ := docs[code].(map[string]any)
	if d == nil {
		d = map[string]any{}
	}
	return d
}

// ownFile reports whether key is one of this partner's own uploads.
func (k *joinCheck) ownFile(key string) bool {
	return strings.HasPrefix(key, "kyc/"+k.userID+"/") && !strings.Contains(key, "..") && strings.Count(key, "/") == 2
}

func (k *joinCheck) doc(d market.Doc) {
	in := k.docData(d.Code)
	out := map[string]any{}
	base := "docs." + d.Code
	if d.Toggle != nil {
		on, ok := in["registered"].(bool)
		if !ok {
			on = true
		}
		out["registered"] = on
		if !on {
			k.cleanDoc(d.Code, out)
			return
		}
	}
	if d.Number != nil {
		v, _ := in["number"].(string)
		if strings.TrimSpace(v) == "" {
			k.refuse(base+".number", market.Required())
		} else if clean, p := market.Check(d.Number.Format, v); p != nil {
			k.refuse(base+".number", p)
		} else {
			out["number"] = clean
		}
	}
	if d.NumberFrom != "" {
		if v, ok := k.clean[d.NumberFrom]; ok {
			out["number"] = v
		} else if v := k.str(d.NumberFrom); v != "" {
			out["number"] = v
		}
	}
	if d.Expiry {
		v, _ := in["expiry"].(string)
		if strings.TrimSpace(v) == "" {
			k.refuse(base+".expiry", market.Required())
		} else if clean, p := market.Expiry(v, k.today); p != nil {
			k.refuse(base+".expiry", p)
		} else {
			out["expiry"] = clean
		}
	}
	file, _ := in["file"].(string)
	switch {
	case file == "":
		k.missing = append(k.missing, base+".file")
	case !k.ownFile(file):
		k.refuse(base+".file", &msgFileGone)
	default:
		out["file"] = file
		if name, _ := in["name"].(string); name != "" {
			out["name"] = name
		}
	}
	k.cleanDoc(d.Code, out)
}

func (k *joinCheck) cleanDoc(code string, out map[string]any) {
	docs, _ := k.clean["docs"].(map[string]any)
	if docs == nil {
		docs = map[string]any{}
		k.clean["docs"] = docs
	}
	docs[code] = out
}

func (k *joinCheck) bank() {
	k.field(k.c.IBAN, true)
	k.text("account_name", "place")
}

// inviteFleet finds the active fleet a rider's invite code belongs to.
func (k *joinCheck) inviteFleet() error {
	code := strings.ToUpper(k.str("invite_code"))
	if code == "" {
		k.refuse("invite_code", market.Required())
		return nil
	}
	var id, name string
	err := k.q.QueryRow(k.ctx, `SELECT id, coalesce(company_name, '') FROM delivery_vendor_profiles
		WHERE upper(invite_code) = $1 AND is_active`, code).Scan(&id, &name)
	if errors.Is(err, pgx.ErrNoRows) {
		k.refuse("invite_code", &market.Text{En: "No fleet has this code. Check it with your fleet.", Ar: "لا يوجد أسطول بهذا الرمز. تأكد منه مع أسطولك."})
		return nil
	}
	if err != nil {
		return fmt.Errorf("join invite code: %w", err)
	}
	k.clean["invite_code"] = code
	k.clean["fleet_id"] = id
	k.clean["fleet_name"] = name
	return nil
}

// run checks one step.
func (k *joinCheck) run(step string) error {
	switch step {
	case "about":
		k.text("full_name", "name")
		k.field(k.c.Mobile, true)
		k.field(k.c.ID, true)
		if k.role == "delivery_partner" {
			k.city()
			return k.inviteFleet()
		}
	case "company":
		k.text("company_name", "place")
		k.text("full_name", "name")
		k.field(k.c.ID, true)
		k.field(k.c.Mobile, true)
		k.text("office_address", "place")
		k.city()
	case "business":
		return k.business()
	case "location":
		k.location()
	case "vehicle":
		if err := k.option("vehicle_type", "vehicle"); err != nil {
			return err
		}
		k.field(k.c.Plate, true)
		k.field(k.c.ID, true) // the ID document carries this number
		delete(k.problems, k.c.ID.Key)
		for _, d := range k.c.DocsFor(k.role) {
			k.doc(d)
		}
	case "documents":
		k.field(k.c.ID, true)
		delete(k.problems, k.c.ID.Key)
		for _, d := range k.c.DocsFor(k.role) {
			k.doc(d)
		}
		k.bank()
		if k.c.PaidByTrdin[k.role] {
			k.doc(k.c.IBANLetter)
		}
	case "bank":
		k.bank()
	default:
		return ErrJoinStep
	}
	return nil
}

// keepClean writes the accepted answers back in their kept form.
func (k *joinCheck) keepClean() {
	for key, v := range k.clean {
		if key == "docs" {
			stored, _ := k.data["docs"].(map[string]any)
			if stored == nil {
				stored = map[string]any{}
			}
			for code, doc := range v.(map[string]any) {
				cur, _ := stored[code].(map[string]any)
				if cur == nil {
					cur = map[string]any{}
				}
				for f, val := range doc.(map[string]any) {
					cur[f] = val
				}
				stored[code] = cur
			}
			k.data["docs"] = stored
			continue
		}
		k.data[key] = v
	}
}

// ---------- sending ----------

// Submit checks every step and every document, then sends the sign-up:
// to Trdin for stores and fleets, to the fleet for riders.
func (r *JoinRepository) Submit(ctx context.Context, userID, userType string) (*JoinResult, error) {
	if err := joinRole(userType); err != nil {
		return nil, err
	}
	c := market.Live()
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("join send: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	row, err := r.loadDraft(ctx, tx, userID, true)
	if err != nil {
		return nil, err
	}
	st, err := r.loadStatus(ctx, tx, userID)
	if err != nil {
		return nil, err
	}
	if lockedStatus(st.status) {
		return nil, ErrJoinLocked
	}
	k := r.check(ctx, tx, c, userID, userType, row.data)
	for _, step := range JoinSteps[userType] {
		if err := k.run(step); err != nil {
			return nil, err
		}
		// A step Trdin asked to fix must be gone through again.
		if !slices.Contains(row.stepsDone, step) {
			k.missing = append(k.missing, "step."+step)
		}
	}
	if len(k.problems) == 0 && len(k.missing) == 0 {
		if err := r.checkFiles(ctx, k); err != nil {
			return nil, err
		}
	}
	if len(k.problems) > 0 || len(k.missing) > 0 || !row.exists {
		d, err := r.view(ctx, userID, userType, row, st)
		if err != nil {
			return nil, err
		}
		return &JoinResult{Draft: d, Problems: k.problems, Missing: k.missing}, ErrJoinNotReady
	}
	k.keepClean()
	app := joinApp{c: c, userID: userID, role: userType, data: row.data, now: r.now()}
	if err := app.load(ctx, tx); err != nil {
		return nil, err
	}
	if err := app.apply(ctx, tx); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(row.data)
	if err != nil {
		return nil, fmt.Errorf("join send: %w", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE join_drafts SET data = $2, last_updated_on = localtimestamp WHERE user_id = $1`,
		userID, raw); err != nil {
		return nil, fmt.Errorf("join send: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("join send: %w", err)
	}
	d, err := r.Draft(ctx, userID, userType)
	if err != nil {
		return nil, err
	}
	return &JoinResult{Draft: d, Problems: JoinProblems{}, Missing: []string{}}, nil
}

// checkFiles makes sure each document really reached the store and is a
// picture or a PDF.
func (r *JoinRepository) checkFiles(ctx context.Context, k *joinCheck) error {
	docs, _ := k.clean["docs"].(map[string]any)
	for code, d := range docs {
		file, _ := d.(map[string]any)["file"].(string)
		if file == "" {
			continue
		}
		key := "docs." + code + ".file"
		if r.files == nil {
			return errors.New("join send: document storage isn't set up")
		}
		obj, err := r.files.Stat(ctx, file)
		if errors.Is(err, storage.ErrNotFound) {
			k.refuse(key, &msgFileGone)
			continue
		}
		if err != nil {
			return fmt.Errorf("join send: %w", err)
		}
		if !strings.HasPrefix(obj.ContentType, "image/") && obj.ContentType != "application/pdf" {
			k.refuse(key, &msgFileGone)
		}
	}
	return nil
}
