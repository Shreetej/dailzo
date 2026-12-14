package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"dailzo/models"
	"dailzo/pkg/market"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// StorefrontRepository backs the customer-facing storefront: catalog browse,
// server-side cart, checkout, order history, complaints and refunds. It returns
// map[string]any rows (via pgx.RowToMap) so the JSON contract stays flexible and
// aligns directly with the Flutter models.
type StorefrontRepository struct {
	db *pgxpool.Pool
	// Fees and VAT are a server-side policy, not client input — see
	// BillingRepository.QuoteCart, which both the quote endpoint and Checkout
	// price through.
	billing *BillingRepository
}

func NewStorefrontRepository(db *pgxpool.Pool) *StorefrontRepository {
	return &StorefrontRepository{db: db, billing: NewBillingRepository(db)}
}

func collectMaps(rows pgx.Rows) ([]map[string]any, error) {
	defer rows.Close()
	out, err := pgx.CollectRows(rows, pgx.RowToMap)
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out, nil
}

// ─── Catalog ────────────────────────────────────────────────────────────────

func (r *StorefrontRepository) GetCategories(ctx context.Context, kind string) ([]map[string]any, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, name, kind, parent_id, image_url, description, sort_order,
		       restaurant_id, outlet_id, is_active, department
		FROM categories
		WHERE kind = $1 AND is_active = true
		ORDER BY sort_order, name`, kind)
	if err != nil {
		return nil, err
	}
	return collectMaps(rows)
}

// GetProducts returns products filtered by optional category, outlet, restaurant and search text.
func (r *StorefrontRepository) GetProducts(ctx context.Context, categoryID, outletID, restaurantID, q string) ([]map[string]any, error) {
	// LEFT JOINs + the trailing AND clauses exclude products belonging to a
	// restaurant/grocery outlet whose vendor registration hasn't been
	// approved yet (is_active = false). A product with neither restaurant_id
	// nor outlet_id set (shouldn't normally happen) is left visible rather
	// than silently dropped.
	query := `
		SELECT fp.id, fp.name, fp.description, fp.category, fp.category_id, fp.kind, fp.type::text AS type,
		       fp.price::float8 AS price, fp.image_url, fp.is_active,
		       fp.stock_quantity, fp.is_promo, fp.promo_price::float8 AS promo_price,
		       fp.brand, fp.unit, fp.weight::float8 AS weight, fp.outlet_id, fp.restaurant_id,
		       fp.available_times::text AS available_times
		FROM food_products fp
		LEFT JOIN restaurants r ON fp.restaurant_id = r.id
		LEFT JOIN grocery_profiles gp ON fp.outlet_id = gp.id
		WHERE fp.is_active = true
		  AND (fp.restaurant_id IS NULL OR r.is_active = true)
		  AND (fp.outlet_id IS NULL OR gp.is_active = true)
		  AND NOT EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type IN ('restaurant', 'grocery')
		                  AND a.partner_id IN (fp.restaurant_id, fp.outlet_id) AND a.action = 'stop_orders'
		                  AND ` + liveActionSQL + `)`
	args := []any{}
	i := 1
	if categoryID != "" {
		query += fmt.Sprintf(" AND fp.category_id = $%d", i)
		args = append(args, categoryID)
		i++
	}
	if outletID != "" {
		query += fmt.Sprintf(" AND fp.outlet_id = $%d", i)
		args = append(args, outletID)
		i++
	}
	if restaurantID != "" {
		query += fmt.Sprintf(" AND fp.restaurant_id = $%d", i)
		args = append(args, restaurantID)
		i++
	}
	if q != "" {
		query += fmt.Sprintf(" AND (fp.name ILIKE $%d OR fp.description ILIKE $%d)", i, i)
		args = append(args, "%"+q+"%")
		i++
	}
	// High cap so the customer app can pull the whole catalog in one call to
	// build the home/grocery views; category/restaurant-filtered calls return
	// far fewer rows anyway.
	query += " ORDER BY fp.sort_order, fp.name LIMIT 5000"
	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	products, err := collectMaps(rows)
	if err != nil {
		return nil, err
	}
	annotateDishTimes(products, clockNow())
	open, err := r.storesOpen(ctx, clockNow())
	if err != nil {
		return nil, err
	}
	for _, p := range products {
		id, _ := p["restaurant_id"].(string)
		if id == "" {
			id, _ = p["outlet_id"].(string)
		}
		s, ok := open[strings.TrimSpace(id)]
		if !ok {
			s = StoreOpen{Open: true}
		}
		p["store_open"] = s.Open
		p["store_closed_reason"] = s.ClosedReason
		p["store_opens_at"] = s.OpensAt
		// Only grocery stores count stock; a dish is in while it's on.
		p["in_stock"] = p["kind"] != "grocery" || toInt(p["stock_quantity"]) > 0
	}
	return products, nil
}

// clockNow is the current time; tests replace it.
var clockNow = time.Now

// annotateDishTimes tells customers which dishes they can order now: each
// row gets available_now (and available_from / available_from_day when not),
// available_times becomes the parsed times (or nil), and dishes outside their
// times move after the others, keeping the partner's order within each part.
func annotateDishTimes(products []map[string]any, now time.Time) {
	loc := models.MarketLocation()
	for _, p := range products {
		raw, _ := p["available_times"].(string)
		times, err := models.ParseDishTimes([]byte(raw))
		if err != nil {
			times = nil // unreadable times never hide a dish
		}
		a := models.Availability(times, now, loc)
		p["available_times"] = times
		p["available_now"] = a.AvailableNow
		p["available_from"] = a.AvailableFrom
		p["available_from_day"] = a.AvailableFromDay
	}
	sort.SliceStable(products, func(i, j int) bool {
		return products[i]["available_now"] == true && products[j]["available_now"] != true
	})
}

// checkDishTimes refuses a dish outside the times its partner set.
func checkDishTimes(name, rawTimes string, now time.Time) error {
	times, err := models.ParseDishTimes([]byte(rawTimes))
	if err != nil || times == nil {
		return nil
	}
	if a := models.Availability(times, now, models.MarketLocation()); !a.AvailableNow {
		return &DishNotAvailableError{Dish: name, DishAvailability: a}
	}
	return nil
}

// GetRestaurants lists seeded restaurants for the food home / detail lookup.
func (r *StorefrontRepository) GetRestaurants(ctx context.Context) ([]map[string]any, error) {
	// Restaurants Trdin stopped taking orders from are left out too: the
	// customer app has no "closed" state to show them in.
	// is_active excludes restaurants whose vendor registration hasn't been
	// approved yet (see repository/registration_repository.go
	// createOperationalProfile) — this query previously had no filter at
	// all, so an unapproved restaurant was visible to every customer the
	// moment its owner submitted registration.
	// rating/total_ratings are returned so the apps can show the real score.
	// They were absent, which is why the customer app fell back to a
	// hardcoded "4.2 (100)" on every restaurant card.
	rows, err := r.db.Query(ctx, `
		SELECT id, name, image_path, cuisines, delivery_time, location, address,
		       COALESCE(rating, 0)::float8 AS rating,
		       COALESCE(total_ratings, 0)  AS total_ratings
		FROM restaurants r
		WHERE is_active = true
		  AND NOT EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type = 'restaurant' AND a.partner_id = r.id
		                  AND a.action = 'stop_orders' AND `+liveActionSQL+`)
		ORDER BY name`)
	if err != nil {
		return nil, err
	}
	list, err := collectMaps(rows)
	if err != nil {
		return nil, err
	}
	open, err := r.storesOpen(ctx, clockNow())
	if err != nil {
		return nil, err
	}
	annotateStoresOpen(list, "id", open)
	return list, nil
}

// PopularParams bounds the popularity window: 1–90 days, 1–30 rows. Out of
// range values fall back to the defaults (30 days, 10 rows).
func PopularParams(days, limit int) (int, int) {
	if days < 1 || days > 90 {
		days = 30
	}
	if limit < 1 || limit > 30 {
		limit = 10
	}
	return days, limit
}

// GetPopular ranks restaurants by order count and products by units sold over
// the last [days] days, from real (non-cancelled) orders. It is what the
// customer app's "Popular near you" and "Best sellers" sections are sorted by.
func (r *StorefrontRepository) GetPopular(ctx context.Context, days, limit int) (map[string]any, error) {
	days, limit = PopularParams(days, limit)

	restRows, err := r.db.Query(ctx, `
		SELECT o.restaurant_id, COUNT(*) AS orders
		FROM orders o
		WHERE COALESCE(o.restaurant_id, '') <> ''
		  AND o.status NOT ILIKE '%cancel%'
		  AND o.order_date >= NOW() - make_interval(days => $1)
		GROUP BY o.restaurant_id
		ORDER BY orders DESC, o.restaurant_id
		LIMIT $2`, days, limit)
	if err != nil {
		return nil, fmt.Errorf("popular restaurants: %w", err)
	}
	restaurants, err := collectMaps(restRows)
	if err != nil {
		return nil, fmt.Errorf("popular restaurants: %w", err)
	}

	// Line items live in orders.items (jsonb); order_items is unused by
	// checkout. product_id is trimmed because older rows carry padding.
	prodRows, err := r.db.Query(ctx, `
		SELECT TRIM(i->>'product_id') AS product_id,
		       SUM(COALESCE((i->>'quantity')::int, 0)) AS quantity
		FROM orders o
		CROSS JOIN LATERAL jsonb_array_elements(
			CASE WHEN jsonb_typeof(o.items) = 'array' THEN o.items ELSE '[]'::jsonb END
		) AS i
		WHERE o.status NOT ILIKE '%cancel%'
		  AND o.order_date >= NOW() - make_interval(days => $1)
		  AND COALESCE(TRIM(i->>'product_id'), '') <> ''
		GROUP BY 1
		ORDER BY quantity DESC, product_id
		LIMIT $2`, days, limit)
	if err != nil {
		return nil, fmt.Errorf("popular products: %w", err)
	}
	products, err := collectMaps(prodRows)
	if err != nil {
		return nil, fmt.Errorf("popular products: %w", err)
	}

	return map[string]any{
		"days":        days,
		"restaurants": restaurants,
		"products":    products,
	}, nil
}

// ─── Cart (server-side, per user) ─────────────────────────────────────────────

// GetCart returns cart lines joined to product/variant details.
func (r *StorefrontRepository) GetCart(ctx context.Context, userID, cartType string) ([]map[string]any, error) {
	// The selected options come back both as raw ids (so the client can
	// re-open the line for editing) and as a priced, ordered label list, so a
	// restored cart shows "Large, Extra cheese" without a second round trip.
	rows, err := r.db.Query(ctx, `
		SELECT ci.id, ci.cart_type, ci.product_id, ci.variant_id, ci.quantity,
		       fp.name, fp.image_url, fp.price::float8 AS price,
		       fp.promo_price::float8 AS promo_price, fp.is_promo, fp.unit, fp.weight::float8 AS weight, fp.brand,
		       fp.restaurant_id, coalesce(rs.name, '') AS restaurant_name,
		       pv.variant_name, pv.price::float8 AS variant_price,
		       ci.selected_option_ids,
		       COALESCE(opt.options, '[]'::jsonb) AS selected_options,
		       COALESCE(opt.delta, 0)::float8     AS options_delta
		FROM cart_items ci
		JOIN food_products fp ON fp.id = ci.product_id
		LEFT JOIN restaurants rs ON rs.id = fp.restaurant_id
		LEFT JOIN product_variants pv ON pv.id = ci.variant_id AND pv.product_id = ci.product_id AND pv.is_active
		LEFT JOIN LATERAL (
		    SELECT jsonb_agg(jsonb_build_object(
		               'id', po.id, 'label', po.label,
		               'price_delta', po.price_delta::float8,
		               'group', g.name) ORDER BY g.sort_order, po.sort_order) AS options,
		           sum(po.price_delta) AS delta
		    FROM product_options po
		    JOIN product_option_groups g ON g.id = po.group_id
		    WHERE po.id IN (SELECT jsonb_array_elements_text(ci.selected_option_ids))
		      AND g.product_id = ci.product_id
		) opt ON TRUE
		WHERE ci.user_id = $1 AND ci.cart_type = $2
		ORDER BY ci.added_on`, userID, cartType)
	if err != nil {
		return nil, err
	}
	return collectMaps(rows)
}

// CartOtherRestaurantError means the food cart already holds dishes from
// another restaurant. A food cart holds one restaurant: a cart with two used
// to become one order that only the first restaurant saw.
type CartOtherRestaurantError struct {
	Restaurant string // the restaurant already in the cart
}

func (e *CartOtherRestaurantError) Error() string {
	return "food cart already has dishes from " + e.Restaurant
}

// otherCartRestaurant returns the name of the restaurant already in the
// user's food cart when it isn't the one selling productID, else "".
func (r *StorefrontRepository) otherCartRestaurant(ctx context.Context, userID, productID string) (string, error) {
	var name string
	err := r.db.QueryRow(ctx, `
		SELECT coalesce(rs.name, '')
		FROM cart_items ci
		JOIN food_products fp ON fp.id = ci.product_id
		LEFT JOIN restaurants rs ON rs.id = fp.restaurant_id
		WHERE ci.user_id = $1 AND ci.cart_type = 'food' AND fp.restaurant_id IS NOT NULL
		  AND fp.restaurant_id IS DISTINCT FROM (SELECT restaurant_id FROM food_products WHERE trim(id) = trim($2))
		LIMIT 1`, userID, productID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("check cart restaurant: %w", err)
	}
	if name == "" {
		name = "another restaurant"
	}
	return name, nil
}

// linesType is "food" or "grocery" when every cart line is of that type,
// and "mixed" when they differ.
func linesType(cart []map[string]any) string {
	kind := ""
	for _, line := range cart {
		t := strings.TrimSpace(strVal(line["line_type"]))
		switch {
		case kind == "":
			kind = t
		case t != kind:
			return "mixed"
		}
	}
	if kind != "food" && kind != "grocery" {
		return "mixed"
	}
	return kind
}

// ErrBadVariant: the variant isn't one of the product's own, offered now.
var ErrBadVariant = errors.New("this option isn't available for the product")

// BadChoicesError: the picked options break a group's rule (a required group
// left empty, or more than one pick where only one is allowed).
type BadChoicesError struct{ Group string }

func (e *BadChoicesError) Error() string { return e.Group }

// checkOptionChoices checks picks against the product's live option groups.
// Ids that are not (or no longer) offered are left out at checkout, as
// before, so they don't fail here.
func (r *StorefrontRepository) checkOptionChoices(ctx context.Context, productID string, picked []string) error {
	rows, err := r.db.Query(ctx, `
		SELECT g.id, g.name, g.selection, g.is_required, o.id
		FROM product_option_groups g
		LEFT JOIN product_options o
		  ON o.group_id = g.id AND o.is_active AND o.removed_at IS NULL
		WHERE trim(g.product_id) = trim($1) AND g.is_active AND g.removed_at IS NULL`, productID)
	if err != nil {
		return fmt.Errorf("read option groups: %w", err)
	}
	defer rows.Close()
	type group struct {
		name     string
		single   bool
		required bool
		hasOpts  bool
	}
	groups := map[string]*group{}
	optGroup := map[string]string{}
	for rows.Next() {
		var gid, name, sel string
		var req bool
		var oid *string
		if err := rows.Scan(&gid, &name, &sel, &req, &oid); err != nil {
			return fmt.Errorf("read option groups: %w", err)
		}
		g := groups[gid]
		if g == nil {
			g = &group{name: name, single: sel == "single", required: req}
			groups[gid] = g
		}
		if oid != nil {
			g.hasOpts = true
			optGroup[strings.TrimSpace(*oid)] = gid
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read option groups: %w", err)
	}
	count := map[string]int{}
	seen := map[string]bool{}
	for _, raw := range picked {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if gid, ok := optGroup[id]; ok {
			count[gid]++
		}
	}
	for gid, g := range groups {
		if g.single && count[gid] > 1 {
			return &BadChoicesError{Group: "pick one " + g.name}
		}
		// A required group with nothing left to pick can't be kept.
		if g.required && g.hasOpts && count[gid] == 0 {
			return &BadChoicesError{Group: "pick " + g.name}
		}
	}
	return nil
}

// AddCartItem upserts a line. Two lines for the same product with different
// option selections are different lines, so the selection participates in the
// conflict key alongside (user, type, product, variant).
func (r *StorefrontRepository) AddCartItem(
	ctx context.Context,
	userID, cartType, productID, variantID string,
	qty int,
	selectedOptionIDs []string,
) (string, error) {
	if qty <= 0 {
		qty = 1
	}
	id := GetIdToRecord("CART")
	var variant any
	if variantID != "" {
		variant = variantID
	}

	// Sorted + de-duplicated so the same choices always hash identically —
	// otherwise picking "cheese, gravy" and "gravy, cheese" would create two
	// separate lines for the same thing.
	optionsJSON, err := canonicalOptionIDsJSON(selectedOptionIDs)
	if err != nil {
		return "", err
	}

	var name, rawTimes string
	err = r.db.QueryRow(ctx, `
		SELECT name, coalesce(available_times::text, '')
		FROM food_products WHERE trim(id) = trim($1)`, productID).Scan(&name, &rawTimes)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read dish times: %w", err)
	}
	if err := checkDishTimes(name, rawTimes, clockNow()); err != nil {
		return "", err
	}
	var storeID string
	if err := r.db.QueryRow(ctx, `SELECT coalesce(restaurant_id, outlet_id, '') FROM food_products WHERE trim(id) = trim($1)`,
		productID).Scan(&storeID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("read dish store: %w", err)
	}
	if storeID != "" {
		store, open, err := StoreOpenNow(ctx, r.db, storeID, clockNow())
		if err != nil {
			return "", err
		}
		if !open.Open {
			return "", &StoreClosedError{Store: store, StoreOpen: open}
		}
	}

	// A size or pack must be one of this product's own, still offered: a
	// variant of some other product used to set this one's price.
	if variantID != "" {
		var ok bool
		if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM product_variants
			WHERE id = $1 AND trim(product_id) = trim($2) AND is_active)`, variantID, productID).Scan(&ok); err != nil {
			return "", fmt.Errorf("read variant: %w", err)
		}
		if !ok {
			return "", ErrBadVariant
		}
	}

	// The choices must keep the store's rules: one pick in a pick-one group
	// (size), and a pick in every required group. The app checks too, but
	// the server took a dish with no size, or both Regular and Large.
	if err := r.checkOptionChoices(ctx, productID, selectedOptionIDs); err != nil {
		return "", err
	}

	// A grocery item can't go past what the store has left.
	have, err := inCartQty(ctx, r.db, userID, productID, "")
	if err != nil {
		return "", err
	}
	if err := checkStock(ctx, r.db, productID, have+qty); err != nil {
		return "", err
	}

	if cartType == "food" {
		if other, err := r.otherCartRestaurant(ctx, userID, productID); err != nil {
			return "", err
		} else if other != "" {
			return "", &CartOtherRestaurantError{Restaurant: other}
		}
	}

	_, err = r.db.Exec(ctx, `
		INSERT INTO cart_items (id, user_id, cart_type, product_id, variant_id, quantity, selected_option_ids, added_on, last_updated_on)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)
		ON CONFLICT (user_id, cart_type, product_id, COALESCE(variant_id, ''::bpchar), md5(selected_option_ids::text))
		DO UPDATE SET quantity = least(cart_items.quantity + EXCLUDED.quantity, 99),
		              last_updated_on = EXCLUDED.last_updated_on`,
		id, userID, cartType, productID, variant, qty, optionsJSON, time.Now())
	return id, err
}

