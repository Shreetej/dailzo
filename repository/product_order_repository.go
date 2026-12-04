package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// MaxReorderProducts caps one reorder call; a category longer than this is
// not a real menu.
const MaxReorderProducts = 300

// ErrInvalidProductOrder is returned for an empty, oversized or repeating
// list of dish ids.
var ErrInvalidProductOrder = errors.New("invalid dish order")

// SetProductOrder stores the order the partner dragged the dishes into:
// ids[0] gets sort_order 0, ids[1] gets 1, and so on. Ownership is the
// caller's job (see ProductOwnedBy); this only rejects bad lists.
func (r *FoodProductRepository) SetProductOrder(ctx context.Context, ids []string) error {
	if len(ids) == 0 || len(ids) > MaxReorderProducts {
		return fmt.Errorf("%w: send between 1 and %d dishes", ErrInvalidProductOrder, MaxReorderProducts)
	}
	seen := make(map[string]bool, len(ids))
	clean := make([]string, len(ids))
	for i, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			return fmt.Errorf("%w: each dish must appear once", ErrInvalidProductOrder)
		}
		seen[id] = true
		clean[i] = id
	}
	// ids are char(36), padded with spaces, so compare trimmed.
	_, err := r.db.Exec(ctx, `
		UPDATE food_products p
		SET sort_order = x.ord - 1, last_updated_on = NOW()
		FROM unnest($1::text[]) WITH ORDINALITY AS x(id, ord)
		WHERE trim(p.id) = x.id`, clean)
	if err != nil {
		return fmt.Errorf("set dish order: %w", err)
	}
	return nil
}
