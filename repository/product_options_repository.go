package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Limits on what a partner can save as one dish's customer choices.
const (
	MaxOptionGroups      = 20
	MaxOptionsPerGroup   = 30
	MaxOptionPriceDelta  = 10000.0
	maxOptionLabelLength = 100
)

// ErrInvalidOptions is returned (wrapped) when the choices sent by a
// partner can't be saved as given; its message says why.
var ErrInvalidOptions = errors.New("invalid options")

// OptionInput is one choice inside a group, as the partner app sends it.
// ID is empty for a new option.
type OptionInput struct {
	ID         string  `json:"id"`
	Label      string  `json:"label"`
	PriceDelta float64 `json:"price_delta"`
	IsActive   bool    `json:"is_active"`
}

// OptionGroupInput is one group of choices ("Portion", "Add-ons"). Selection
// is "single" (the customer picks one) or "multi" (any number).
type OptionGroupInput struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	Selection  string        `json:"selection"`
	IsRequired bool          `json:"is_required"`
	IsActive   bool          `json:"is_active"`
	Options    []OptionInput `json:"options"`
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidOptions, fmt.Sprintf(format, args...))
}

func validateOptionGroups(groups []OptionGroupInput) error {
	if len(groups) > MaxOptionGroups {
		return invalid("at most %d groups", MaxOptionGroups)
	}
	for i := range groups {
		g := &groups[i]
		g.Name = strings.TrimSpace(g.Name)
		if g.Name == "" || len(g.Name) > maxOptionLabelLength {
			return invalid("every group needs a name of up to %d characters", maxOptionLabelLength)
		}
		if g.Selection != "single" && g.Selection != "multi" {
			return invalid("selection must be single or multi")
		}
		if len(g.Options) == 0 || len(g.Options) > MaxOptionsPerGroup {
			return invalid("%q needs between 1 and %d options", g.Name, MaxOptionsPerGroup)
		}
		for j := range g.Options {
			o := &g.Options[j]
			o.Label = strings.TrimSpace(o.Label)
			if o.Label == "" || len(o.Label) > maxOptionLabelLength {
				return invalid("every option needs a name of up to %d characters", maxOptionLabelLength)
			}
			if o.PriceDelta < 0 || o.PriceDelta > MaxOptionPriceDelta {
				return invalid("%q: extra price must be between 0 and %.0f", o.Label, MaxOptionPriceDelta)
			}
		}
	}
	return nil
}

// VendorProductOptionGroups lists one product's choice groups for its
// partner: switched-off groups and options included (so they can be turned
// back on), removed ones left out, in the order customers see them.
func (r *StorefrontRepository) VendorProductOptionGroups(ctx context.Context, productID string) ([]map[string]any, error) {
	rows, err := r.db.Query(ctx, `
		SELECT g.id, g.name, g.selection, g.is_required, g.is_active,
		       COALESCE(jsonb_agg(jsonb_build_object(
		           'id', o.id,
		           'label', o.label,
		           'price_delta', o.price_delta::float8,
		           'is_active', o.is_active
		       ) ORDER BY o.sort_order, o.label)
		       FILTER (WHERE o.id IS NOT NULL), '[]'::jsonb) AS options
		FROM product_option_groups g
		LEFT JOIN product_options o ON o.group_id = g.id AND o.removed_at IS NULL
		WHERE g.product_id = $1 AND g.removed_at IS NULL
		GROUP BY g.id, g.name, g.selection, g.is_required, g.is_active, g.sort_order
		ORDER BY g.sort_order, g.name`, productID)
	if err != nil {
		return nil, fmt.Errorf("query option groups of %s: %w", productID, err)
	}
	return collectMaps(rows)
}

// OwnerOptionGroups lists the choice groups on every dish userID sells (their
// restaurant's or grocery store's), each with its dish, for the Menu's
// Add-ons tab. Removed groups and options are left out; dishes no longer on
// sale are kept, since their choices come back with them.
func (r *StorefrontRepository) OwnerOptionGroups(ctx context.Context, userID string) ([]map[string]any, error) {
	rows, err := r.db.Query(ctx, `
		SELECT btrim(p.id) AS product_id, coalesce(p.name, '') AS product_name, p.category_id,
		       g.id, g.name, g.selection, g.is_required, g.is_active,
		       COALESCE(jsonb_agg(jsonb_build_object(
		           'id', o.id,
		           'label', o.label,
		           'price_delta', o.price_delta::float8,
		           'is_active', o.is_active
		       ) ORDER BY o.sort_order, o.label)
		       FILTER (WHERE o.id IS NOT NULL), '[]'::jsonb) AS options
		FROM product_option_groups g
		JOIN food_products p ON btrim(p.id) = btrim(g.product_id)
		LEFT JOIN restaurants rs ON rs.id = p.restaurant_id
		LEFT JOIN grocery_profiles gp ON gp.id = p.outlet_id
		LEFT JOIN product_options o ON o.group_id = g.id AND o.removed_at IS NULL
		WHERE g.removed_at IS NULL
		  AND (btrim(coalesce(rs.created_by, '')) = btrim($1) OR btrim(coalesce(gp.user_id, '')) = btrim($1))
		GROUP BY p.id, p.name, p.category_id, g.id, g.name, g.selection, g.is_required, g.is_active, g.sort_order
		ORDER BY p.name, g.sort_order, g.name`, userID)
	if err != nil {
		return nil, fmt.Errorf("query option groups of %s: %w", userID, err)
	}
	return collectMaps(rows)
}