// canonicalOptionIDsJSON normalises a selection into the JSONB array stored on
// the cart line: trimmed, de-duplicated and sorted.
func canonicalOptionIDsJSON(ids []string) (string, error) {
	seen := map[string]bool{}
	clean := make([]string, 0, len(ids))
	for _, raw := range ids {
		v := strings.TrimSpace(raw)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		clean = append(clean, v)
	}
	sort.Strings(clean)

	encoded, err := json.Marshal(clean)
	if err != nil {
		return "", fmt.Errorf("failed to encode option selection: %w", err)
	}
	return string(encoded), nil
}

// SetCartItemQty sets an absolute quantity on one of the user's own cart
// lines; qty<=0 deletes the line.
func (r *StorefrontRepository) SetCartItemQty(ctx context.Context, userID, itemID string, qty int) error {
	if qty <= 0 {
		return r.DeleteCartItem(ctx, userID, itemID)
	}
	var productID string
	err := r.db.QueryRow(ctx, `SELECT product_id FROM cart_items WHERE id = $1 AND user_id = $2`, itemID, userID).Scan(&productID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrCartItemNotFound
	}
	if err != nil {
		return fmt.Errorf("read cart item: %w", err)
	}
	others, err := inCartQty(ctx, r.db, userID, productID, itemID)
	if err != nil {
		return err
	}
	if err := checkStock(ctx, r.db, productID, others+qty); err != nil {
		return err
	}
	tag, err := r.db.Exec(ctx,
		`UPDATE cart_items SET quantity = $2, last_updated_on = $3 WHERE id = $1 AND user_id = $4`,
		itemID, qty, time.Now(), userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrCartItemNotFound
	}
	return nil
}

