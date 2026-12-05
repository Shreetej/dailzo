package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dailzo/pkg/market"

	"github.com/jackc/pgx/v5"
)

// joinApp turns a checked sign-up into the records the rest of Trdin reads.
// Sending again (after Trdin asked for a fix, or turned it down) updates
// the same records and queues them for review again.
type joinApp struct {
	c      *market.Country
	userID string
	role   string
	data   map[string]any
	now    time.Time
	email  string
}

func (a *joinApp) s(key string) string {
	v, _ := a.data[key].(string)
	return strings.TrimSpace(v)
}

func (a *joinApp) f(key string) float64 {
	v, _ := a.data[key].(float64)
	return v
}

func (a *joinApp) load(ctx context.Context, tx pgx.Tx) error {
	if err := tx.QueryRow(ctx, `SELECT coalesce(email, '') FROM users WHERE id = $1`, a.userID).Scan(&a.email); err != nil {
		return fmt.Errorf("join send account: %w", err)
	}
	return nil
}

func (a *joinApp) cityName() string {
	if o, ok := a.c.City(a.s("city")); ok {
		return o.Name.En
	}
	return a.s("city")
}

// address is the shop's address on one line, as riders and admin read it.
func (a *joinApp) address() string {
	parts := []string{}
	if s := strings.TrimSpace(a.s("building_no") + " " + a.s("street")); s != "" {
		parts = append(parts, s)
	}
	for _, s := range []string{a.s("district"), a.cityName()} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	line := strings.Join(parts, ", ")
	if sa := a.s("short_address"); sa != "" {
		line += " (" + sa + ")"
	}
	return line
}

func (a *joinApp) docs() ([]byte, error) {
	docs, _ := a.data["docs"].(map[string]any)
	if docs == nil {
		docs = map[string]any{}
	}
	b, err := json.Marshal(docs)
	if err != nil {
		return nil, fmt.Errorf("join send documents: %w", err)
	}
	return b, nil
}

