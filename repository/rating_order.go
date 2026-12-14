package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Why a customer can't rate an order.
var (
	ErrRatingBadInput     = errors.New("rating must be 1 to 5, for the food or the delivery")
	ErrRatingNotYours     = errors.New("you can only rate your own orders")
	ErrRatingNotDelivered = errors.New("you can rate an order once it has been delivered")
	ErrRatingNoRider      = errors.New("no rider delivered this order")
	ErrRatingNoStore      = errors.New("this order has no store to rate")
)

// RateOrder saves the customer's rating of the food ("restaurant") or the
// delivery ("delivery") of an order they received. The store or rider is
// taken from the order, never from the request, and each order has one
// rating of each kind: rating again replaces it.
func (r *RatingRepository) RateOrder(ctx context.Context, userID, orderID, kind string, stars int, comment string) (string, error) {
	kind = strings.ToLower(strings.TrimSpace(kind))
	if stars < 1 || stars > 5 || (kind != "restaurant" && kind != "delivery") || orderID == "" || userID == "" {
		return "", ErrRatingBadInput
	}
	var owner, status, rider string
	err := r.db.QueryRow(ctx, `SELECT coalesce(user_id, ''), lower(coalesce(status, '')), coalesce(delivery_person_id, '')
		FROM orders WHERE id = $1`, orderID).Scan(&owner, &status, &rider)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrRatingNotYours
	}
	if err != nil {
		return "", fmt.Errorf("read order: %w", err)
	}
	if owner != userID {
		return "", ErrRatingNotYours
	}
	if status != "delivered" {
		return "", ErrRatingNotDelivered
	}

	entityType, entityID := "delivery", rider
	if kind == "delivery" {
		if rider == "" {
			return "", ErrRatingNoRider
		}
	} else {
		// The order records its store; older orders without one are matched
		// through their products.
		err := r.db.QueryRow(ctx, `SELECT id, kind FROM (
			SELECT trim(o.restaurant_id) AS id, 'restaurant' AS kind, 1 AS pick FROM orders o
			 WHERE o.id = $1 AND trim(coalesce(o.restaurant_id, '')) <> ''
			UNION ALL
			SELECT trim(o.outlet_id), 'grocery', 2 FROM orders o
			 WHERE o.id = $1 AND trim(coalesce(o.outlet_id, '')) <> ''
			UNION ALL
			SELECT * FROM (
				SELECT coalesce(fp.restaurant_id, fp.outlet_id),
				       CASE WHEN fp.kind = 'grocery' THEN 'grocery' ELSE 'restaurant' END, 3
				FROM orders o
				CROSS JOIN LATERAL jsonb_array_elements(coalesce(o.items, '[]'::jsonb)) e
				JOIN food_products fp ON trim(fp.id) = trim(e->>'product_id')
				WHERE o.id = $1 AND coalesce(fp.restaurant_id, fp.outlet_id) IS NOT NULL
				LIMIT 1) p
		) s ORDER BY pick LIMIT 1`, orderID).Scan(&entityID, &entityType)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrRatingNoStore
		}
		if err != nil {
			return "", fmt.Errorf("find the order's store: %w", err)
		}
	}

	now := time.Now()
	var id string
	err = r.db.QueryRow(ctx, `INSERT INTO ratings
		(id, rating, comment, user_id, entity_type, entity_id, order_id, created_on, last_updated_on, created_by, last_modified_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8, $4, $4)
		ON CONFLICT (order_id, entity_type) WHERE order_id IS NOT NULL
		DO UPDATE SET rating = EXCLUDED.rating, comment = EXCLUDED.comment,
			last_updated_on = EXCLUDED.last_updated_on, last_modified_by = EXCLUDED.last_modified_by
		RETURNING id`,
		GetIdToRecord("RTNG"), stars, comment, userID, entityType, entityID, orderID, now).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("save rating: %w", err)
	}
	if err := r.refreshAverage(ctx, entityType, entityID); err != nil {
		return "", err
	}
	return id, nil
}

// refreshAverage stores the rated store's or rider's average again. Nothing
// updated it, so the customer app showed a rated restaurant as "★ 0" and the
// rider's profile said "No ratings yet".
func (r *RatingRepository) refreshAverage(ctx context.Context, entityType, entityID string) error {
	const avg = `(SELECT round(avg(rating)::numeric, 1) FROM ratings WHERE entity_type = $1 AND trim(entity_id) = trim($2))`
	var q string
	switch entityType {
	case "restaurant":
		q = `UPDATE restaurants SET rating = ` + avg + `,
		       total_ratings = (SELECT count(*) FROM ratings WHERE entity_type = $1 AND trim(entity_id) = trim($2))
		     WHERE trim(id) = trim($2)`
	case "grocery":
		q = `UPDATE grocery_profiles SET rating = ` + avg + ` WHERE trim(id) = trim($2)`
	case "delivery":
		q = `UPDATE delivery_profiles SET rating = ` + avg + ` WHERE trim(user_id) = trim($2)`
	default:
		return nil
	}
	if _, err := r.db.Exec(ctx, q, entityType, entityID); err != nil {
		return fmt.Errorf("update %s rating: %w", entityType, err)
	}
	return nil
}