// ErrCartItemNotFound: no such line in the caller's own cart.
var ErrCartItemNotFound = errors.New("that item isn't in your cart")

// DeleteCartItem removes one of the user's own cart lines.
func (r *StorefrontRepository) DeleteCartItem(ctx context.Context, userID, itemID string) error {
	tag, err := r.db.Exec(ctx, `DELETE FROM cart_items WHERE id = $1 AND user_id = $2`, itemID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrCartItemNotFound
	}
	return nil
}

func (r *StorefrontRepository) ClearCart(ctx context.Context, userID, cartType string) error {
	_, err := r.db.Exec(ctx,
		`DELETE FROM cart_items WHERE user_id = $1 AND cart_type = $2`, userID, cartType)
	return err
}

// ─── Checkout (cart → order, transactional) ───────────────────────────────────

// ErrDeliveryAddressRequired is returned by Checkout when the order has no
// delivery address.
var ErrDeliveryAddressRequired = errors.New("delivery address required")

// ErrCartManyRestaurants is returned by Checkout when the cart holds dishes
// from more than one restaurant (carts saved before AddCartItem refused
// that). Such a cart became one order that only the first restaurant saw.
var ErrCartManyRestaurants = errors.New("cart has dishes from more than one restaurant")

// cartRestaurantCount counts the different restaurants in the cart lines;
// grocery lines have none.
func cartRestaurantCount(cart []map[string]any) int {
	seen := map[string]bool{}
	for _, line := range cart {
		if id := strings.TrimSpace(strVal(line["restaurant_id"])); id != "" {
			seen[id] = true
		}
	}
	return len(seen)
}

