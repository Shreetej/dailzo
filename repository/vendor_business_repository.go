package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrBusinessNotFound is returned when the caller has no restaurant.
var ErrBusinessNotFound = errors.New("business not found")

// ErrInvalidBusiness is returned for profile changes that can't be saved.
var ErrInvalidBusiness = errors.New("invalid business profile")

// BusinessProfile is what the Partner app's Business profile and Payouts
// screens show about the partner's restaurant.
type BusinessProfile struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Cuisines      []string  `json:"cuisines"`
	Type          string    `json:"type"`
	DeliveryTime  string    `json:"delivery_time"`
	ImagePath     string    `json:"image_path"`
	Rating        float64   `json:"rating"`
	TotalRatings  int       `json:"total_ratings"`
	KYCStatus     string    `json:"kyc_status"`
	HasBank       bool      `json:"has_bank"`
	BankName      string    `json:"bank_name"`
	BankLast4     string    `json:"bank_last4"`
	CommissionPct float64   `json:"commission_pct"`
	Since         time.Time `json:"since"`
	OwnerName     string    `json:"owner_name"`
	Phone         string    `json:"phone"`
	Email         string    `json:"email"`
	City          string    `json:"city"`
	Pincode       string    `json:"pincode"`
	// Kind is restaurant or grocery. A grocery store has no cuisines, cover
	// photo or delivery time; it has a store size, delivery area and address.
	Kind        string `json:"kind"`
	Address     string `json:"address,omitempty"`
	StoreSize   string `json:"store_size,omitempty"`
	ServiceArea string `json:"service_area,omitempty"`
	// The store's door on the map; nil until it is placed. Customers further
	// than the store delivers don't see it.
	Lat *float64 `json:"lat"`
	Lng *float64 `json:"lng"`
}

// BusinessChanges are the profile fields a partner may change themselves.
// The name and documents go through Trdin, so they aren't here.
type BusinessChanges struct {
	Cuisines     []string `json:"cuisines"`
	Type         *string  `json:"type"`
	DeliveryTime *string  `json:"delivery_time"`
	ImagePath    *string  `json:"image_path"`
	Phone        *string  `json:"phone"`
	City         *string  `json:"city"`
	Pincode      *string  `json:"pincode"`
	// Grocery stores only.
	StoreSize   *string `json:"store_size"`
	ServiceArea *string `json:"service_area"`
	// The map pin; both or neither.
	Lat *float64 `json:"lat"`
	Lng *float64 `json:"lng"`
}

var (
	deliveryTimeRe = regexp.MustCompile(`^\d{1,3}(-\d{1,3})?$`)
	phoneRe        = regexp.MustCompile(`^\+?[0-9 ]{6,16}$`)
	businessTypes  = map[string]bool{"dine_in": true, "delivery_only": true, "cloud_kitchen": true, "cafe": true}
	groceryTypes   = map[string]bool{"supermarket": true, "mini_market": true, "hypermarket": true, "specialty": true, "pharmacy": true}
	storeSizes     = map[string]bool{"small": true, "medium": true, "large": true}
	serviceAreaRe  = regexp.MustCompile(`^([1-9]|[1-2][0-9]|30)( ?km)?$`)
)