// bank keeps the IBAN also as account_number, which the business profile
// and payouts read.
func (a *joinApp) bank() ([]byte, error) {
	m := map[string]string{
		"iban":           a.s("iban"),
		"account_number": a.s("iban"),
		"account_name":   a.s("account_name"),
		"bank_name":      "",
	}
	if docs, ok := a.data["docs"].(map[string]any); ok {
		if l, ok := docs[a.c.IBANLetter.Code].(map[string]any); ok {
			if f, _ := l["file"].(string); f != "" {
				m["letter"] = f
			}
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("join send bank: %w", err)
	}
	return b, nil
}

func (a *joinApp) docNumber(code string) string {
	docs, _ := a.data["docs"].(map[string]any)
	d, _ := docs[code].(map[string]any)
	n, _ := d["number"].(string)
	return n
}

// labels turns option codes into their English names, which the stores'
// pages show (e.g. "Indian, Pakistani").
func (a *joinApp) labels(ctx context.Context, tx pgx.Tx, kind string, codes []string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (code) code, label FROM option_items
		WHERE set_kind = $1 AND code = ANY($2) AND (country IS NULL OR country = $3)
		ORDER BY code, (country IS NULL)`, kind, codes, a.c.Code)
	if err != nil {
		return nil, fmt.Errorf("join send %s: %w", kind, err)
	}
	defer rows.Close()
	byCode := map[string]string{}
	for rows.Next() {
		var c, l string
		if err := rows.Scan(&c, &l); err != nil {
			return nil, fmt.Errorf("join send %s: %w", kind, err)
		}
		byCode[c] = l
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("join send %s: %w", kind, err)
	}
	out := make([]string, 0, len(codes))
	for _, c := range codes {
		if l, ok := byCode[c]; ok {
			out = append(out, l)
		}
	}
	return out, nil
}

func (a *joinApp) label(ctx context.Context, tx pgx.Tx, kind, code string) (string, error) {
	if code == "" {
		return "", nil
	}
	l, err := a.labels(ctx, tx, kind, []string{code})
	if err != nil || len(l) == 0 {
		return code, err
	}
	return l[0], nil
}

func (a *joinApp) codes(key string) []string {
	var out []string
	switch v := a.data[key].(type) {
	case []any:
		for _, e := range v {
			if s, _ := e.(string); s != "" {
				out = append(out, s)
			}
		}
	case []string:
		out = v
	}
	return out
}

func (a *joinApp) apply(ctx context.Context, tx pgx.Tx) error {
	var (
		entityType, entityID, name string
		err                        error
	)
	switch a.role {
	case "restaurant":
		entityType, name = "restaurant", a.s("business_name")
		entityID, err = a.restaurant(ctx, tx)
	case "grocery":
		entityType, name = "grocery", a.s("business_name")
		entityID, err = a.grocery(ctx, tx)
	case "delivery_vendor":
		entityType, name = "delivery_vendor", a.s("company_name")
		entityID, err = a.fleet(ctx, tx)
	case "delivery_partner":
		name = a.s("full_name")
		err = a.rider(ctx, tx)
	default:
		return ErrJoinRole
	}
	if err != nil {
		return err
	}
	if entityType != "" {
		if err := a.queue(ctx, tx, entityType, entityID); err != nil {
			return err
		}
	}
	return a.registration(ctx, tx, name)
}

// queue puts the partner in Trdin's approvals, unless they're already there.
func (a *joinApp) queue(ctx context.Context, tx pgx.Tx, entityType, entityID string) error {
	var waiting bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM approvals WHERE entity_id = $1 AND status = 'pending')`,
		entityID).Scan(&waiting); err != nil {
		return fmt.Errorf("join send approval: %w", err)
	}
	if waiting {
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO approvals (id, entity_type, entity_id, status, submitted_at, created_on, last_updated_on)
		VALUES ($1, $2, $3, 'pending', $4, $4, $4)`, GetIdToRecord("APRV"), entityType, entityID, a.now); err != nil {
		return fmt.Errorf("join send approval: %w", err)
	}
	return nil
}

// registration is the row the app reads its status from. The old keys
// (first_name, mobile_no, ...) are kept for the screens that still read them.
func (a *joinApp) registration(ctx context.Context, tx pgx.Tx, name string) error {
	payload := map[string]any{
		"user_type":   a.role,
		"first_name":  a.s("full_name"),
		"mobile_no":   a.s("mobile"),
		"email":       a.email,
		"city":        a.cityName(),
		"country":     a.c.Code,
		"application": a.data,
	}
	switch a.role {
	case "restaurant":
		payload["restaurant_name"] = name
	case "grocery":
		payload["store_name"] = name
	case "delivery_vendor":
		payload["company_name"] = name
	}
	if a.role == "restaurant" || a.role == "grocery" {
		payload["address"] = a.address()
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("join send registration: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO vendor_registrations (user_id, user_type, payload, status, created_on, last_updated_on, country)
		VALUES ($1, $2, $3, 'submitted', $4, $4, $5)
		ON CONFLICT (user_id) DO UPDATE SET user_type = EXCLUDED.user_type, payload = EXCLUDED.payload,
		  status = 'submitted', last_updated_on = EXCLUDED.last_updated_on, country = EXCLUDED.country,
		  fix_step = NULL, fix_note = NULL, fix_on = NULL`,
		a.userID, a.role, raw, a.now, a.c.Code); err != nil {
		return fmt.Errorf("join send registration: %w", err)
	}
	return nil
}

func (a *joinApp) existing(ctx context.Context, tx pgx.Tx, sql string) (string, error) {
	var id string
	err := tx.QueryRow(ctx, sql, a.userID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("join send: %w", err)
	}
	return id, nil
}