// Checkout reads the user's server cart for cartType, snapshots it into an order,
// decrements product stock, clears the cart — all in one transaction.
func (r *StorefrontRepository) Checkout(ctx context.Context, userID string, meta map[string]any) (map[string]any, error) {
	// Every order is delivered, so it needs somewhere to go. The customer
	// app joined empty address fields with spaces, so a blank string of
	// spaces reached here and the order was placed with no address.
	if strings.TrimSpace(strVal(meta["delivery_address"])) == "" {
		return nil, ErrDeliveryAddressRequired
	}
	cartType, _ := meta["cart_type"].(string)
	if cartType == "" {
		cartType = "food"
	}
	// The apps present ONE cart ("Mix Food & Grocery in one order — one cart,
	// one delivery"), so an order can span both types. "mixed" takes every
	// line the user has; "food"/"grocery" keep the single-type behaviour for
	// any caller that still asks for it.
	mixed := cartType == "mixed" || cartType == "all"
	typeFilter := " AND ci.cart_type = $2"
	queryArgs := []any{userID, cartType}
	if mixed {
		typeFilter = ""
		queryArgs = []any{userID}
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	// fp.outlet_id / fp.restaurant_id come along so the order can record WHICH
	// vendor it belongs to. Grocery carts in particular never carried that:
	// the client only ever sends restaurant_name, groceries have no
	// restaurant row at all, and outlet_id was never written — so a grocery
	// order landed attributable to nobody and no grocery vendor could list
	// their own orders.
	rows, err := tx.Query(ctx, `
		SELECT ci.product_id, ci.variant_id, ci.quantity, ci.cart_type AS line_type,
		       fp.name, fp.image_url, fp.price::float8 AS price,
		       fp.promo_price::float8 AS promo_price, fp.is_promo,
		       fp.outlet_id, fp.restaurant_id, coalesce(rs.name, '') AS restaurant_name,
		       pv.variant_name, pv.price::float8 AS variant_price,
		       COALESCE(opt.labels, '[]'::jsonb) AS option_labels,
		       COALESCE(opt.delta, 0)::float8    AS options_delta,
		       coalesce(fp.available_times::text, '') AS available_times
		FROM cart_items ci
		JOIN food_products fp ON fp.id = ci.product_id
		LEFT JOIN restaurants rs ON rs.id = fp.restaurant_id
		LEFT JOIN product_variants pv ON pv.id = ci.variant_id AND pv.product_id = ci.product_id AND pv.is_active
		-- Price the customer's choices HERE, from product_options, rather than
		-- trusting anything the client sends. The uplift was previously lost
		-- entirely, so a customised line was billed at its base price.
		LEFT JOIN LATERAL (
		    SELECT jsonb_agg(jsonb_build_object(
		               'id', po.id, 'label', po.label,
		               'price_delta', po.price_delta::float8,
		               'group', g.name) ORDER BY g.sort_order, po.sort_order) AS labels,
		           sum(po.price_delta) AS delta
		    FROM product_options po
		    JOIN product_option_groups g ON g.id = po.group_id
		    WHERE po.id IN (SELECT jsonb_array_elements_text(ci.selected_option_ids))
		      AND g.product_id = ci.product_id
		      AND po.is_active AND g.is_active
		) opt ON TRUE
		WHERE ci.user_id = $1`+typeFilter, queryArgs...)
	if err != nil {
		return nil, err
	}
	cart, err := collectMaps(rows)
	if err != nil {
		return nil, err
	}
	if len(cart) == 0 {
		return nil, errors.New("cart is empty")
	}
	if cartRestaurantCount(cart) > 1 {
		return nil, ErrCartManyRestaurants
	}
	// A dish added at lunch can sit in the cart past its time.
	checkAt := clockNow()
	for _, line := range cart {
		if err := checkDishTimes(strVal(line["name"]), strVal(line["available_times"]), checkAt); err != nil {
			return nil, err
		}
	}

	items := make([]map[string]any, 0, len(cart))
	var subtotal float64
	// Pre-discount total, for the savings line on the bill.
	var mrpTotal float64
	restaurantName := strVal(meta["restaurant_name"])
	var firstImage string
	// The vendor this cart belongs to, taken from the products themselves
	// rather than trusted from the client. A cart is single-vendor by
	// construction (the apps clear it when switching store), so the first
	// non-empty value wins.
	var cartOutletID, cartRestaurantID string
	// Every vendor in the cart (a mixed cart spans two), for coupon scope.
	var cartVendorIDs []string
	for _, line := range cart {
		cartVendorIDs = append(cartVendorIDs,
			strVal(line["outlet_id"]), strVal(line["restaurant_id"]))
		if cartOutletID == "" {
			cartOutletID, _ = line["outlet_id"].(string)
		}
		if cartRestaurantID == "" {
			cartRestaurantID, _ = line["restaurant_id"].(string)
		}
		qty := toInt(line["quantity"])
		price := toFloat(line["price"])
		if line["variant_price"] != nil {
			price = toFloat(line["variant_price"])
		} else if b, ok := line["is_promo"].(bool); ok && b && line["promo_price"] != nil {
			price = toFloat(line["promo_price"])
		}
		// The chosen options are an uplift on whichever base price applies,
		// priced from product_options above. Without this the order recorded
		// the base price while the payment captured the customised one.
		optionsDelta := toFloat(line["options_delta"])
		price += optionsDelta

		// List price before any promo, with the same option uplift applied,
		// so savings compares like with like.
		mrp := toFloat(line["price"]) + optionsDelta
		if mrp < price {
			mrp = price
		}
		mrpTotal += mrp * float64(qty)

		subtotal += price * float64(qty)
		if firstImage == "" {
			firstImage, _ = line["image_url"].(string)
		}

		item := map[string]any{
			"product_id": line["product_id"],
			"name":       line["name"],
			"price":      price,
			"quantity":   qty,
			"variant":    line["variant_name"],
			"image_url":  line["image_url"],
			// Which vendor owes this line. A mixed food+grocery order spans
			// two vendors by design, and the order row has room for only one
			// (restaurant_id / outlet_id); without per-line attribution the
			// grocery half of such an order was invisible to the grocery
			// store, while the restaurant saw groceries it had not sold.
			// Trimmed: some id columns are bpchar, so a padded value would
			// never compare equal to the vendor's own id.
			"outlet_id":     strings.TrimSpace(strVal(line["outlet_id"])),
			"restaurant_id": strings.TrimSpace(strVal(line["restaurant_id"])),
		}
		// Carry the selection onto the order so the vendor knows what to make
		// and the line can be explained back to the customer.
		if labels, ok := line["option_labels"]; ok && labels != nil {
			item["options"] = labels
			item["options_delta"] = optionsDelta
		}
		items = append(items, item)
	}
	itemsJSON, _ := json.Marshal(items)

	// Fees and VAT are priced from the server's billing policy for this
	// market, NOT from the request body. The client used to send
	// delivery_fee and tax_amount — constants compiled into the app — and
	// this function accepted them, so the amount charged was whatever the
	// device claimed and could only be changed by shipping a new build.
	//
	// Only the tip is taken from the client: it is the customer's own choice,
	// and it is excluded from VAT below.
	// A store Trdin suspended or stopped taking orders from can't be ordered
	// from, whatever the customer's app still shows.
	for _, id := range cartVendorIDs {
		ok, err := SellerTakingOrders(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, ErrStoreNotAvailable
		}
		// Switched off by its owner, or outside its opening hours.
		name, open, err := StoreOpenNow(ctx, tx, id, checkAt)
		if err != nil {
			return nil, err
		}
		if !open.Open {
			return nil, &StoreClosedError{Store: name, StoreOpen: open}
		}
	}
	tip := toFloat(meta["tip"])
	if tip < 0 || tip > MaxTip || math.IsNaN(tip) {
		return nil, ErrBadTip
	}
	// Priced with the live market's fees and VAT, whatever region the app
	// sends: a region with no VAT used to make the order tax-free.
	billingCfg, err := r.billing.GetBillingConfig(ctx, market.Live().Code)
	if err != nil {
		return nil, fmt.Errorf("failed to price order: %w", err)
	}
	// The coupon is priced here from its code. A client-sent "discount" amount
	// is ignored: it used to be subtracted as-is, so any discount could be
	// claimed.
	couponCode := strings.TrimSpace(strVal(meta["coupon_code"]))
	coupon, err := resolveCoupon(ctx, tx, couponCode, cartVendorIDs, subtotal, time.Now())
	if err != nil {
		return nil, err
	}
	if coupon.Rejected != "" {
		return nil, ErrCouponNotApplicable
	}
	quote := r.billing.QuoteCart(ctx, billingCfg, subtotal, mrpTotal,
		coupon.Amount, tip, len(items))

	deliveryFee := quote.DeliveryFee + quote.HandlingFee + quote.SmallOrderFee
	tax := quote.Tax
	total := quote.Total
	subtotal = quote.Subtotal

	orderID := GetIdToRecord("ORDR")
	// The restaurant is the one the cart's own products belong to. A
	// client-sent restaurant_id used to override it, filing the order (and
	// the right to run it) under a store that sells none of it.
	restaurantID := cartRestaurantID
	now := time.Now()
	// Server-generated OTPs so they are stable and authoritative. delivery_otp
	// is the customer→partner handoff; pickup_otp is the restaurant→partner one.
	// Each is drawn on its own from crypto/rand: both used to come from the
	// same clock reading, so knowing one narrowed the other to 7 guesses.
	deliveryOTP, err := randomCode()
	if err != nil {
		return nil, err
	}
	pickupOTP, err := randomCode()
	if err != nil {
		return nil, err
	}

	// Name the order from the server's own records: the restaurant, or the
	// grocery store for a grocery-only order. The client's name was often
	// missing (cart lines restored from the server carry none) or a stand-in
	// such as "Trdin Mart", so orders showed as "Trdin".
	if name := sellerNameFor(ctx, tx, restaurantID, cartOutletID); name != "" {
		restaurantName = name
	}

	// The client only ever sends restaurant_name (not restaurant_id), so look
	// the restaurant's stated delivery_time ("30-40") up by name to compute a
	// real ETA instead of leaving estimated_delivery_time NULL forever.
	var restaurantDeliveryTime string
	if restaurantName != "" {
		_ = tx.QueryRow(ctx,
			`SELECT delivery_time FROM restaurants WHERE name = $1 LIMIT 1`,
			restaurantName).Scan(&restaurantDeliveryTime)
	}
	etaMinutes := parseDeliveryMinutes(restaurantDeliveryTime)
	estimatedDeliveryTime := now.Add(time.Duration(etaMinutes) * time.Minute)

	// The address's map pin, when the app sends one, so riders see how far
	// the drop is.
	var dropLat, dropLng *float64
	if la, ln, ok := mapPoint(meta["delivery_lat"], meta["delivery_lng"]); ok {
		dropLat, dropLng = &la, &ln
	}

	// Every store in the cart must deliver to the address's pin.
	if err := checkReach(ctx, tx, cartVendorIDs, dropLat, dropLng); err != nil {
		return nil, err
	}

	// The apps send every cart as "mixed". The order keeps what it really
	// holds, so the customer's grocery orders are filed as groceries.
	orderType := cartType
	if mixed {
		orderType = linesType(cart)
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO orders (id, user_id, restaurant_id, outlet_id, status, delivery_status, total_amount,
		                    order_date, cart_type, items, customer_name, restaurant_name,
		                    delivery_address, payment_method, tip, subtotal, delivery_fee,
		                    tax_amount, image_path, delivery_otp, pickup_otp, estimated_delivery_time,
		                    discount_amount, coupon_code, created_on, last_updated_on, drop_lat, drop_lng)
		VALUES ($1,$2,$3,$20,'pending',$23,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$21,$22,$5,$5,$24,$25)`,
		orderID, userID, nullIfEmpty(restaurantID), total, now, orderType, string(itemsJSON),
		strVal(meta["customer_name"]), restaurantName, strVal(meta["delivery_address"]),
		strVal(meta["payment_method"]), tip, subtotal, deliveryFee, tax, firstImage, deliveryOTP, pickupOTP,
		estimatedDeliveryTime, nullIfEmpty(cartOutletID), quote.Discount, nullIfEmpty(coupon.Code),
		initialDeliveryStatus, dropLat, dropLng)
	if err != nil {
		return nil, err
	}
	// Trdin credit is used first when the customer asks for it; the rider
	// collects only the rest.
	creditUsed := 0.0
	if b, _ := meta["use_credit"].(bool); b {
		if creditUsed, err = useCredit(ctx, tx, userID, orderID, total); err != nil {
			return nil, err
		}
	}

	// Take the grocery items off the stock; one that ran out since it went
	// in the cart stops the order.
	if err := takeStock(ctx, tx, cart); err != nil {
		return nil, err
	}

	// Clear exactly what was just ordered — both types for a mixed order.
	if mixed {
		_, err = tx.Exec(ctx, `DELETE FROM cart_items WHERE user_id = $1`, userID)
	} else {
		_, err = tx.Exec(ctx,
			`DELETE FROM cart_items WHERE user_id = $1 AND cart_type = $2`, userID, cartType)
	}
	if err != nil {
		return nil, err
	}

	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	// The store's Notifications list. No phone push: the app already rings
	// for a new order while it is open.
	pieces := 0
	for _, it := range items {
		pieces += max(toInt(it["quantity"]), 1)
	}
	rememberForStore(ctx, r.db, orderID, NotifOrders, "New order #"+orderNo(orderID),
		fmt.Sprintf("%d item(s) · %.2f · waiting for you", pieces, total))

	return map[string]any{
		"id": orderID, "orderId": orderID, "status": "pending",
		"total_amount": total, "orderAmt": total, "items": items,
		"cart_type": cartType, "restaurant_name": restaurantName,
		"delivery_otp": deliveryOTP, "estimated_delivery_time": estimatedDeliveryTime,
		"credit_used": creditUsed, "to_pay": math.Round((total-creditUsed)*100) / 100,
	}, nil
}

// ─── Orders (customer view) ───────────────────────────────────────────────────

func (r *StorefrontRepository) GetMyOrders(ctx context.Context, userID string) ([]map[string]any, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, user_id, restaurant_id, restaurant_name, status, delivery_status,
		       total_amount::float8 AS total_amount, subtotal::float8 AS subtotal,
		       delivery_fee::float8 AS delivery_fee, tax_amount::float8 AS tax_amount,
		       tip::float8 AS tip, order_date, cart_type, items, customer_name,
		       delivery_address, payment_method, image_path, delivery_otp,
		       estimated_delivery_time, accepted_at, cancel_asked_on, cancel_reason,
		       stock_asked_on, stock_items, stock_new_total::float8 AS stock_new_total, stock_answer, removed_items,
		       credit_used::float8 AS credit_used,
		       -- The customer's own stars, so the app stops asking for a rating
		       -- that was already given.
		       (SELECT rt.rating::float8 FROM ratings rt WHERE rt.order_id = orders.id AND rt.entity_type = 'delivery'
		        LIMIT 1) AS delivery_rating,
		       (SELECT rt.rating::float8 FROM ratings rt WHERE rt.order_id = orders.id AND rt.entity_type = 'restaurant'
		        LIMIT 1) AS food_rating
		FROM orders
		WHERE user_id = $1
		ORDER BY order_date DESC NULLS LAST LIMIT 100`, userID)
	if err != nil {
		return nil, err
	}
	return collectMaps(rows)
}

// GetAllOrders returns recent orders (vendor view), newest first, with the
// same rich snapshot (items, customer, totals). Optional status filter (empty
// = all). outletID, when non-empty, restricts results to that outlet or
// restaurant (matches either column, mirroring OrderRepository.GetOrdersWithFilters)
// so one vendor's login can't see another outlet's queue.
//
// Note: outletID is trusted as supplied by the caller — there is currently no
// server-side mapping from the authenticated user to the outlet(s) they own,
// so this filters what the client asks for rather than enforcing ownership.
// Closing that trust gap needs a real user->restaurant/outlet ownership table.
// orderSelectColumns is shared by the vendor-scoped and unscoped order reads
// so both return identical row shapes to the apps.
const orderSelectColumns = `
		SELECT id, user_id, restaurant_id, restaurant_name, status, delivery_status,
		       total_amount::float8 AS total_amount, subtotal::float8 AS subtotal,
		       delivery_fee::float8 AS delivery_fee, tax_amount::float8 AS tax_amount,
		       tip::float8 AS tip, order_date, cart_type, items, customer_name,
		       delivery_address, payment_method, image_path, pickup_otp,
		       prep_minutes, accepted_at,
		       -- Who is collecting the order and how far they are, so the
		       -- store's card stops saying "a rider will be assigned soon"
		       -- once one has taken it or is standing at the counter.
		       (SELECT coalesce(nullif(trim(dp.name), ''), nullif(trim(concat_ws(' ', u.first_name, u.last_name)), ''))
		          FROM users u LEFT JOIN delivery_profiles dp ON dp.user_id = u.id
		         WHERE u.id = o.delivery_person_id LIMIT 1) AS rider_name,
		       CASE
		         WHEN o.delivery_person_id IS NULL OR o.status <> 'ready' THEN NULL
		         WHEN EXISTS (SELECT 1 FROM delivery_trace_events e
		                       WHERE e.order_id = o.id AND e.status = '` + StoreArrivalStatus + `') THEN 'reached_restaurant'
		         ELSE 'on_the_way_to_collect'
		       END AS rider_stage,
		       -- For the store's order page: the discount on the bill, the
		       -- customer's first name and last initial (not their phone or
		       -- surname), how many orders they have placed with this store
		       -- up to this one, and the store's commission rate, so the page
		       -- can show what the store gets.
		       coalesce(o.discount_amount, 0)::float8 AS discount_amount,
		       o.stock_asked_on, o.stock_answer, o.stock_items,
		       (SELECT nullif(trim(concat_ws(' ', nullif(trim(u.first_name), ''),
		                 CASE WHEN nullif(trim(u.last_name), '') IS NULL THEN NULL
		                      -- An Arabic surname's initial skips "ال" (the): الشمري
		                      -- is "ش.", not "ا." (which read as "!.").
		                      ELSE left(coalesce(nullif(regexp_replace(trim(u.last_name), '^ال', ''), ''), trim(u.last_name)), 1) || '.' END)), '')
		          FROM users u WHERE u.id = o.user_id) AS customer_first_name,
		       (SELECT count(*)::int FROM orders o2
		         WHERE o2.user_id = o.user_id AND o2.status <> 'cancelled'
		           AND coalesce(o2.restaurant_id, o2.outlet_id) = coalesce(o.restaurant_id, o.outlet_id)
		           AND coalesce(o2.order_date, o2.created_on) <= coalesce(o.order_date, o.created_on)) AS customer_orders_here,
		       coalesce((SELECT rs.commission_rate FROM restaurants rs WHERE rs.id = o.restaurant_id),
		                (SELECT g.commission_rate FROM grocery_profiles g WHERE g.id = o.outlet_id), 15)::float8 AS commission_rate`

// GetVendorOrders lists orders belonging to one vendor. scope is the caller's
// own businesses/outlets and is always applied; outletID, when given, narrows
// further within that scope (the controller has already checked it is one of
// the caller's). A vendor who owns nothing gets an empty list, never the
// unfiltered table.
func (r *StorefrontRepository) GetVendorOrders(
	ctx context.Context,
	status, outletID string,
	scope VendorScope,
) ([]map[string]any, error) {
	if scope.IsEmpty() {
		return []map[string]any{}, nil
	}

	// Match the caller's full id set against BOTH columns — see
	// VendorScope.AllIDs: a grocery store's id is a "business" id but is
	// written to orders.outlet_id, so pairing each set with one column hid
	// every grocery order from its own store.
	// The order's own columns name at most one vendor, so a mixed order would
	// otherwise reach only whichever vendor happened to be first in the cart.
	// The items snapshot carries each line's vendor, so match that as well.
	query := orderSelectColumns + ` FROM orders o`
	conditions := []string{`(
		o.restaurant_id = ANY($1) OR o.outlet_id = ANY($1)
		OR EXISTS (
		    SELECT 1 FROM jsonb_array_elements(COALESCE(o.items, '[]'::jsonb)) line
		    WHERE line->>'outlet_id' = ANY($1) OR line->>'restaurant_id' = ANY($1)
		)
	)`}
	args := []any{scope.AllIDs()}

	if status != "" {
		args = append(args, status)
		conditions = append(conditions, fmt.Sprintf("status = $%d", len(args)))
	}
	if outletID != "" {
		// An outlet belongs to a business, and orders are attributed to
		// whichever of the two the product named — a restaurant's dishes carry
		// its restaurant_id, not the id of the outlet that cooks them. Narrow
		// to the outlet AND its parent business, or asking for "this outlet's
		// orders" returned nothing for every restaurant vendor.
		args = append(args, outletID)
		conditions = append(conditions, fmt.Sprintf(`(
			o.restaurant_id = $%[1]d OR o.outlet_id = $%[1]d
			OR o.restaurant_id = (SELECT restaurant_id FROM vendor_outlets WHERE id = $%[1]d)
			OR EXISTS (
			    SELECT 1 FROM jsonb_array_elements(COALESCE(o.items, '[]'::jsonb)) line
			    WHERE line->>'outlet_id' = $%[1]d
			       OR line->>'restaurant_id' = $%[1]d
			       OR line->>'restaurant_id' = (SELECT restaurant_id FROM vendor_outlets WHERE id = $%[1]d)
			)
		)`, len(args)))
	}

	query += " WHERE " + strings.Join(conditions, " AND ")
	query += ` ORDER BY o.order_date DESC NULLS LAST LIMIT 200`

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	orders, err := collectMaps(rows)
	if err != nil {
		return nil, err
	}
	for _, order := range orders {
		restrictItemsToScope(order, scope)
	}
	return orders, nil
}

// restrictItemsToScope trims a mixed order's items down to the lines the
// caller actually sells, in place.
//
// One order can now span two vendors, and both of them list it. Neither should
// read the other's lines, and a kitchen shown someone else's groceries would
// try to prepare them.
//
// Lines without vendor attribution (orders placed before it was recorded) are
// kept as they are: there is nothing to decide with, and dropping them would
// empty historical orders.
func restrictItemsToScope(order map[string]any, scope VendorScope) {
	lines, ok := order["items"].([]any)
	if !ok || len(lines) == 0 {
		return
	}

	attributed := false
	mine := make([]any, 0, len(lines))
	for _, raw := range lines {
		line, ok := raw.(map[string]any)
		if !ok {
			mine = append(mine, raw)
			continue
		}
		outletID := strings.TrimSpace(strVal(line["outlet_id"]))
		restaurantID := strings.TrimSpace(strVal(line["restaurant_id"]))
		if outletID == "" && restaurantID == "" {
			mine = append(mine, raw)
			continue
		}
		attributed = true
		if scope.Owns(outletID) || scope.Owns(restaurantID) {
			mine = append(mine, raw)
		}
	}
	if attributed {
		order["items"] = mine
	}
	// How many lines belonged to other stores, so the partner can see the
	// order had more in it without seeing what.
	order["other_store_items"] = len(lines) - len(mine)
}

// GetAllOrders is the unscoped read, kept for admin/platform callers.
func (r *StorefrontRepository) GetAllOrders(ctx context.Context, status, outletID string) ([]map[string]any, error) {
	query := orderSelectColumns + ` FROM orders o`
	conditions := []string{}
	args := []any{}
	if status != "" {
		args = append(args, status)
		conditions = append(conditions, fmt.Sprintf("status = $%d", len(args)))
	}
	if outletID != "" {
		args = append(args, outletID)
		conditions = append(conditions, fmt.Sprintf("(restaurant_id = $%d OR outlet_id = $%d)", len(args), len(args)))
	}
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += ` ORDER BY order_date DESC NULLS LAST LIMIT 200`
	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return collectMaps(rows)
}

// OrderActor reports whether the order exists, whether userID owns the
// restaurant (restaurants.created_by) or grocery store
// (grocery_profiles.user_id) it was placed with, and whether userID is the
// rider assigned to it (orders.delivery_person_id or its delivery task).
func (r *StorefrontRepository) OrderActor(ctx context.Context, orderID, userID string) (found, seller, rider bool, err error) {
	return orderActor(ctx, r.db, orderID, userID)
}

// OrderActor is StorefrontRepository.OrderActor for the generated order routes.
func (r *OrderRepository) OrderActor(ctx context.Context, orderID, userID string) (found, seller, rider bool, err error) {
	return orderActor(ctx, r.db, orderID, userID)
}

func orderActor(ctx context.Context, db *pgxpool.Pool, orderID, userID string) (found, seller, rider bool, err error) {
	err = db.QueryRow(ctx, `
		SELECT trim(coalesce(rs.created_by, '')) = trim($2) OR trim(coalesce(g.user_id, '')) = trim($2),
		       -- orders.delivery_person_id is the rider's users.id; a delivery
		       -- task names the rider's delivery profile. A task closed when
		       -- the order was taken off the rider no longer counts.
		       trim(coalesce(o.delivery_person_id, '')) = trim($2)
		       OR EXISTS (SELECT 1 FROM delivery_profiles dp JOIN delivery_tasks t ON trim(t.delivery_person_id) = trim(dp.id)
		                  WHERE trim(dp.user_id) = trim($2) AND t.order_id = o.id AND t.status <> 'cancelled'
		                    AND (o.delivery_person_id IS NULL OR trim(o.delivery_person_id) IN (trim(dp.user_id), trim(dp.id))))
		FROM orders o
		LEFT JOIN restaurants rs ON rs.id = o.restaurant_id
		LEFT JOIN grocery_profiles g ON g.id = o.outlet_id
		WHERE trim(o.id) = trim($1)`, orderID, userID).Scan(&seller, &rider)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, false, nil
	}
	if err != nil {
		return false, false, false, fmt.Errorf("check order actor: %w", err)
	}
	return true, seller, rider, nil
}

