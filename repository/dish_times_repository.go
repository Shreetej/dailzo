package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"dailzo/models"
)

// ErrDishNotOrderableNow is returned when a customer adds or checks out a
// dish outside the times its partner set.
var ErrDishNotOrderableNow = errors.New("dish not available now")

// DishNotAvailableError names the dish and when it comes back.
type DishNotAvailableError struct {
	Dish string
	models.DishAvailability
}

func (e *DishNotAvailableError) Error() string {
	if e.AvailableFrom == "" {
		return e.Dish + " is not available now"
	}
	when := e.AvailableFrom
	if e.AvailableFromDay != "" {
		when = e.AvailableFromDay + " " + when
	}
	return e.Dish + " is available from " + when
}

func (e *DishNotAvailableError) Unwrap() error { return ErrDishNotOrderableNow }

// SetDishTimes limits the dishes to times, or lifts the limit when times is
// nil. Ownership is the caller's job (see ProductOwnedBy).
func (r *FoodProductRepository) SetDishTimes(ctx context.Context, ids []string, times *models.DishTimes) error {
	if len(ids) == 0 || len(ids) > MaxReorderProducts {
		return fmt.Errorf("%w: send between 1 and %d dishes", models.ErrInvalidDishTimes, MaxReorderProducts)
	}
	clean := make([]string, 0, len(ids))
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			clean = append(clean, id)
		}
	}
	if len(clean) == 0 {
		return fmt.Errorf("%w: no dishes", models.ErrInvalidDishTimes)
	}
	var stored any // nil -> SQL NULL
	if times != nil {
		n, err := times.Normalize()
		if err != nil {
			return err
		}
		b, err := json.Marshal(n)
		if err != nil {
			return fmt.Errorf("encode dish times: %w", err)
		}
		stored = string(b)
	}
	_, err := r.db.Exec(ctx, `
		UPDATE food_products SET available_times = $2::jsonb, last_updated_on = NOW()
		WHERE trim(id) = ANY($1::text[])`, clean, stored)
	if err != nil {
		return fmt.Errorf("set dish times: %w", err)
	}
	return nil
}
