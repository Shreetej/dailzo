package repository

import (
	"context"
	"dailzo/models"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type FoodProductRepository struct {
	db                       *pgxpool.Pool
	rp                       *RestaurantRepository
	productVariantRepository *ProductVariantRepository
}

func NewFoodProductRepository(db *pgxpool.Pool) *FoodProductRepository {
	return &FoodProductRepository{db: db, productVariantRepository: NewProductVariantRepository(db)}
}

// VerifyVendorActive checks that userID owns, and is approved for, the
// restaurant/grocery outlet a product is being created under. Previously
// CreateFoodProduct had no ownership or approval check at all — any
// authenticated user could create a product against any restaurant_id or
// outlet_id, approved or not. Returns (true, "") when creation is allowed,
// or (false, reason) with a caller-facing explanation otherwise.
func (r *FoodProductRepository) VerifyVendorActive(ctx context.Context, userID string, restaurantID string, outletID *string) (bool, string, error) {
	if outletID != nil && *outletID != "" {
		var isActive bool
		var ownerID string
		err := r.db.QueryRow(ctx,
			`SELECT is_active, user_id FROM grocery_profiles WHERE id = $1`, *outletID,
		).Scan(&isActive, &ownerID)
		if err != nil {
			return false, "grocery store not found", nil
		}
		if ownerID != userID {
			return false, "you do not own this grocery store", nil
		}
		if !isActive {
			return false, "your grocery registration is still pending admin approval", nil
		}
		// A restaurant named alongside is checked too: it used to be
		// skipped, so a store could put products on another's menu.
		if restaurantID == "" {
			return true, "", nil
		}
	}

	if restaurantID != "" {
		var isActive bool
		var ownerID string
		err := r.db.QueryRow(ctx,
			`SELECT is_active, created_by FROM restaurants WHERE id = $1`, restaurantID,
		).Scan(&isActive, &ownerID)
		if err != nil {
			return false, "restaurant not found", nil
		}
		if ownerID != userID {
			return false, "you do not own this restaurant", nil
		}
		if !isActive {
			return false, "your restaurant registration is still pending admin approval", nil
		}
		return true, "", nil
	}

	return false, "restaurant_id or outlet_id is required", nil
}

// categoryIDByName finds the catalog category called name (any case) for
// kind ('food' or 'grocery'), preferring a top-level one; nil when none.
func (r *FoodProductRepository) categoryIDByName(ctx context.Context, kind, name string) (*string, error) {
	if kind == "" {
		kind = "food"
	}
	var id string
	err := r.db.QueryRow(ctx, `
		SELECT id FROM categories
		WHERE kind = $1 AND lower(trim(name)) = lower(trim($2))
		ORDER BY (parent_id IS NULL) DESC, id LIMIT 1`, kind, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find category %q: %w", name, err)
	}
	return &id, nil
}

// PartnerBusiness finds the restaurant, or else the grocery store, that
// userID owns, for a new product that didn't name one. The Partner app never
// sent restaurant_id, so every dish a restaurant added was refused. Empty
// strings when the account owns neither.
func (r *FoodProductRepository) PartnerBusiness(ctx context.Context, userID string) (restaurantID, outletID string, err error) {
	err = r.db.QueryRow(ctx, `
		SELECT id FROM restaurants WHERE created_by = $1
		ORDER BY is_active DESC, created_on LIMIT 1`, userID).Scan(&restaurantID)
	if err == nil {
		return strings.TrimSpace(restaurantID), "", nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", "", fmt.Errorf("find partner restaurant: %w", err)
	}
	err = r.db.QueryRow(ctx, `
		SELECT id FROM grocery_profiles WHERE user_id = $1
		ORDER BY is_active DESC LIMIT 1`, userID).Scan(&outletID)
	if err == nil {
		return "", strings.TrimSpace(outletID), nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", "", fmt.Errorf("find partner store: %w", err)
	}
	return "", "", nil
}

// ProductOwnedBy reports whether the product exists and whether userID owns
// the restaurant (restaurants.created_by) or grocery store
// (grocery_profiles.user_id) that sells it. Product changes and deletes
// check this; they used to accept any signed-in account.
func (r *FoodProductRepository) ProductOwnedBy(ctx context.Context, productID, userID string) (found, owned bool, err error) {
	err = r.db.QueryRow(ctx, `
		SELECT trim(coalesce(r.created_by, '')) = trim($2)
		    OR trim(coalesce(g.user_id, '')) = trim($2)
		FROM food_products p
		LEFT JOIN restaurants r ON r.id = p.restaurant_id
		LEFT JOIN grocery_profiles g ON g.id = p.outlet_id
		WHERE trim(p.id) = trim($1)`, productID, userID).Scan(&owned)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("check product owner: %w", err)
	}
	return true, owned, nil
}

