package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrOutletNotFound is returned when the outlet doesn't exist or isn't the
// caller's.
var ErrOutletNotFound = errors.New("outlet not found")

// ErrInvalidOutlet is returned for outlet changes that can't be saved.
var ErrInvalidOutlet = errors.New("invalid outlet")

// myRegistrations are the restaurant ids the user registered, leaving out
// any that name a restaurant someone else created.
const myRegistrations = `SELECT rr.id FROM restaurant_registrations rr WHERE rr.user_id = $1
  AND NOT EXISTS (SELECT 1 FROM restaurants rs WHERE rs.id = rr.id AND trim(coalesce(rs.created_by, '')) <> trim($1))`

// ownsOutlet: the outlet's restaurant was created by the user, or the user
// registered it.
const ownsOutlet = `(vo.restaurant_id IN (SELECT id FROM restaurants WHERE trim(created_by) = trim($1))
  OR vo.restaurant_id IN (` + myRegistrations + `))`

// MyOutlets returns the partner's outlets in the Partner app's Outlet shape,
// with the restaurant's name.
func (r *RegistrationRepository) MyOutlets(ctx context.Context, userID string) ([]map[string]interface{}, error) {
	rows, err := r.db.Query(ctx, `
SELECT vo.id, vo.restaurant_id, coalesce(rs.name, ''), coalesce(vo.outlet_type,''), coalesce(vo.menu,''),
       coalesce(vo.cuisines, '{}'), coalesce(vo.cost_for_two, 0), coalesce(vo.avg_delivery_time,''),
       coalesce(vo.address, '{}'::jsonb), coalesce(vo.packaging_charge, '{}'::jsonb),
       coalesce(vo.operating_hours, '{}'::jsonb), coalesce(vo.is_active, false)
FROM vendor_outlets vo LEFT JOIN restaurants rs ON rs.id = vo.restaurant_id
WHERE `+ownsOutlet+`
ORDER BY vo.created_on ASC`, userID)
	if err != nil {
		return nil, fmt.Errorf("my outlets: %w", err)
	}
	defer rows.Close()
	out := []map[string]interface{}{}
	for rows.Next() {
		var (
			id, restaurantID, name, outletType, menu, delivery string
			cuisines                                           []string
			costForTwo                                         int
			address, packaging, hours                          []byte
			active                                             bool
		)
		if err := rows.Scan(&id, &restaurantID, &name, &outletType, &menu, &cuisines, &costForTwo,
			&delivery, &address, &packaging, &hours, &active); err != nil {
			return nil, fmt.Errorf("my outlets: %w", err)
		}
		out = append(out, map[string]interface{}{
			"id":                strings.TrimSpace(id),
			"restaurant_id":     strings.TrimSpace(restaurantID),
			"restaurant_name":   name,
			"outlet_type":       outletType,
			"menu":              menu,
			"cuisines":          cuisines,
			"cost_for_two":      costForTwo,
			"avg_delivery_time": delivery,
			"is_active":         active,
			"address":           json.RawMessage(address),
			"packaging_charge":  json.RawMessage(packaging),
			"operating_hours":   json.RawMessage(hours),
		})
	}
	return out, rows.Err()
}

// OutletChanges are the fields a partner can change on their outlet. Nil
// fields are left as they are.
type OutletChanges struct {
	OperatingHours  map[string]map[string]string `json:"operating_hours"`
	AvgDeliveryTime *string                      `json:"avg_delivery_time"`
	CostForTwo      *int                         `json:"cost_for_two"`
	Cuisines        []string                     `json:"cuisines"`
	PackagingCharge map[string]float64           `json:"packaging_charge"`
	Address         map[string]interface{}       `json:"address"`
	IsActive        *bool                        `json:"is_active"`
}

var hhmm = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

var weekDays = map[string]bool{"monday": true, "tuesday": true, "wednesday": true, "thursday": true,
	"friday": true, "saturday": true, "sunday": true}