// rowQuerier is what restaurantNameFor needs from a pool or a transaction.
type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// sellerNameFor names whoever sells an order: its restaurant when it has
// one, else its grocery store; "" when neither is known.
func sellerNameFor(ctx context.Context, q rowQuerier, restaurantID, outletID string) string {
	if name := restaurantNameFor(ctx, q, restaurantID); name != "" {
		return name
	}
	if strings.TrimSpace(outletID) == "" {
		return ""
	}
	var name string
	if err := q.QueryRow(ctx, `SELECT coalesce(store_name, '') FROM grocery_profiles WHERE trim(id) = trim($1)`, outletID).Scan(&name); err != nil {
		return ""
	}
	return name
}

// restaurantNameFor returns the restaurant's name, or "" when there is no
// such restaurant.
func restaurantNameFor(ctx context.Context, q rowQuerier, restaurantID string) string {
	if strings.TrimSpace(restaurantID) == "" {
		return ""
	}
	var name string
	if err := q.QueryRow(ctx, `SELECT name FROM restaurants WHERE trim(id) = trim($1)`, restaurantID).Scan(&name); err != nil {
		return ""
	}
	return name
}

// initialDeliveryStatus is what the customer sees right after checkout: the
// order is with the restaurant, which hasn't confirmed it yet. It used to be
// "preparing", so customers saw their food being made before the restaurant
// had seen the order.
const initialDeliveryStatus = "placed"