func (c BusinessChanges) validate() error {
	if c.Cuisines != nil {
		if len(c.Cuisines) == 0 || len(c.Cuisines) > 8 {
			return fmt.Errorf("%w: 1 to 8 cuisines", ErrInvalidBusiness)
		}
		for _, cu := range c.Cuisines {
			if t := strings.TrimSpace(cu); t == "" || len(t) > 40 {
				return fmt.Errorf("%w: cuisine %q", ErrInvalidBusiness, cu)
			}
		}
	}
	if c.StoreSize != nil && !storeSizes[*c.StoreSize] {
		return fmt.Errorf("%w: store size %q", ErrInvalidBusiness, *c.StoreSize)
	}
	if c.ServiceArea != nil && !serviceAreaRe.MatchString(strings.TrimSpace(*c.ServiceArea)) {
		return fmt.Errorf("%w: delivery area of 1 to 30 km", ErrInvalidBusiness)
	}
	if c.DeliveryTime != nil && !deliveryTimeRe.MatchString(strings.TrimSpace(*c.DeliveryTime)) {
		return fmt.Errorf("%w: delivery time like 20-25", ErrInvalidBusiness)
	}
	if c.Phone != nil && !phoneRe.MatchString(strings.TrimSpace(*c.Phone)) {
		return fmt.Errorf("%w: phone number", ErrInvalidBusiness)
	}
	if c.City != nil && (strings.TrimSpace(*c.City) == "" || len(*c.City) > 60) {
		return fmt.Errorf("%w: city", ErrInvalidBusiness)
	}
	if c.Pincode != nil && len(strings.TrimSpace(*c.Pincode)) > 12 {
		return fmt.Errorf("%w: postcode", ErrInvalidBusiness)
	}
	if c.ImagePath != nil && len(*c.ImagePath) > 300 {
		return fmt.Errorf("%w: photo path", ErrInvalidBusiness)
	}
	if (c.Lat == nil) != (c.Lng == nil) {
		return fmt.Errorf("%w: map pin needs both latitude and longitude", ErrInvalidBusiness)
	}
	if c.Lat != nil && (*c.Lat < -90 || *c.Lat > 90 || *c.Lng < -180 || *c.Lng > 180 || (*c.Lat == 0 && *c.Lng == 0)) {
		return fmt.Errorf("%w: map pin", ErrInvalidBusiness)
	}
	return nil
}

// MyBusiness returns the partner's restaurant profile.
func (r *RegistrationRepository) MyBusiness(ctx context.Context, userID string) (BusinessProfile, error) {
	var (
		b        BusinessProfile
		cuisines string
		bank     []byte
		payload  []byte
		regBank  []byte
		phone    string
		email    string
	)
	err := r.db.QueryRow(ctx, `
SELECT rs.id, rs.name, coalesce(rs.cuisines,''), coalesce(rs.delivery_time,''), coalesce(rs.image_path,''),
       coalesce(rs.rating,0)::float8, coalesce(rs.total_ratings,0), coalesce(rs.kyc_status,''),
       coalesce(rs.bank_details,'{}'::jsonb), coalesce(rs.commission_rate,0)::float8, rs.created_on,
       coalesce(rs.phone_number,''), coalesce(rs.email,''), rs.latitude, rs.longitude,
       coalesce((SELECT vr.payload FROM vendor_registrations vr WHERE vr.user_id = $1), '{}'::jsonb),
       coalesce((SELECT jsonb_build_object('bank_name', rr.payload->>'bank_name',
                                           'account_number', rr.payload->>'bank_account_number')
                 FROM restaurant_registrations rr WHERE rr.id = rs.id AND rr.user_id = $1), '{}'::jsonb)
FROM restaurants rs WHERE trim(rs.created_by) = trim($1)
ORDER BY rs.created_on LIMIT 1`, userID).Scan(
		&b.ID, &b.Name, &cuisines, &b.DeliveryTime, &b.ImagePath, &b.Rating, &b.TotalRatings, &b.KYCStatus,
		&bank, &b.CommissionPct, &b.Since, &phone, &email, &b.Lat, &b.Lng, &payload, &regBank)
	if errors.Is(err, pgx.ErrNoRows) {
		// No restaurant: a grocery store has the same page.
		return r.myGrocery(ctx, userID)
	}
	if err != nil {
		return b, fmt.Errorf("my business: %w", err)
	}
	b.Kind = "restaurant"
	b.Cuisines = []string{}
	for _, c := range strings.Split(cuisines, ",") {
		if t := strings.TrimSpace(c); t != "" {
			b.Cuisines = append(b.Cuisines, t)
		}
	}
	// The bank is on the restaurant, or (for partners onboarded through the
	// registration form) on its registration.
	for _, raw := range [][]byte{bank, regBank} {
		var bd map[string]any
		if json.Unmarshal(raw, &bd) != nil {
			continue
		}
		acct, _ := bd["account_number"].(string)
		acct = strings.TrimSpace(acct)
		if acct == "" {
			continue
		}
		name, _ := bd["bank_name"].(string)
		b.HasBank, b.BankName = true, strings.TrimSpace(name)
		if len(acct) >= 4 {
			b.BankLast4 = acct[len(acct)-4:]
		}
		break
	}
	var p map[string]interface{}
	if json.Unmarshal(payload, &p) == nil {
		s := func(k string) string { v, _ := p[k].(string); return strings.TrimSpace(v) }
		b.OwnerName, b.Type, b.City, b.Pincode = s("first_name"), s("restaurant_type"), s("city"), s("pincode")
		if phone == "" {
			phone = s("mobile_no")
		}
		if email == "" {
			email = s("email")
		}
	}
	b.Phone, b.Email = phone, email
	return b, nil
}

