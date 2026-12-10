package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// RegistrationRepository stores the Partner app's restaurant registration
// documents as JSONB and lists vendor outlets in the shape the app expects.
type RegistrationRepository struct {
	db *pgxpool.Pool
}

func NewRegistrationRepository(db *pgxpool.Pool) *RegistrationRepository {
	return &RegistrationRepository{db: db}
}

// CreateRegistration creates (or, if the caller already owns id, updates) a
// restaurant registration keyed to the authenticated user. userID must be
// non-empty — ownership is what makes the later payment/complete/read calls
// on this row safe to expose without a fresh ownership lookup elsewhere.
func (r *RegistrationRepository) CreateRegistration(ctx context.Context, userID string, payload map[string]interface{}) (map[string]interface{}, error) {
	// The id is the server's. A client id is only used to update the
	// caller's own existing registration: a new row with a client-chosen id
	// could take another restaurant's id, and with it that restaurant's
	// outlets, which are owned through the registration.
	id, _ := payload["id"].(string)
	if id != "" {
		var exists, mine bool
		if err := r.db.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM restaurant_registrations WHERE id = $1),
			EXISTS (SELECT 1 FROM restaurant_registrations WHERE id = $1 AND user_id = $2)`,
			id, userID).Scan(&exists, &mine); err != nil {
			return nil, fmt.Errorf("check registration %s: %w", id, err)
		}
		if exists && !mine {
			return nil, errors.New("registration id already exists and is owned by another user")
		}
		if !mine {
			id = ""
		}
	}
	if id == "" {
		id = GetIdToRecord("REST")
	}
	payload["id"] = id

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	query := `INSERT INTO restaurant_registrations (id, user_id, payload, created_on, last_updated_on)
	          VALUES ($1, $2, $3::jsonb, $4, $4)
	          ON CONFLICT (id) DO UPDATE
	          SET payload = EXCLUDED.payload, last_updated_on = EXCLUDED.last_updated_on
	          WHERE restaurant_registrations.user_id = $2`

	tag, err := r.db.Exec(ctx, query, id, userID, string(raw), time.Now())
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, errors.New("registration id already exists and is owned by another user")
	}
	return payload, nil
}

// GetVendorRegistration returns a partner's onboarding submission (or nil rows).
func (r *RegistrationRepository) GetVendorRegistration(ctx context.Context, userID string) (map[string]interface{}, string, error) {
	var raw []byte
	var status string
	query := `SELECT payload, status FROM vendor_registrations WHERE user_id = $1`
	if err := r.db.QueryRow(ctx, query, userID).Scan(&raw, &status); err != nil {
		return nil, "", err
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, "", err
	}
	return payload, status, nil
}

// GetRegistration returns the registration only if owned by userID — an
// empty userID never matches, so ownership is mandatory, not opt-in.
func (r *RegistrationRepository) GetRegistration(ctx context.Context, id, userID string) (map[string]interface{}, error) {
	var raw []byte
	query := `SELECT payload FROM restaurant_registrations WHERE id = $1 AND user_id = $2`
	if err := r.db.QueryRow(ctx, query, id, userID).Scan(&raw); err != nil {
		return nil, err
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// UpdateRegistration merges the given fields into the stored payload and
// returns the updated document. Ownership-scoped like GetRegistration.
func (r *RegistrationRepository) UpdateRegistration(ctx context.Context, id, userID string, updates map[string]interface{}) (map[string]interface{}, error) {
	payload, err := r.GetRegistration(ctx, id, userID)
	if err != nil {
		return nil, errors.New("registration not found")
	}

	for k, v := range updates {
		payload[k] = v
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	query := `UPDATE restaurant_registrations
	          SET payload = $1::jsonb, last_updated_on = $2
	          WHERE id = $3 AND user_id = $4`
	if _, err := r.db.Exec(ctx, query, string(raw), time.Now(), id, userID); err != nil {
		return nil, err
	}
	return payload, nil
}

// GetRegistrationByUser resolves the caller's own restaurant registration
// without needing to already know its id — the vendor app previously had no
// way to look this up at all (registerRestaurant's response was only ever
// kept in memory for the current session, never persisted), so every
// dashboard/orders/ratings screen fell back to a hardcoded 'mock_restaurant_id'.
func (r *RegistrationRepository) GetRegistrationByUser(ctx context.Context, userID string) (map[string]interface{}, error) {
	var raw []byte
	query := `SELECT payload FROM restaurant_registrations WHERE user_id = $1 ORDER BY created_on DESC LIMIT 1`
	if err := r.db.QueryRow(ctx, query, userID).Scan(&raw); err != nil {
		return nil, err
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// IsRegistrationOwner reports whether userID owns restaurantID — used to gate
// the outlet endpoints, which are keyed by restaurant_id rather than the
// registration's own id/user_id columns directly.
func (r *RegistrationRepository) IsRegistrationOwner(ctx context.Context, restaurantID, userID string) (bool, error) {
	if userID == "" {
		return false, nil
	}
	var exists bool
	query := `SELECT EXISTS(SELECT 1 FROM restaurant_registrations rr WHERE rr.id = $1 AND rr.user_id = $2
		AND NOT EXISTS (SELECT 1 FROM restaurants rs WHERE rs.id = rr.id AND trim(coalesce(rs.created_by, '')) <> trim($2)))`
	if err := r.db.QueryRow(ctx, query, restaurantID, userID).Scan(&exists); err != nil {
		return false, err
	}
	return exists, nil
}

// GetVendorOutlets returns outlets in the Partner app Outlet JSON shape.
func (r *RegistrationRepository) GetVendorOutlets(ctx context.Context, restaurantID string) ([]map[string]interface{}, error) {
	query := `SELECT id, coalesce(outlet_type, ''), coalesce(menu, ''), cuisines, cost_for_two,
	                 coalesce(avg_delivery_time, ''), address, packaging_charge,
	                 operating_hours, is_active
	          FROM vendor_outlets
	          WHERE restaurant_id = $1
	          ORDER BY created_on ASC`

	rows, err := r.db.Query(ctx, query, restaurantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	outlets := []map[string]interface{}{}
	for rows.Next() {
		var (
			id, outletType, menu, avgDeliveryTime string
			cuisines                              []string
			costForTwo                            int
			addressRaw, packagingRaw, hoursRaw    []byte
			isActive                              bool
		)
		if err := rows.Scan(
			&id, &outletType, &menu, &cuisines, &costForTwo,
			&avgDeliveryTime, &addressRaw, &packagingRaw, &hoursRaw, &isActive,
		); err != nil {
			return nil, err
		}

		outlet := map[string]interface{}{
			"id":                id,
			"outlet_type":       outletType,
			"menu":              menu,
			"cuisines":          cuisines,
			"cost_for_two":      costForTwo,
			"avg_delivery_time": avgDeliveryTime,
			"is_active":         isActive,
			"address":           json.RawMessage(addressRaw),
			"packaging_charge":  json.RawMessage(packagingRaw),
			"operating_hours":   json.RawMessage(hoursRaw),
		}
		outlets = append(outlets, outlet)
	}
	return outlets, rows.Err()
}