// CreateFoodProduct persists a vendor-created product. outlet_id/category_id
// /kind/stock_quantity/brand/unit/weight/promo fields were previously
// silently dropped even though the model, the food_products table, and
// GetProducts (storefront_repository.go) all already read/write them — a
// grocery vendor's product never got outlet_id set, which meant the
// dashboard's stock/expiry alert queries (WHERE outlet_id = $1) always came
// back empty, and category-filtered browsing never matched the product.
func (r *FoodProductRepository) CreateFoodProduct(ctx context.Context, foodProduct models.FoodProduct) (string, error) {

	if foodProduct.Kind == "" {
		// Grocery products always set outlet_id; anything else defaults to food
		// (matches the column's own DB default, which an explicit empty-string
		// insert would otherwise override).
		if foodProduct.OutletID != nil && *foodProduct.OutletID != "" {
			foodProduct.Kind = "grocery"
		} else {
			foodProduct.Kind = "food"
		}
	}

	// The Partner app sends the category's name only; without the id the
	// dish was missing from the customer app's category pages.
	if (foodProduct.CategoryID == nil || *foodProduct.CategoryID == "") && foodProduct.Category != "" {
		catID, err := r.categoryIDByName(ctx, foodProduct.Kind, foodProduct.Category)
		if err != nil {
			return "", err
		}
		foodProduct.CategoryID = catID
	}

	id := GetIdToRecord("FPROD")
	query := `INSERT INTO food_products
    (id, name, description, category, category_id, kind, type, price, image_url, is_active,
     stock_quantity, is_promo, promo_price, brand, unit, weight, outlet_id, restaurant_id,
     created_on, last_updated_on, created_by, last_modified_by,
     low_stock_threshold, expiry_date, storage_type)
    VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $19, $20, $20,
     $21, $22, $23)
    RETURNING id`

	now := time.Now()
	err := r.db.QueryRow(ctx, query,
		id,
		foodProduct.Name,
		foodProduct.Description,
		foodProduct.Category,
		foodProduct.CategoryID,
		foodProduct.Kind,
		foodProduct.Type,
		foodProduct.Price,
		foodProduct.ImageURL,
		foodProduct.IsActive,
		foodProduct.StockQuantity,
		foodProduct.IsPromo,
		foodProduct.PromoPrice,
		foodProduct.Brand,
		foodProduct.Unit,
		foodProduct.Weight,
		foodProduct.OutletID,
		foodProduct.RestaurantId,
		now,
		LoggedInUserID(ctx),
		foodProduct.LowStockThreshold,
		foodProduct.ExpiryDate,
		foodProduct.StorageType,
	).Scan(&foodProduct.ID)
	if err != nil {
		println("Error in query :", err.Error())
		return " ", err
	}

	return id, nil
}

func (r *FoodProductRepository) GetFoodProductByID(ctx context.Context, id string) (models.FoodProduct, error) {
	var foodProduct models.FoodProduct
	query := `SELECT id, name, description, price, category, created_by, last_modified_by 
	          FROM food_products WHERE id = $1`

	err := r.db.QueryRow(ctx, query, id).Scan(
		&foodProduct.ID,
		&foodProduct.Name,
		&foodProduct.Description,
		&foodProduct.Price,
		&foodProduct.Category,
		&foodProduct.CreatedBy,
		&foodProduct.LastModifiedBy,
	)

	if err != nil {
		return foodProduct, err
	}

	return foodProduct, nil
}