func (a *joinApp) restaurant(ctx context.Context, tx pgx.Tx) (string, error) {
	docs, err := a.docs()
	if err != nil {
		return "", err
	}
	bank, err := a.bank()
	if err != nil {
		return "", err
	}
	cuisines, err := a.labels(ctx, tx, "cuisine", a.codes("cuisines"))
	if err != nil {
		return "", err
	}
	prep := a.s("prep_time")
	id, err := a.existing(ctx, tx, `SELECT id FROM restaurants WHERE created_by = $1 ORDER BY created_on LIMIT 1`)
	if err != nil {
		return "", err
	}
	args := []any{a.s("business_name"), a.address(), a.s("order_phone"), a.email, bank, docs,
		strings.Join(cuisines, ", "), prep, a.s("opens"), a.s("closes"), a.s("district"), a.s("cover"),
		a.c.Code, a.f("lat"), a.f("lng"), a.now, a.userID}
	if id == "" {
		id = GetIdToRecord("REST")
		_, err = tx.Exec(ctx, `INSERT INTO restaurants (name, address, phone_number, email, bank_details, kyc_documents,
			  cuisines, delivery_time, opening_time, closing_time, location, image_path, country, latitude, longitude,
			  created_on, last_updated_on, created_by, last_modified_by, id, is_active, kyc_status)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::time,$10::time,$11,$12,$13,$14,$15,$16,$16,$17,$17,$18,false,'pending')`,
			append(args, id)...)
	} else {
		_, err = tx.Exec(ctx, `UPDATE restaurants SET name=$1, address=$2, phone_number=$3, email=$4, bank_details=$5,
			  kyc_documents=$6, cuisines=$7, delivery_time=$8, opening_time=$9::time, closing_time=$10::time, location=$11,
			  image_path=$12, country=$13, latitude=$14, longitude=$15, last_updated_on=$16, last_modified_by=$17,
			  kyc_status='pending'
			WHERE id=$18`, append(args, id)...)
	}
	if err != nil {
		return "", fmt.Errorf("join send restaurant: %w", err)
	}
	outlet, err := a.outlet(ctx, tx, id, cuisines, prep)
	if err != nil {
		return "", err
	}
	// The restaurant's own screens find it through restaurant_registrations.
	reg := map[string]any{
		"id": id, "restaurant_display_name": a.s("business_name"), "restaurant_name": a.s("business_name"),
		"owner_full_name": a.s("full_name"), "user_type": "restaurant", "mobile_no": a.s("mobile"), "email": a.email,
		"business_license_number": a.docNumber("cr"), "vat_number": a.docNumber("vat"),
		"bank_name": "", "bank_account_number": a.s("iban"), "bank_swift_code": "",
		"onboarding_fee": "0", "onboarding_fee_status": "waived", "registration_completed": true,
		"account_status": "pending", "is_service_enabled": true, "outlets": []any{outlet},
	}
	raw, err := json.Marshal(reg)
	if err != nil {
		return "", fmt.Errorf("join send restaurant: %w", err)
	}
	tag, err := tx.Exec(ctx, `INSERT INTO restaurant_registrations (id, user_id, payload, created_on, last_updated_on)
		VALUES ($1, $2, $3, $4, $4)
		ON CONFLICT (id) DO UPDATE SET payload = EXCLUDED.payload, last_updated_on = EXCLUDED.last_updated_on
		WHERE restaurant_registrations.user_id = $2`, id, a.userID, raw, a.now)
	if err != nil {
		return "", fmt.Errorf("join send restaurant: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return "", fmt.Errorf("join send restaurant: registration %s belongs to someone else", id)
	}
	return id, nil
}

// outlet keeps the shop's pin and hours where riders' pickups read them.
func (a *joinApp) outlet(ctx context.Context, tx pgx.Tx, ownerID string, cuisines []string, prep string) (map[string]any, error) {
	hours := map[string]any{}
	for _, d := range []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"} {
		hours[d] = map[string]string{"open": a.s("opens"), "close": a.s("closes")}
	}
	address := map[string]any{
		"street": strings.TrimSpace(a.s("building_no") + " " + a.s("street")), "district": a.s("district"),
		"building_no": a.s("building_no"), "short_address": a.s("short_address"),
		"city": a.cityName(), "state": "", "zipCode": "", "country": a.c.Name.En,
		"latitude": fmt.Sprintf("%.6f", a.f("lat")), "longitude": fmt.Sprintf("%.6f", a.f("lng")),
		"restaurant_photo_url": a.s("cover"),
	}
	if cuisines == nil {
		cuisines = []string{}
	}
	outlet := map[string]any{
		"id": "OUT_" + ownerID, "address": address, "outlet_type": "delivery", "menu": "",
		"cuisines": cuisines, "cost_for_two": 0, "avg_delivery_time": prep,
		"packaging_charge": map[string]float64{"min_charge": 0, "max_charge": 0},
		"operating_hours":  hours, "is_active": true,
	}
	addr, err := json.Marshal(address)
	if err != nil {
		return nil, fmt.Errorf("join send outlet: %w", err)
	}
	hrs, err := json.Marshal(hours)
	if err != nil {
		return nil, fmt.Errorf("join send outlet: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO vendor_outlets (id, restaurant_id, outlet_type, menu, cuisines, avg_delivery_time,
		  address, operating_hours, is_active, created_on, last_updated_on, created_by, last_modified_by)
		VALUES ($1, $2, 'delivery', '', $3, $4, $5, $6, true, $7, $7, $8, $8)
		ON CONFLICT (id) DO UPDATE SET cuisines = EXCLUDED.cuisines, avg_delivery_time = EXCLUDED.avg_delivery_time,
		  address = EXCLUDED.address, operating_hours = EXCLUDED.operating_hours,
		  last_updated_on = EXCLUDED.last_updated_on, last_modified_by = EXCLUDED.last_modified_by`,
		"OUT_"+ownerID, ownerID, cuisines, a.s("prep_time"), addr, hrs, a.now, a.userID); err != nil {
		return nil, fmt.Errorf("join send outlet: %w", err)
	}
	return outlet, nil
}

func (a *joinApp) grocery(ctx context.Context, tx pgx.Tx) (string, error) {
	docs, err := a.docs()
	if err != nil {
		return "", err
	}
	bank, err := a.bank()
	if err != nil {
		return "", err
	}
	delivers, _ := a.data["delivers"].(bool)
	card, _ := a.data["card_payments"].(bool)
	area := ""
	if delivers {
		if area, err = a.label(ctx, tx, "service_area", a.s("service_area")); err != nil {
			return "", err
		}
	}
	id, err := a.existing(ctx, tx, `SELECT id FROM grocery_profiles WHERE user_id = $1 ORDER BY created_on LIMIT 1`)
	if err != nil {
		return "", err
	}
	args := []any{a.s("business_name"), a.s("full_name"), a.email, a.s("order_phone"), a.address(), a.cityName(),
		docs, a.s("opens") + "-" + a.s("closes"), delivers, card, a.s("store_type"), a.s("store_size"), area,
		bank, a.c.Code, a.f("lat"), a.f("lng"), a.now, a.userID}
	if id == "" {
		id = GetIdToRecord("GROC")
		_, err = tx.Exec(ctx, `INSERT INTO grocery_profiles (store_name, owner_name, email, phone, address, city,
			  kyc_documents, working_hours, home_delivery, accepts_online_payment, store_type, store_size, service_area,
			  bank_details, country, latitude, longitude, created_on, last_updated_on, user_id, created_by, last_modified_by,
			  id, pincode, fssai_license, gst_number, pan_number, kyc_status, payout_status, is_active, rating, total_orders)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$18,$19,$19,$19,$20,'','','','',
			  'pending','pending',false,0,0)`, append(args, id)...)
	} else {
		_, err = tx.Exec(ctx, `UPDATE grocery_profiles SET store_name=$1, owner_name=$2, email=$3, phone=$4, address=$5,
			  city=$6, kyc_documents=$7, working_hours=$8, home_delivery=$9, accepts_online_payment=$10, store_type=$11,
			  store_size=$12, service_area=$13, bank_details=$14, country=$15, latitude=$16, longitude=$17,
			  last_updated_on=$18, last_modified_by=$19, kyc_status='pending'
			WHERE id=$20`, append(args, id)...)
	}
	if err != nil {
		return "", fmt.Errorf("join send grocery: %w", err)
	}
	if _, err := a.outlet(ctx, tx, id, nil, ""); err != nil {
		return "", err
	}
	return id, nil
}

func (a *joinApp) fleet(ctx context.Context, tx pgx.Tx) (string, error) {
	docs, err := a.docs()
	if err != nil {
		return "", err
	}
	bank, err := a.bank()
	if err != nil {
		return "", err
	}
	id, err := a.existing(ctx, tx, `SELECT id FROM delivery_vendor_profiles WHERE user_id = $1 ORDER BY created_on LIMIT 1`)
	if err != nil {
		return "", err
	}
	args := []any{a.s("company_name"), a.s("full_name"), a.email, a.s("mobile"), a.s("office_address"), a.cityName(),
		a.docNumber("vat"), docs, bank, a.c.Code, a.now, id}
	if id == "" {
		code, err := GenerateInviteCode(ctx, tx)
		if err != nil {
			return "", err
		}
		args[len(args)-1] = GetIdToRecord("FLTV")
		_, err = tx.Exec(ctx, `INSERT INTO delivery_vendor_profiles (company_name, owner_name, email, phone, address, city,
			  gst_number, kyc_documents, bank_details, country, created_on, last_updated_on, id, user_id, invite_code,
			  pincode, kyc_status, is_active, rating)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11,$12,$13,$14,'','pending',false,0)`,
			append(args, a.userID, code)...)
		if err != nil {
			return "", fmt.Errorf("join send fleet: %w", err)
		}
		return args[len(args)-1].(string), nil
	}
	if _, err := tx.Exec(ctx, `UPDATE delivery_vendor_profiles SET company_name=$1, owner_name=$2, email=$3, phone=$4,
		  address=$5, city=$6, gst_number=$7, kyc_documents=$8, bank_details=$9, country=$10, last_updated_on=$11,
		  kyc_status='pending'
		WHERE id=$12`, args...); err != nil {
		return "", fmt.Errorf("join send fleet: %w", err)
	}
	return id, nil
}

func (a *joinApp) rider(ctx context.Context, tx pgx.Tx) error {
	docs, err := a.docs()
	if err != nil {
		return err
	}
	bank, err := a.bank()
	if err != nil {
		return err
	}
	fleetID := a.s("fleet_id")
	if fleetID == "" {
		return fmt.Errorf("join send rider: no fleet")
	}
	id, err := a.existing(ctx, tx, `SELECT id FROM delivery_profiles WHERE user_id = $1 ORDER BY created_on LIMIT 1`)
	if err != nil {
		return err
	}
	args := []any{a.s("full_name"), a.s("mobile"), a.cityName(), a.s("vehicle_type"), a.s("plate_number"),
		a.docNumber("driving_licence"), docs, fleetID, bank, a.c.Code, a.now}
	if id == "" {
		_, err = tx.Exec(ctx, `INSERT INTO delivery_profiles (name, phone, city, vehicle_type, vehicle_number,
			  license_number, kyc_documents, vendor_id, bank_details, country, created_on, last_updated_on, id, user_id,
			  kyc_status, rating, total_trips, is_online, is_active)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11,$12,$13,'pending',0,0,false,false)`,
			append(args, GetIdToRecord("DLVR"), a.userID)...)
	} else {
		_, err = tx.Exec(ctx, `UPDATE delivery_profiles SET name=$1, phone=$2, city=$3, vehicle_type=$4,
			  vehicle_number=$5, license_number=$6, kyc_documents=$7, vendor_id=$8, bank_details=$9, country=$10,
			  last_updated_on=$11, kyc_status='pending', is_active=false
			WHERE id=$12`, append(args, id)...)
	}
	if err != nil {
		return fmt.Errorf("join send rider: %w", err)
	}
	return nil
}