// deliveryStatusFor maps a status set by the vendor or rider onto the
// customer-facing delivery_status; "" leaves delivery_status as it is.
func deliveryStatusFor(status string) string {
	switch status {
	case "preparing", "confirmed", "accepted":
		return "preparing"
	case "ready":
		return "ready"
	case "picked_up", "in_transit", "out_for_delivery":
		return "out_for_delivery"
	case "delivered":
		return "delivered"
	case "cancelled", "rejected":
		return "cancelled"
	}
	return ""
}

// UpdateOrderStatus sets an order's status (vendor/delivery progressing the
// order); the change is immediately visible to the customer via GetMyOrders /
// GetOrder. When the status reflects a delivery milestone it also mirrors the
// delivery_status column, advances the matching delivery_tasks row, and logs a
// trace event so the delivery dashboard + customer tracking stay in sync.
// MaxPrepMinutes is the longest preparation time a kitchen may promise.
const MaxPrepMinutes = 180

// AcceptOrder records the kitchen's promise when it accepts an order: the
// preparation time it picked (0 keeps whatever was saved before) and the
// moment of acceptance (kept from the first acceptance if it is repeated).
func (r *StorefrontRepository) AcceptOrder(ctx context.Context, orderID string, prepMinutes int) error {
	if prepMinutes < 0 || prepMinutes > MaxPrepMinutes {
		return fmt.Errorf("prep minutes %d out of range", prepMinutes)
	}
	_, err := r.db.Exec(ctx, `
		UPDATE orders
		SET prep_minutes = COALESCE(NULLIF($2, 0), prep_minutes),
		    accepted_at  = COALESCE(accepted_at, NOW())
		WHERE id = $1`, orderID, prepMinutes)
	if err != nil {
		return fmt.Errorf("accept order %s: %w", orderID, err)
	}
	return nil
}

// UpdateOrderStatus moves an order to status. With from set, it changes the
// order only if it is still at from, and answers ErrStatusChanged when
// someone else moved it first, so two checks can't both pass.
func (r *StorefrontRepository) UpdateOrderStatus(ctx context.Context, orderID, from, status string) error {
	now := time.Now()
	tag, err := r.db.Exec(ctx,
		`UPDATE orders SET status = $2, delivery_status = COALESCE(NULLIF($3, ''), delivery_status), last_updated_on = $4
		 WHERE id = $1 AND ($5 = '' OR lower(coalesce(status, '')) = $5)`,
		orderID, status, deliveryStatusFor(status), now, strings.ToLower(from))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		if from != "" {
			return ErrStatusChanged
		}
		return ErrOrderNotFound
	}

	// Advance the delivery task + log a trace event for delivery milestones.
	taskStatus, traceStatus, note := "", "", ""
	tsCol := ""
	switch status {
	case "picked_up":
		taskStatus, traceStatus, note, tsCol = "picked_up", "picked_up", "Order picked up by delivery partner", "picked_up_at"
	case "out_for_delivery":
		taskStatus, traceStatus, note = "in_transit", "out_for_delivery", "Out for delivery"
	case "delivered":
		taskStatus, traceStatus, note, tsCol = "delivered", "delivered", "Order delivered to customer", "delivered_at"
	}
	if taskStatus != "" {
		q := `UPDATE delivery_tasks SET status=$2, last_updated_on=$3`
		if tsCol != "" {
			q += fmt.Sprintf(", %s=$3", tsCol)
		}
		q += ` WHERE order_id=$1 AND status NOT IN ('delivered','cancelled')`
		_, _ = r.db.Exec(ctx, q, orderID, taskStatus, now)
		_, _ = r.db.Exec(ctx, `
			INSERT INTO delivery_trace_events (id, order_id, status, actor_type, notes)
			VALUES ($1,$2,$3,'delivery_partner',$4)`,
			GetIdToRecord("DTRC"), orderID, traceStatus, note)
	}
	return nil
}