// UpdateMyBusiness saves the partner's own changes to their restaurant.
func (r *RegistrationRepository) UpdateMyBusiness(ctx context.Context, userID string, c BusinessChanges) error {
	if err := c.validate(); err != nil {
		return err
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("update business: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var id string
	err = tx.QueryRow(ctx, `SELECT id FROM restaurants WHERE trim(created_by) = trim($1) ORDER BY created_on LIMIT 1`, userID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.updateGrocery(ctx, tx, userID, c)
	}
	if err != nil {
		return fmt.Errorf("update business: %w", err)
	}
	if c.Type != nil && !businessTypes[*c.Type] {
		return fmt.Errorf("%w: type %q", ErrInvalidBusiness, *c.Type)
	}

	var cuisines *string
	if c.Cuisines != nil {
		parts := make([]string, 0, len(c.Cuisines))
		for _, cu := range c.Cuisines {
			parts = append(parts, strings.TrimSpace(cu))
		}
		j := strings.Join(parts, ", ")
		cuisines = &j
	}
	trim := func(p *string) *string {
		if p == nil {
			return nil
		}
		t := strings.TrimSpace(*p)
		return &t
	}
	if _, err := tx.Exec(ctx, `
UPDATE restaurants SET cuisines = coalesce($2, cuisines), delivery_time = coalesce($3, delivery_time),
       image_path = coalesce($4, image_path), phone_number = coalesce($5, phone_number),
       latitude = coalesce($7, latitude), longitude = coalesce($8, longitude),
       last_updated_on = now(), last_modified_by = $6
WHERE id = $1`, id, cuisines, trim(c.DeliveryTime), trim(c.ImagePath), trim(c.Phone), userID, c.Lat, c.Lng); err != nil {
		return fmt.Errorf("update business: %w", err)
	}

	// Type, city and postcode live on the registration.
	patch := map[string]string{}
	if c.Type != nil {
		patch["restaurant_type"] = *c.Type
	}
	if c.City != nil {
		patch["city"] = strings.TrimSpace(*c.City)
	}
	if c.Pincode != nil {
		patch["pincode"] = strings.TrimSpace(*c.Pincode)
	}
	if c.Phone != nil {
		patch["mobile_no"] = strings.TrimSpace(*c.Phone)
	}
	if len(patch) > 0 {
		pj, _ := json.Marshal(patch)
		if _, err := tx.Exec(ctx, `
UPDATE vendor_registrations SET payload = coalesce(payload,'{}'::jsonb) || $2::jsonb, last_updated_on = now()
WHERE user_id = $1`, userID, string(pj)); err != nil {
			return fmt.Errorf("update business: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("update business: %w", err)
	}
	return nil
}

// myGrocery is MyBusiness for a grocery store: the same profile, with the
// store's type, size, delivery area and address instead of cuisines.
func (r *RegistrationRepository) myGrocery(ctx context.Context, userID string) (BusinessProfile, error) {
	b := BusinessProfile{Kind: "grocery", Cuisines: []string{}}
	var bank []byte
	err := r.db.QueryRow(ctx, `
SELECT g.id, coalesce(g.store_name, ''), coalesce(g.store_type, ''), coalesce(g.rating, 0)::float8,
       coalesce(g.kyc_status, ''), coalesce(g.bank_details, '{}'::jsonb), coalesce(g.commission_rate, 15)::float8,
       g.created_on, coalesce(g.owner_name, ''), coalesce(g.phone, ''), coalesce(g.email, ''),
       coalesce(g.city, ''), coalesce(g.pincode, ''), coalesce(g.address, ''), coalesce(g.store_size, ''),
       coalesce(g.service_area, ''), g.latitude, g.longitude,
       (SELECT count(*)::int FROM ratings rt JOIN orders o ON o.id = rt.order_id
         WHERE o.outlet_id = g.id AND rt.entity_type IN ('restaurant', 'grocery', 'store'))
FROM grocery_profiles g WHERE trim(g.user_id) = trim($1)
ORDER BY g.created_on LIMIT 1`, userID).Scan(
		&b.ID, &b.Name, &b.Type, &b.Rating, &b.KYCStatus, &bank, &b.CommissionPct, &b.Since, &b.OwnerName,
		&b.Phone, &b.Email, &b.City, &b.Pincode, &b.Address, &b.StoreSize, &b.ServiceArea, &b.Lat, &b.Lng, &b.TotalRatings)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, ErrBusinessNotFound
	}
	if err != nil {
		return b, fmt.Errorf("my grocery store: %w", err)
	}
	var bd map[string]any
	if json.Unmarshal(bank, &bd) == nil {
		acct, _ := bd["account_number"].(string)
		if acct == "" {
			acct, _ = bd["iban"].(string)
		}
		if acct = strings.TrimSpace(acct); acct != "" {
			name, _ := bd["bank_name"].(string)
			b.HasBank, b.BankName = true, strings.TrimSpace(name)
			if len(acct) >= 4 {
				b.BankLast4 = acct[len(acct)-4:]
			}
		}
	}
	return b, nil
}

// updateGrocery saves a grocery store's own changes: type, size, delivery
// area, phone, city and postcode (cuisines, cover and delivery time are a
// restaurant's).
func (r *RegistrationRepository) updateGrocery(ctx context.Context, tx pgx.Tx, userID string, c BusinessChanges) error {
	if c.Type != nil && !groceryTypes[*c.Type] {
		return fmt.Errorf("%w: store type %q", ErrInvalidBusiness, *c.Type)
	}
	trim := func(p *string) *string {
		if p == nil {
			return nil
		}
		t := strings.TrimSpace(*p)
		return &t
	}
	area := trim(c.ServiceArea)
	if area != nil {
		a := strings.TrimSpace(strings.TrimSuffix(*area, "km")) + " km"
		area = &a
	}
	tag, err := tx.Exec(ctx, `
UPDATE grocery_profiles SET store_type = coalesce($2, store_type), store_size = coalesce($3, store_size),
       service_area = coalesce($4, service_area), phone = coalesce($5, phone), city = coalesce($6, city),
       pincode = coalesce($7, pincode), latitude = coalesce($8, latitude), longitude = coalesce($9, longitude),
       last_updated_on = now(), last_modified_by = $1
WHERE trim(user_id) = trim($1)`, userID, c.Type, c.StoreSize, area, trim(c.Phone), trim(c.City), trim(c.Pincode), c.Lat, c.Lng)
	if err != nil {
		return fmt.Errorf("update grocery store: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrBusinessNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("update grocery store: %w", err)
	}
	return nil
}