func (r *FoodProductRepository) GetFoodProducts(ctx context.Context) ([]models.FoodProduct, error) {
	var foodProducts []models.FoodProduct
	query := `SELECT id, name, description, price, category, created_by, last_modified_by 
	          FROM food_products`

	rows, err := r.db.Query(ctx, query)
	if err != nil {
		println("err :", err)
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var foodProduct models.FoodProduct
		if err := rows.Scan(
			&foodProduct.ID,
			&foodProduct.Name,
			&foodProduct.Description,
			&foodProduct.Price,
			&foodProduct.Category,
			&foodProduct.CreatedBy,
			&foodProduct.LastModifiedBy,
		); err != nil {
			return nil, err
		}
		foodProducts = append(foodProducts, foodProduct)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return foodProducts, nil
}

// GetFoodProductByRestaurant returns active products (with empty variant
// lists) for the given restaurant ids.
func (r *FoodProductRepository) GetFoodProductByRestaurant(ctx context.Context, restaurantIds []string) ([]models.DisplayFoodProductsWithVariants, error) {
	products := []models.DisplayFoodProductsWithVariants{}
	if len(restaurantIds) == 0 {
		return products, nil
	}

	query := `SELECT id, name, description, category, type, price, image_url,
	                 is_active, restaurant
	          FROM food_products
	          WHERE is_active = true AND TRIM(restaurant) = ANY($1)`

	rows, err := r.db.Query(ctx, query, restaurantIds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var p models.DisplayFoodProductsWithVariants
		if err := rows.Scan(
			&p.ID, &p.Name, &p.Description, &p.Category, &p.Type, &p.Price,
			&p.ImageURL, &p.IsActive, &p.RestaurantId,
		); err != nil {
			return nil, err
		}
		products = append(products, p)
	}
	return products, rows.Err()
}

func (r *FoodProductRepository) GetFoodProductWithEntity(ctx *fiber.Ctx, entity string) ([]models.DisplayFoodCatagoryProducts, error) {
	var foodProductsToReturn []models.DisplayFoodCatagoryProducts
	r.rp = NewRestaurantRepository(r.db)
	restIdsSet := make(map[string]struct{}) // Use a set for unique restaurant IDs
	mapResIdToFoodProd := make(map[string][]models.DisplayFoodCatagoryProducts)
	mapCatToFoodProdToReturn := make(map[string]models.DisplayFoodCatagoryProducts)

	// Query for food products
	query := `SELECT name, description, category, restaurant, is_active
	          FROM food_products WHERE is_active = true AND (category ILIKE $1 OR name ILIKE $1)`
	rows, err := r.db.Query(ctx.Context(), query, entity)
	if err != nil {
		fmt.Println("Query Error:", err.Error())
		return nil, err
	}
	defer rows.Close()

	// Process food products
	for rows.Next() {
		var foodProduct models.DisplayFoodCatagoryProducts
		if err := rows.Scan(
			&foodProduct.Name,
			&foodProduct.Description,
			&foodProduct.Category,
			&foodProduct.RestaurantId,
			&foodProduct.IsActive,
		); err != nil {
			fmt.Println("Row Scan Error:", err)
			return nil, err
		}

		restaurantID := strings.TrimSpace(foodProduct.RestaurantId)
		mapResIdToFoodProd[restaurantID] = append(mapResIdToFoodProd[restaurantID], foodProduct)
		restIdsSet[restaurantID] = struct{}{} // Add to set for unique restaurant IDs
	}

	// Convert set to slice for querying restaurants
	var restIds []string
	for id := range restIdsSet {
		restIds = append(restIds, id)
	}

	// Fetch restaurants
	restaurants, err := r.rp.GetDisplayRestaurants(ctx, restIds)
	if err != nil {
		fmt.Println("Error Fetching Restaurants:", err)
		return nil, err
	}

	// Map restaurants to food products
	for _, restaurant := range restaurants {
		restaurantID := strings.TrimSpace(restaurant.ID)
		if foodProducts, ok := mapResIdToFoodProd[restaurantID]; ok {
			for _, foodProduct := range foodProducts {
				if existingProduct, exists := mapCatToFoodProdToReturn[foodProduct.Category]; exists {
					// Append restaurant to existing product
					existingProduct.Restaurants = append(existingProduct.Restaurants, restaurant)
					mapCatToFoodProdToReturn[foodProduct.Category] = existingProduct
				} else {
					// Create new category product with restaurant
					foodProduct.Restaurants = []models.DisplayRestaurantWithOffers{restaurant}
					mapCatToFoodProdToReturn[foodProduct.Category] = foodProduct
				}
			}
		}
	}

	// Convert map to slice
	for _, value := range mapCatToFoodProdToReturn {
		foodProductsToReturn = append(foodProductsToReturn, value)
	}

	return foodProductsToReturn, nil
}

func (r *FoodProductRepository) UpdateFoodProduct(ctx context.Context, foodProduct models.FoodProduct) error {
	query := `UPDATE food_products
		SET name = $1, description = $2,  price = $3, category = $4, last_updated_on = $5, last_modified_by = $6, type = $7,image_url = $8, is_active = $9
		WHERE id = $10`
	println("foodProduct.Type :", foodProduct.Type)

	result, err := r.db.Exec(ctx, query,
		foodProduct.Name,
		foodProduct.Description,
		foodProduct.Price,
		foodProduct.Category,
		time.Now(),
		LoggedInUserID(ctx),
		foodProduct.Type,
		foodProduct.ImageURL,
		foodProduct.IsActive,
		foodProduct.ID,
	)
	fmt.Println("foodProduct.Type :", foodProduct.ID)

	if err != nil {
		println("err :", err)
		return err
	}
	rowsAffected := result.RowsAffected()
	fmt.Printf("Rows affected: %d\n", rowsAffected)
	if rowsAffected == 0 {
		fmt.Println("No rows updated. Check the WHERE clause or input data.")
	}
	return err
}

func (r *FoodProductRepository) DeleteFoodProduct(ctx context.Context, id string) error {
	query := `DELETE FROM food_products WHERE id = $1`
	_, err := r.db.Exec(ctx, query, id)
	return err
}

// GetProductsWithFilters retrieves products with various filters. When ownerID
// is non-empty, results are scoped to products created by that user (the
// authenticated vendor), so a vendor only sees their own catalog.
func (r *FoodProductRepository) GetProductsWithFilters(ctx context.Context, category, stock *string, promo *bool, expiry, role *string, ownerID string) ([]models.FoodProduct, error) {
	// A dish saved without a description, category or photo has NULL there;
	// scanned straight into a string it failed the whole menu.
	query := `SELECT id, name, coalesce(description, ''), price, coalesce(category, ''),
		coalesce(image_url, ''), coalesce(is_active, true),
		stock_quantity, low_stock_threshold, expiry_date, is_promo, auto_discount_pct,
		outlet_id, created_on, last_updated_on, coalesce(available_times::text, ''),
		brand, unit, weight::float8, promo_price::float8, storage_type
		FROM food_products WHERE 1=1`

	args := []interface{}{}
	argCount := 0

	// Category filter
	if category != nil && *category != "" {
		argCount++
		query += fmt.Sprintf(" AND category ILIKE $%d", argCount)
		args = append(args, "%"+*category+"%")
	}

	// Stock filter
	if stock != nil && *stock != "" {
		switch *stock {
		case "low":
			query += " AND stock_quantity <= low_stock_threshold"
		case "out":
			query += " AND stock_quantity = 0"
		case "available":
			query += " AND stock_quantity > 0"
		}
	}

	// Promo filter
	if promo != nil && *promo {
		query += " AND is_promo = true"
	}

	// Expiry filter
	if expiry != nil && *expiry != "" {
		switch *expiry {
		case "soon":
			query += " AND expiry_date IS NOT NULL AND expiry_date <= CURRENT_DATE + INTERVAL '7 days' AND expiry_date >= CURRENT_DATE"
		case "expired":
			query += " AND expiry_date IS NOT NULL AND expiry_date < CURRENT_DATE"
		}
	}

	// Role filter (grocery vs restaurant)
	if role != nil && *role != "" {
		// This would filter based on the outlet type
		// For now, we assume outlet_id helps distinguish
	}

	// Owner filter — scope to the authenticated vendor's own products.
	//
	// "Own" means the products of the businesses this account owns, not only
	// the rows it personally inserted. created_by alone is set on a product
	// the vendor created through the Partner app and on nothing else: a
	// seeded or imported catalogue leaves it NULL, so a restaurant whose
	// dishes customers were ordering saw an empty Menu screen. The customer
	// catalogue has always matched on restaurant_id/outlet_id; this is the
	// same rule, so both sides agree on whose product it is.
	if ownerID != "" {
		argCount++
		query += fmt.Sprintf(` AND (
			created_by = $%[1]d
			OR restaurant_id IN (SELECT id FROM restaurants WHERE created_by = $%[1]d)
			OR outlet_id IN (SELECT id FROM grocery_profiles WHERE user_id = $%[1]d)
			OR outlet_id IN (SELECT o.id FROM vendor_outlets o
			                 JOIN restaurants r ON r.id = o.restaurant_id
			                 WHERE r.created_by = $%[1]d)
		)`, argCount)
		args = append(args, ownerID)
	}

	// The partner sees their whole menu, including dishes they took off sale,
	// so they can put them back on sale; the Menu shows those under "Off
	// today". Anyone else only sees what is on sale.
	if ownerID == "" {
		query += " AND is_active = true"
	}
	query += " ORDER BY sort_order, name ASC"

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query products: %w", err)
	}
	defer rows.Close()

	var products []models.FoodProduct
	now, loc := time.Now(), models.MarketLocation()
	for rows.Next() {
		var p models.FoodProduct
		var rawTimes string
		err := rows.Scan(
			&p.ID, &p.Name, &p.Description, &p.Price, &p.Category,
			&p.ImageURL, &p.IsActive, &p.StockQuantity, &p.LowStockThreshold,
			&p.ExpiryDate, &p.IsPromo, &p.AutoDiscountPct, &p.OutletID,
			&p.CreatedOn, &p.LastUpdatedOn, &rawTimes,
			&p.Brand, &p.Unit, &p.Weight, &p.PromoPrice, &p.StorageType,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan product: %w", err)
		}
		if times, err := models.ParseDishTimes([]byte(rawTimes)); err == nil {
			p.AvailableTimes = times
		}
		a := models.Availability(p.AvailableTimes, now, loc)
		p.DishAvailability = &a
		products = append(products, p)
	}

	return products, nil
}