func (r *StorefrontRepository) GetOrder(ctx context.Context, orderID string) (map[string]any, error) {
	// The map points come with it: the store's pin, the customer's pin and,
	// while a rider has the order, where the rider last was if that was in
	// the last few minutes. The tracking screen used to make all three up.
	rows, err := r.db.Query(ctx, `
		SELECT o.id, o.user_id, o.restaurant_id, o.restaurant_name, o.status, o.delivery_status,
		       o.total_amount::float8 AS total_amount, o.subtotal::float8 AS subtotal,
		       o.delivery_fee::float8 AS delivery_fee, o.tax_amount::float8 AS tax_amount,
		       o.tip::float8 AS tip, o.order_date, o.cart_type, o.items, o.customer_name,
		       o.delivery_address, o.payment_method, o.image_path, o.delivery_otp, o.pickup_otp,
		       o.estimated_delivery_time, o.accepted_at, o.cancel_asked_on, o.cancel_reason,
		       o.stock_asked_on, o.stock_items, o.stock_new_total::float8 AS stock_new_total, o.stock_answer, o.removed_items,
		       o.credit_used::float8 AS credit_used,
		       coalesce(p.lat, g.latitude::float8) AS store_lat, coalesce(p.lng, g.longitude::float8) AS store_lng,
		       o.drop_lat, o.drop_lng,
		       d.current_lat::float8 AS rider_lat, d.current_lng::float8 AS rider_lng
		FROM orders o
		LEFT JOIN LATERAL (
		  SELECT CASE WHEN v.address->>'latitude' ~ '^\s*-?[0-9]+(\.[0-9]+)?\s*$' THEN (v.address->>'latitude')::float8 END AS lat,
		         CASE WHEN v.address->>'longitude' ~ '^\s*-?[0-9]+(\.[0-9]+)?\s*$' THEN (v.address->>'longitude')::float8 END AS lng
		  FROM vendor_outlets v
		  WHERE v.id = o.outlet_id OR v.restaurant_id = coalesce(o.restaurant_id, o.outlet_id)
		  ORDER BY (v.id = o.outlet_id) DESC, v.is_active DESC, v.created_on
		  LIMIT 1) p ON true
		LEFT JOIN grocery_profiles g ON g.id = o.outlet_id AND o.restaurant_id IS NULL
		LEFT JOIN LATERAL (
		  SELECT dp.current_lat, dp.current_lng FROM delivery_profiles dp
		  WHERE dp.user_id = o.delivery_person_id AND o.status NOT IN ('delivered', 'cancelled')
		    AND dp.current_lat IS NOT NULL AND dp.current_lng IS NOT NULL
		    AND dp.last_location_update >= localtimestamp - interval '5 minutes'
		  LIMIT 1) d ON true
		WHERE o.id = $1`, orderID)
	if err != nil {
		return nil, err
	}
	list, err := collectMaps(rows)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, errors.New("order not found")
	}
	return list[0], nil
}

// ─── Complaints (customer) ────────────────────────────────────────────────────

// ErrBadRefundAmount: a refund must be more than 0 and at most what the
// order cost.
var ErrBadRefundAmount = errors.New("the refund must be more than 0 and no more than the order total")

// customerOrderTotal is what the user's own order cost; ErrNotYourOrder when
// the order is someone else's or doesn't exist.
func (r *StorefrontRepository) customerOrderTotal(ctx context.Context, userID, orderID string) (float64, error) {
	var total float64
	err := r.db.QueryRow(ctx, `SELECT total_amount::float8 FROM orders WHERE id = $1 AND user_id = $2`,
		orderID, userID).Scan(&total)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotYourOrder
	}
	if err != nil {
		return 0, fmt.Errorf("read order %s: %w", orderID, err)
	}
	return total, nil
}

// CreateComplaint files the customer's complaint, about one of their own
// orders when it names one; the refund asked for is at most the order total.
func (r *StorefrontRepository) CreateComplaint(ctx context.Context, userID string, body map[string]any) (map[string]any, error) {
	orderID := strings.TrimSpace(strVal(body["order_id"]))
	asked := requestedRefund(body["requested_refund"])
	if orderID != "" {
		total, err := r.customerOrderTotal(ctx, userID, orderID)
		if err != nil {
			return nil, err
		}
		if asked != nil && *asked > total {
			return nil, ErrBadRefundAmount
		}
	} else if asked != nil {
		return nil, ErrBadRefundAmount
	}
	id := GetIdToRecord("CMP")
	now := time.Now()
	// Resolve order_id via a subquery so a stale/unknown reference collapses to
	// NULL instead of violating the FK (which would 500 the whole request).
	// Without an order there is no partner to ask first, so it goes straight
	// to Trdin's support desk.
	var status string
	err := r.db.QueryRow(ctx, `
		INSERT INTO complaints (id, order_id, user_id, complaint_type, description,
		                        status, priority, created_on, last_updated_on,
		                        requested_refund, photo_urls, partner_due_on, escalated_on, escalated_by)
		SELECT $1, o.id, $3, $4, $5, CASE WHEN o.id IS NULL THEN 'escalated' ELSE 'open' END, $6, $7, $7, $8, $9::jsonb,
		       CASE WHEN o.id IS NULL THEN NULL ELSE localtimestamp + interval '2 hours' END,
		       CASE WHEN o.id IS NULL THEN localtimestamp END,
		       CASE WHEN o.id IS NULL THEN 'customer' END
		FROM (SELECT 1) one LEFT JOIN orders o ON o.id = $2
		RETURNING status`,
		id, nullIfEmpty(orderID), userID,
		strVal(body["complaint_type"]), strVal(body["description"]),
		defaultStr(strVal(body["priority"]), "medium"), now,
		asked, complaintPhotos(body["photo_urls"])).Scan(&status)
	if err != nil {
		return nil, err
	}
	if status == "open" {
		rememberForStore(ctx, r.db, orderID, NotifCustomers, "Complaint on #"+orderNo(orderID),
			"A customer reported a problem. Answer within 2 hours, then Trdin decides.")
	}
	return map[string]any{"id": id, "status": status}, nil
}

// requestedRefund is the amount the customer asked back, if any.
func requestedRefund(v any) *float64 {
	if f := toFloat(v); f > 0 {
		return &f
	}
	return nil
}

// complaintPhotos keeps the photo paths the customer attached (at most 5).
func complaintPhotos(v any) string {
	out := []string{}
	if list, ok := v.([]any); ok {
		for _, p := range list {
			if s, ok := p.(string); ok && strings.TrimSpace(s) != "" && len(out) < 5 {
				out = append(out, strings.TrimSpace(s))
			}
		}
	}
	b, _ := json.Marshal(out)
	return string(b)
}

func (r *StorefrontRepository) GetComplaints(ctx context.Context, userID string) ([]map[string]any, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, order_id, user_id, complaint_type, description, status, priority,
		       resolution_notes, refund_amount::float8 AS refund_amount, created_on, resolved_on
		FROM complaints WHERE user_id = $1 ORDER BY created_on DESC`, userID)
	if err != nil {
		return nil, err
	}
	return collectMaps(rows)
}

// ─── Refunds (customer) ───────────────────────────────────────────────────────

// CreateRefund records the customer's request for money back on one of
// their own orders (and its payment, when named), for at most the order
// total. Trdin decides it; nothing is paid here.
func (r *StorefrontRepository) CreateRefund(ctx context.Context, userID string, body map[string]any) (map[string]any, error) {
	orderID := strings.TrimSpace(strVal(body["order_id"]))
	paymentID := strings.TrimSpace(strVal(body["payment_id"]))
	if orderID == "" {
		return nil, ErrNotYourOrder
	}
	total, err := r.customerOrderTotal(ctx, userID, orderID)
	if err != nil {
		return nil, err
	}
	amount := toFloat(body["amount"])
	// What is left to refund on the order after refunds already given, and
	// one open request at a time.
	var given float64
	var open bool
	if err := r.db.QueryRow(ctx, `SELECT coalesce(sum(f.amount) FILTER (WHERE `+liveRefundSQL+`), 0)::float8,
  coalesce(bool_or(f.status = 'requested'), false) FROM refunds f WHERE f.order_id = $1`, orderID).Scan(&given, &open); err != nil {
		return nil, fmt.Errorf("check refunds of %s: %w", orderID, err)
	}
	if open {
		return nil, ErrRefundAlreadyAsked
	}
	if !(amount > 0) || amount > total-given+0.001 {
		return nil, ErrBadRefundAmount
	}
	if paymentID != "" {
		var ok bool
		if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM payments WHERE id = $1 AND order_id = $2)`,
			paymentID, orderID).Scan(&ok); err != nil {
			return nil, fmt.Errorf("check payment %s: %w", paymentID, err)
		}
		if !ok {
			return nil, ErrNotYourOrder
		}
	}
	id := GetIdToRecord("RFND")
	now := time.Now()
	_, err = r.db.Exec(ctx, `
		INSERT INTO refunds (id, payment_id, user_id, amount, reason, status,
		                     refund_date, created_on, last_updated_on, created_by, order_id, origin)
		VALUES ($1,$2,$3,$4,$5,'requested',$6,$6,$6,$3,$7,'request')`,
		id, nullIfEmpty(paymentID), userID,
		amount, strVal(body["reason"]), now,
		orderID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "status": "requested", "order_id": orderID}, nil
}