// validate checks the changes; hours use the app's keys: day →
// {"open": "HH:MM", "close": "HH:MM"}, close may be "24:00", and a day left
// out is closed.
func (c *OutletChanges) validate() error {
	for day, h := range c.OperatingHours {
		if !weekDays[day] {
			return fmt.Errorf("%w: unknown day %q", ErrInvalidOutlet, day)
		}
		open, close := h["open"], h["close"]
		if !hhmm.MatchString(open) || !(hhmm.MatchString(close) || close == "24:00") || open == close {
			return fmt.Errorf("%w: %s hours must be HH:MM to HH:MM", ErrInvalidOutlet, day)
		}
	}
	if c.CostForTwo != nil && (*c.CostForTwo < 0 || *c.CostForTwo > 100000) {
		return fmt.Errorf("%w: cost for two", ErrInvalidOutlet)
	}
	if c.AvgDeliveryTime != nil && len(strings.TrimSpace(*c.AvgDeliveryTime)) > 20 {
		return fmt.Errorf("%w: delivery time", ErrInvalidOutlet)
	}
	if len(c.Cuisines) > 10 {
		return fmt.Errorf("%w: at most 10 cuisines", ErrInvalidOutlet)
	}
	for _, v := range c.PackagingCharge {
		if v < 0 {
			return fmt.Errorf("%w: packaging charge", ErrInvalidOutlet)
		}
	}
	return nil
}

// UpdateMyOutlet saves the changes to one of the partner's outlets.
func (r *RegistrationRepository) UpdateMyOutlet(ctx context.Context, userID, outletID string, c OutletChanges) error {
	if err := c.validate(); err != nil {
		return err
	}
	sets := []string{}
	args := []any{userID, strings.TrimSpace(outletID)}
	add := func(col string, v any) {
		args = append(args, v)
		sets = append(sets, fmt.Sprintf("%s = $%d", col, len(args)))
	}
	if c.OperatingHours != nil {
		b, err := json.Marshal(c.OperatingHours)
		if err != nil {
			return fmt.Errorf("outlet hours: %w", err)
		}
		add("operating_hours", string(b))
		sets[len(sets)-1] += "::jsonb"
	}
	if c.AvgDeliveryTime != nil {
		add("avg_delivery_time", strings.TrimSpace(*c.AvgDeliveryTime))
	}
	if c.CostForTwo != nil {
		add("cost_for_two", *c.CostForTwo)
	}
	if c.Cuisines != nil {
		clean := []string{}
		for _, s := range c.Cuisines {
			if s = strings.TrimSpace(s); s != "" {
				clean = append(clean, s)
			}
		}
		add("cuisines", clean)
	}
	if c.PackagingCharge != nil {
		b, err := json.Marshal(c.PackagingCharge)
		if err != nil {
			return fmt.Errorf("outlet packaging: %w", err)
		}
		add("packaging_charge", string(b))
		sets[len(sets)-1] += "::jsonb"
	}
	if c.Address != nil {
		// Merge so fields the form doesn't show (photo, coordinates) stay.
		b, err := json.Marshal(c.Address)
		if err != nil {
			return fmt.Errorf("outlet address: %w", err)
		}
		args = append(args, string(b))
		sets = append(sets, fmt.Sprintf("address = coalesce(address, '{}'::jsonb) || $%d::jsonb", len(args)))
	}
	if c.IsActive != nil {
		add("is_active", *c.IsActive)
	}
	if len(sets) == 0 {
		return fmt.Errorf("%w: nothing to change", ErrInvalidOutlet)
	}
	tag, err := r.db.Exec(ctx, `UPDATE vendor_outlets vo SET `+strings.Join(sets, ", ")+`, last_updated_on = now()
WHERE trim(vo.id) = $2 AND `+ownsOutlet, args...)
	if err != nil {
		return fmt.Errorf("update outlet: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrOutletNotFound
	}
	return nil
}

// CreateMyOutlet adds an outlet to the partner's restaurant and returns its
// id. Hours, address and the rest come from the same fields as an edit.
func (r *RegistrationRepository) CreateMyOutlet(ctx context.Context, userID string, c OutletChanges) (string, error) {
	if err := c.validate(); err != nil {
		return "", err
	}
	var restaurantID string
	err := r.db.QueryRow(ctx, `
SELECT id FROM (
  SELECT trim(id) AS id, created_on FROM restaurants WHERE trim(created_by) = trim($1)
  UNION ALL
  SELECT trim(id), created_on FROM restaurant_registrations
  WHERE id IN (`+myRegistrations+`)
) x ORDER BY created_on LIMIT 1`, userID).Scan(&restaurantID)
	if err != nil {
		return "", ErrOutletNotFound
	}
	id := GetIdToRecord("OUT")
	if _, err := r.db.Exec(ctx, `INSERT INTO vendor_outlets (id, restaurant_id, outlet_type, created_by)
VALUES ($1, $2, 'delivery', $3)`, id, restaurantID, userID); err != nil {
		return "", fmt.Errorf("create outlet: %w", err)
	}
	if err := r.UpdateMyOutlet(ctx, userID, id, c); err != nil && !errors.Is(err, ErrInvalidOutlet) {
		return "", err
	}
	return id, nil
}