// ExpiryAlert is one of the seller's products that expires within 7 days.
type ExpiryAlert struct {
	ProductID  string `json:"product_id"`
	Name       string `json:"name"`
	ExpiryDate string `json:"expiry_date"`
	DaysLeft   int    `json:"days_left"`
}

// AutoDiscount is one of the seller's products with auto-discount on that
// expires within 3 days, with the discount the seller set for it.
type AutoDiscount struct {
	ProductID         string `json:"product_id"`
	Name              string `json:"name"`
	SuggestedDiscount int    `json:"suggested_discount"`
	ExpiryDate        string `json:"expiry_date"`
	DaysLeft          int    `json:"days_left"`
}

// sellerProduct limits fp to the products of the seller signed in as $1: its
// restaurants' dishes or its grocery store's items. Anyone else has none.
const sellerProduct = `(EXISTS (SELECT 1 FROM restaurants rs WHERE rs.id = fp.restaurant_id AND trim(rs.created_by) = trim($1))
  OR EXISTS (SELECT 1 FROM grocery_profiles gp WHERE gp.id = fp.outlet_id AND trim(gp.user_id) = trim($1)))`

// GetExpiryAlerts lists the seller's active products expiring in the next 7
// days (today included), soonest first. It used to answer with every
// seller's products when the caller had no grocery store, and in a shape the
// app couldn't read.
func (r *FoodProductRepository) GetExpiryAlerts(ctx context.Context, sellerUserID string) ([]ExpiryAlert, error) {
	rows, err := r.db.Query(ctx, `SELECT trim(fp.id), fp.name, to_char(fp.expiry_date, 'YYYY-MM-DD'), (fp.expiry_date::date - CURRENT_DATE)
FROM food_products fp
WHERE fp.is_active AND fp.expiry_date IS NOT NULL
  AND fp.expiry_date::date BETWEEN CURRENT_DATE AND CURRENT_DATE + 7 AND `+sellerProduct+`
ORDER BY fp.expiry_date, fp.name`, sellerUserID)
	if err != nil {
		return nil, fmt.Errorf("failed to query expiry alerts: %w", err)
	}
	defer rows.Close()
	out := []ExpiryAlert{}
	for rows.Next() {
		var a ExpiryAlert
		if err := rows.Scan(&a.ProductID, &a.Name, &a.ExpiryDate, &a.DaysLeft); err != nil {
			return nil, fmt.Errorf("failed to scan expiry alert: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetAutoDiscounts lists the seller's products with auto-discount switched
// on that expire within 3 days, with the discount they set.
func (r *FoodProductRepository) GetAutoDiscounts(ctx context.Context, sellerUserID string) ([]AutoDiscount, error) {
	rows, err := r.db.Query(ctx, `SELECT trim(fp.id), fp.name, round(coalesce(fp.auto_discount_pct, 0))::int,
  to_char(fp.expiry_date, 'YYYY-MM-DD'), (fp.expiry_date::date - CURRENT_DATE)
FROM food_products fp
WHERE fp.is_active AND fp.auto_discount_enabled AND coalesce(fp.auto_discount_pct, 0) > 0
  AND fp.expiry_date IS NOT NULL AND fp.expiry_date::date BETWEEN CURRENT_DATE AND CURRENT_DATE + 3
  AND `+sellerProduct+`
ORDER BY fp.expiry_date, fp.name`, sellerUserID)
	if err != nil {
		return nil, fmt.Errorf("failed to query auto discounts: %w", err)
	}
	defer rows.Close()
	out := []AutoDiscount{}
	for rows.Next() {
		var a AutoDiscount
		if err := rows.Scan(&a.ProductID, &a.Name, &a.SuggestedDiscount, &a.ExpiryDate, &a.DaysLeft); err != nil {
			return nil, fmt.Errorf("failed to scan auto discount: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// PatchProduct updates specific fields of a product
func (r *FoodProductRepository) PatchProduct(ctx context.Context, id string, updates map[string]interface{}) error {
	if len(updates) == 0 {
		return nil
	}

	// A dish moved to another category also moves to that catalog category,
	// which is what the customer app's category pages list by.
	if name, ok := updates["category"].(string); ok {
		if _, set := updates["category_id"]; !set {
			var kind string
			_ = r.db.QueryRow(ctx, `SELECT coalesce(kind, 'food') FROM food_products WHERE trim(id) = trim($1)`, id).Scan(&kind)
			catID, err := r.categoryIDByName(ctx, kind, name)
			if err != nil {
				return err
			}
			if catID != nil {
				updates["category_id"] = *catID
			}
		}
	}

	// Build dynamic update query
	query := "UPDATE food_products SET "
	args := []interface{}{}
	argCount := 0

	for key, value := range updates {
		if argCount > 0 {
			query += ", "
		}
		argCount++
		query += fmt.Sprintf("%s = $%d", key, argCount)
		args = append(args, value)
	}

	// Always update last_updated_on
	argCount++
	query += fmt.Sprintf(", last_updated_on = $%d", argCount)
	args = append(args, time.Now())

	argCount++
	query += fmt.Sprintf(", last_modified_by = $%d", argCount)
	args = append(args, LoggedInUserID(ctx))

	argCount++
	query += fmt.Sprintf(" WHERE id = $%d", argCount)
	args = append(args, id)

	result, err := r.db.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("failed to update product: %w", err)
	}

	if result.RowsAffected() == 0 {
		return fmt.Errorf("product not found")
	}

	return nil
}