// SaveProductOptionGroups makes groups the product's full set of choices, in
// one transaction: groups and options with a known id are updated, ones
// without an id are added, and existing ones that aren't sent are removed
// (kept with removed_at and switched off, since carts may hold their ids).
// The order sent is the order customers see. An id that isn't one of this
// product's is rejected, so a partner can't touch another seller's choices.
func (r *StorefrontRepository) SaveProductOptionGroups(ctx context.Context, productID string, groups []OptionGroupInput) error {
	if err := validateOptionGroups(groups); err != nil {
		return err
	}
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	ownedGroups, err := idSet(ctx, tx, `SELECT id FROM product_option_groups WHERE product_id = $1 AND removed_at IS NULL`, productID)
	if err != nil {
		return err
	}
	ownedOptions, err := idSet(ctx, tx, `
		SELECT o.id FROM product_options o JOIN product_option_groups g ON g.id = o.group_id
		WHERE g.product_id = $1 AND o.removed_at IS NULL AND g.removed_at IS NULL`, productID)
	if err != nil {
		return err
	}

	keptGroups := []string{}
	keptOptions := []string{}
	for gi, g := range groups {
		groupID := g.ID
		if groupID == "" {
			groupID = GetIdToRecord("OPTG_")
			if _, err := tx.Exec(ctx, `
				INSERT INTO product_option_groups (id, product_id, name, selection, is_required, sort_order, is_active)
				VALUES ($1, $2, $3, $4, $5, $6, $7)`,
				groupID, productID, g.Name, g.Selection, g.IsRequired, gi, g.IsActive); err != nil {
				return fmt.Errorf("add group %q: %w", g.Name, err)
			}
		} else {
			if !ownedGroups[groupID] {
				return invalid("group %s is not one of this dish's", groupID)
			}
			if _, err := tx.Exec(ctx, `
				UPDATE product_option_groups
				SET name = $2, selection = $3, is_required = $4, sort_order = $5, is_active = $6, last_updated_on = NOW()
				WHERE id = $1`,
				groupID, g.Name, g.Selection, g.IsRequired, gi, g.IsActive); err != nil {
				return fmt.Errorf("update group %q: %w", g.Name, err)
			}
		}
		keptGroups = append(keptGroups, groupID)

		for oi, o := range g.Options {
			optionID := o.ID
			if optionID == "" {
				optionID = GetIdToRecord("OPT_")
				if _, err := tx.Exec(ctx, `
					INSERT INTO product_options (id, group_id, label, price_delta, sort_order, is_active)
					VALUES ($1, $2, $3, $4, $5, $6)`,
					optionID, groupID, o.Label, o.PriceDelta, oi, o.IsActive); err != nil {
					return fmt.Errorf("add option %q: %w", o.Label, err)
				}
			} else {
				if !ownedOptions[optionID] {
					return invalid("option %s is not one of this dish's", optionID)
				}
				// An option may move to another group of the same dish.
				if _, err := tx.Exec(ctx, `
					UPDATE product_options
					SET group_id = $2, label = $3, price_delta = $4, sort_order = $5, is_active = $6, last_updated_on = NOW()
					WHERE id = $1`,
					optionID, groupID, o.Label, o.PriceDelta, oi, o.IsActive); err != nil {
					return fmt.Errorf("update option %q: %w", o.Label, err)
				}
			}
			keptOptions = append(keptOptions, optionID)
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE product_options o SET removed_at = NOW(), is_active = false, last_updated_on = NOW()
		FROM product_option_groups g
		WHERE g.id = o.group_id AND g.product_id = $1 AND o.removed_at IS NULL AND NOT (o.id = ANY($2))`,
		productID, keptOptions); err != nil {
		return fmt.Errorf("remove options: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE product_option_groups SET removed_at = NOW(), is_active = false, last_updated_on = NOW()
		WHERE product_id = $1 AND removed_at IS NULL AND NOT (id = ANY($2))`,
		productID, keptGroups); err != nil {
		return fmt.Errorf("remove groups: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func idSet(ctx context.Context, tx pgx.Tx, query string, args ...any) (map[string]bool, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list ids: %w", err)
	}
	defer rows.Close()
	set := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan id: %w", err)
		}
		set[id] = true
	}
	return set, rows.Err()
}