func (r *StorefrontRepository) GetRefunds(ctx context.Context, userID string) ([]map[string]any, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, payment_id, order_id, user_id, amount::float8 AS amount, reason, status, refund_date, created_on, last_updated_on
		FROM refunds WHERE user_id = $1 ORDER BY created_on DESC`, userID)
	if err != nil {
		return nil, err
	}
	return collectMaps(rows)
}

// ─── small helpers ────────────────────────────────────────────────────────────

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}

func strVal(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

var deliveryMinutesPattern = regexp.MustCompile(`\d+`)

// parseDeliveryMinutes reads a restaurant's "delivery_time" string (e.g.
// "30-40" or "25") and returns its upper bound in minutes, defaulting to 30
// when the string is empty or has no digits.
func parseDeliveryMinutes(s string) int {
	matches := deliveryMinutesPattern.FindAllString(s, -1)
	if len(matches) == 0 {
		return 30
	}
	mins, err := strconv.Atoi(matches[len(matches)-1])
	if err != nil || mins <= 0 {
		return 30
	}
	return mins
}

func defaultStr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// ─── Product options (customisation) ─────────────────────────────────────────

// GetProductOptionGroups returns one product's customisation groups, each with
// its selectable options, ordered for display.
//
// This replaces the const option lists that were hardcoded in the customer
// app's customisation screen: those were keyed off tag strings, applied the
// same "Portion / Spice level / Add-ons" to every dish, carried invented
// prices, and — because nothing server-side modelled them — could never be
// priced or fulfilled.
func (r *StorefrontRepository) GetProductOptionGroups(ctx context.Context, productID string) ([]map[string]any, error) {
	rows, err := r.db.Query(ctx, `
		SELECT g.id, g.name, g.selection, g.is_required, g.sort_order,
		       COALESCE(jsonb_agg(jsonb_build_object(
		           'id', o.id,
		           'label', o.label,
		           'price_delta', o.price_delta::float8
		       ) ORDER BY o.sort_order, o.label)
		       FILTER (WHERE o.id IS NOT NULL), '[]'::jsonb) AS options
		FROM product_option_groups g
		LEFT JOIN product_options o ON o.group_id = g.id AND o.is_active
		WHERE g.product_id = $1 AND g.is_active
		GROUP BY g.id, g.name, g.selection, g.is_required, g.sort_order
		ORDER BY g.sort_order, g.name`, productID)
	if err != nil {
		return nil, fmt.Errorf("failed to query product options: %w", err)
	}
	return collectMaps(rows)
}

// QuoteCart prices the user's current cart under their market's policy.
//
// The customer app renders this verbatim: subtotal, fees, VAT and total all
// come from here, so the bill shown before checkout and the amount recorded on
// the order are produced by the same code. Previously the app computed the
// bill from constants it carried and sent the result along to be trusted.
func (r *StorefrontRepository) QuoteCart(
	ctx context.Context,
	userID, cartType, regionCode string,
	tip float64,
	couponCode string,
) (CartQuote, error) {
	// The live market's fees, as Checkout charges them; regionCode is the
	// app's setting and doesn't change the price.
	cfg, err := r.billing.GetBillingConfig(ctx, market.Live().Code)
	if err != nil {
		return CartQuote{}, err
	}

	lines, err := r.GetCart(ctx, userID, cartType)
	if err != nil {
		return CartQuote{}, err
	}

	var subtotal, mrpTotal float64
	itemCount := 0
	var productIDs []string
	for _, line := range lines {
		qty := toInt(line["quantity"])
		if qty <= 0 {
			continue
		}
		productIDs = append(productIDs, strVal(line["product_id"]))

		price := toFloat(line["price"])
		if line["variant_price"] != nil {
			price = toFloat(line["variant_price"])
		} else if b, ok := line["is_promo"].(bool); ok && b && line["promo_price"] != nil {
			price = toFloat(line["promo_price"])
		}
		optionsDelta := toFloat(line["options_delta"])
		price += optionsDelta

		mrp := toFloat(line["price"]) + optionsDelta
		if mrp < price {
			mrp = price
		}

		subtotal += price * float64(qty)
		mrpTotal += mrp * float64(qty)
		itemCount += qty
	}

	coupon, err := r.applyCoupon(ctx, couponCode, productIDs, subtotal)
	if err != nil {
		return CartQuote{}, err
	}
	quote := r.billing.QuoteCart(ctx, cfg, subtotal, mrpTotal, coupon.Amount, tip, itemCount)
	return withCoupon(quote, coupon), nil
}

// QuoteLine is one cart line as the client currently shows it.
type QuoteLine struct {
	ProductID         string   `json:"product_id"`
	Quantity          int      `json:"quantity"`
	SelectedOptionIDs []string `json:"selected_option_ids"`
}

// QuoteLines prices the lines the client is displaying.
//
// The quote originally priced the SERVER cart, which meant that whenever the
// local cart and the server cart drifted apart — an unauthenticated session, a
// failed sync, a reorder — the customer saw their items listed above a bill of
// zero. Pricing what is on screen removes that whole class of mismatch.
//
// The client only says WHICH products and how many; every price still comes
// from the database here (base/promo price, option deltas), and fees and VAT
// still come from the billing policy, so this is not client-supplied pricing.
// MaxQuoteLines is the most lines one quote prices.
const MaxQuoteLines = 100

// ErrTooManyLines: a quote asked for more than MaxQuoteLines lines.
var ErrTooManyLines = fmt.Errorf("at most %d lines", MaxQuoteLines)

func (r *StorefrontRepository) QuoteLines(
	ctx context.Context,
	cartType, regionCode string,
	tip float64,
	couponCode string,
	lines []QuoteLine,
) (CartQuote, error) {
	// Each line is a query, and anyone may ask.
	if len(lines) > MaxQuoteLines {
		return CartQuote{}, ErrTooManyLines
	}
	cfg, err := r.billing.GetBillingConfig(ctx, market.Live().Code)
	if err != nil {
		return CartQuote{}, err
	}

	var subtotal, mrpTotal float64
	itemCount := 0
	var productIDs []string

	for _, line := range lines {
		if line.Quantity <= 0 || strings.TrimSpace(line.ProductID) == "" {
			continue
		}

		var price, promoPrice *float64
		var isPromo bool
		err := r.db.QueryRow(ctx, `
			SELECT price::float8, promo_price::float8, COALESCE(is_promo, false)
			FROM food_products WHERE id = $1`, line.ProductID).
			Scan(&price, &promoPrice, &isPromo)
		if err != nil {
			// An unknown product contributes nothing rather than failing the
			// whole bill.
			continue
		}
		if price == nil {
			continue
		}

		unit := *price
		if isPromo && promoPrice != nil {
			unit = *promoPrice
		}

		// Option deltas, restricted to options that really belong to this
		// product — a client can't invent a discount by sending another
		// product's option ids.
		var delta float64
		if len(line.SelectedOptionIDs) > 0 {
			_ = r.db.QueryRow(ctx, `
				SELECT COALESCE(sum(po.price_delta), 0)::float8
				FROM product_options po
				JOIN product_option_groups g ON g.id = po.group_id
				WHERE po.id = ANY($1) AND g.product_id = $2
				  AND po.is_active AND g.is_active`,
				line.SelectedOptionIDs, line.ProductID).Scan(&delta)
		}

		subtotal += (unit + delta) * float64(line.Quantity)
		mrpTotal += (*price + delta) * float64(line.Quantity)
		itemCount += line.Quantity
		productIDs = append(productIDs, line.ProductID)
	}

	coupon, err := r.applyCoupon(ctx, couponCode, productIDs, subtotal)
	if err != nil {
		return CartQuote{}, err
	}
	quote := r.billing.QuoteCart(ctx, cfg, subtotal, mrpTotal, coupon.Amount, tip, itemCount)
	return withCoupon(quote, coupon), nil
}
