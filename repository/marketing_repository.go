package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"dailzo/models"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type MarketingRepository struct {
	db *pgxpool.Pool
}

func NewMarketingRepository(db *pgxpool.Pool) *MarketingRepository {
	return &MarketingRepository{db: db}
}

// ownerID non-empty limits the list to the restaurants that account owns
// (the Partner app's own campaigns); empty lists every restaurant's, for the
// customer app.
func (r *MarketingRepository) GetDiscounts(ctx context.Context, ownerID string) ([]models.DiscountCampaign, error) {
	// uses/given: orders placed with the code at the campaign's restaurant.
	query := `SELECT dc.id, dc.restaurant_id, dc.code, dc.type, dc.segment, dc.percent, dc.flat_amount,
	                 dc.min_order_value, dc.capping_amount, dc.start_date, dc.end_date, dc.status,
	                 dc.active_times, coalesce(u.uses, 0), coalesce(u.given, 0)
	          FROM discount_campaigns dc
	          LEFT JOIN LATERAL (
	            SELECT count(*)::int AS uses, coalesce(sum(o.discount_amount), 0)::float8 AS given
	            FROM orders o
	            WHERE upper(trim(coalesce(o.coupon_code, ''))) = upper(trim(dc.code))
	              AND trim(coalesce(o.restaurant_id, '')) = trim(coalesce(dc.restaurant_id, ''))
	              AND lower(coalesce(o.status, '')) NOT IN ('cancelled', 'rejected')
	          ) u ON true`
	args := []any{}
	if ownerID != "" {
		query += ` WHERE btrim(dc.restaurant_id) IN (` + ownedStoresSQL + `)`
		args = append(args, ownerID)
	}
	query += ` ORDER BY dc.created_on DESC`

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	now := time.Now()
	discounts := []models.DiscountCampaign{}
	for rows.Next() {
		var d models.DiscountCampaign
		var times []byte
		if err := rows.Scan(
			&d.ID, &d.RestaurantID, &d.Code, &d.Type, &d.Segment, &d.Percent,
			&d.FlatAmount, &d.MinOrderValue, &d.CappingAmount, &d.StartDate,
			&d.EndDate, &d.Status, &times, &d.Uses, &d.Given,
		); err != nil {
			return nil, err
		}
		if d.ActiveTimes, err = models.ParseDishTimes(times); err != nil {
			return nil, fmt.Errorf("discount %s: %w", d.ID, err)
		}
		d.DishAvailability = models.Availability(d.ActiveTimes, now, models.MarketLocation())
		discounts = append(discounts, d)
	}
	return discounts, rows.Err()
}

func (r *MarketingRepository) CreateDiscount(ctx context.Context, d models.DiscountCampaign) (models.DiscountCampaign, error) {
	if d.ID == "" {
		d.ID = GetIdToRecord("DISC")
	}
	// Its dates decide when it runs. "upcoming" was the default before, but
	// nothing ever made an upcoming discount active, so it never ran.
	if d.Status == "" {
		d.Status = "active"
	}

	// The controller has already checked and normalised ActiveTimes.
	var times []byte
	if d.ActiveTimes != nil {
		b, err := json.Marshal(d.ActiveTimes)
		if err != nil {
			return d, fmt.Errorf("encode discount times: %w", err)
		}
		times = b
	}

	query := `INSERT INTO discount_campaigns
	          (id, restaurant_id, code, type, segment, percent, flat_amount,
	           min_order_value, capping_amount, start_date, end_date, status,
	           active_times, created_on, last_updated_on)
	          VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14, $14)`

	now := time.Now()
	_, err := r.db.Exec(ctx, query,
		d.ID, d.RestaurantID, d.Code, d.Type, d.Segment, d.Percent, d.FlatAmount,
		d.MinOrderValue, d.CappingAmount, d.StartDate, d.EndDate, d.Status,
		times, now,
	)
	if err != nil {
		return d, err
	}
	d.DishAvailability = models.Availability(d.ActiveTimes, now, models.MarketLocation())
	return d, nil
}

// ownerID: as for GetDiscounts.
func (r *MarketingRepository) GetAdCampaigns(ctx context.Context, ownerID string) ([]models.AdCampaign, error) {
	query := `SELECT id, restaurant_id, kind, name, status, cpc, target_customers,
	                 timeslot, outlet_ids, start_date, duration_days, budget_line,
	                 clicks, spend
	          FROM ad_campaigns`
	args := []any{}
	if ownerID != "" {
		query += ` WHERE btrim(restaurant_id) IN (` + ownedStoresSQL + `)`
		args = append(args, ownerID)
	}
	query += ` ORDER BY created_on DESC`

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	ads := []models.AdCampaign{}
	for rows.Next() {
		var a models.AdCampaign
		if err := rows.Scan(
			&a.ID, &a.RestaurantID, &a.Kind, &a.Name, &a.Status, &a.Cpc,
			&a.TargetCustomers, &a.Timeslot, &a.OutletIDs, &a.StartDate,
			&a.DurationDays, &a.BudgetLine, &a.Clicks, &a.Spend,
		); err != nil {
			return nil, err
		}
		a.EndDate = adEndDate(a.StartDate, a.DurationDays)
		ads = append(ads, a)
	}
	return ads, rows.Err()
}

func (r *MarketingRepository) CreateAdCampaign(ctx context.Context, a models.AdCampaign) (models.AdCampaign, error) {
	if a.ID == "" {
		a.ID = GetIdToRecord("ADCP")
	}
	// Its dates decide when customers see it; "upcoming" was never started.
	if a.Status == "" || a.Status == "upcoming" {
		a.Status = "active"
	}
	if a.OutletIDs == nil {
		a.OutletIDs = []string{}
	}

	query := `INSERT INTO ad_campaigns
	          (id, restaurant_id, kind, name, status, cpc, target_customers,
	           timeslot, outlet_ids, start_date, duration_days, budget_line,
	           clicks, spend, created_on, last_updated_on)
	          VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $15)`

	_, err := r.db.Exec(ctx, query,
		a.ID, a.RestaurantID, a.Kind, a.Name, a.Status, a.Cpc, a.TargetCustomers,
		a.Timeslot, a.OutletIDs, a.StartDate, a.DurationDays, a.BudgetLine,
		a.Clicks, a.Spend, time.Now(),
	)
	a.EndDate = adEndDate(a.StartDate, a.DurationDays)
	return a, err
}

func (r *MarketingRepository) StopAdCampaign(ctx context.Context, id string) error {
	query := `UPDATE ad_campaigns
	          SET status = 'inactive', last_updated_on = $1
	          WHERE id = $2`

	result, err := r.db.Exec(ctx, query, time.Now(), id)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return errors.New("ad campaign not found")
	}
	return nil
}

func (r *MarketingRepository) GetAdPacks(ctx context.Context) ([]models.AdPack, error) {
	query := `SELECT id, tier, description, clicks, price, cpc, duration_days
	          FROM ad_packs ORDER BY price ASC`

	rows, err := r.db.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	packs := []models.AdPack{}
	for rows.Next() {
		var p models.AdPack
		if err := rows.Scan(
			&p.ID, &p.Tier, &p.Description, &p.Clicks, &p.Price, &p.Cpc,
			&p.DurationDays,
		); err != nil {
			return nil, err
		}
		packs = append(packs, p)
	}
	return packs, rows.Err()
}

func (r *MarketingRepository) GetOrderOutOfStockItems(ctx context.Context, orderID string) ([]string, error) {
	query := `SELECT product_id FROM order_out_of_stock_items WHERE order_id = $1`

	rows, err := r.db.Query(ctx, query, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	productIDs := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		productIDs = append(productIDs, id)
	}
	return productIDs, rows.Err()
}

func (r *MarketingRepository) CreateVendorOutlet(ctx context.Context, o models.VendorOutlet) (models.VendorOutlet, error) {
	if o.ID == "" {
		o.ID = GetIdToRecord("OUTL")
	}
	if o.Cuisines == nil {
		o.Cuisines = []string{}
	}

	query := `INSERT INTO vendor_outlets
	          (id, restaurant_id, outlet_type, menu, cuisines, cost_for_two,
	           avg_delivery_time, address, packaging_charge, operating_hours,
	           is_active, created_on, last_updated_on)
	          VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9::jsonb, $10::jsonb, $11, $12, $12)`

	_, err := r.db.Exec(ctx, query,
		o.ID, o.RestaurantID, o.OutletType, o.Menu, o.Cuisines, o.CostForTwo,
		o.AvgDeliveryTime, jsonbOrEmpty(o.Address), jsonbOrEmpty(o.PackagingCharge),
		jsonbOrEmpty(o.OperatingHours), o.IsActive, time.Now(),
	)
	return o, err
}

func jsonbOrEmpty(raw []byte) string {
	if len(raw) == 0 {
		return "{}"
	}
	return string(raw)
}

// OwnedRestaurantID is the restaurant userID owns ("" when none), for
// campaigns created from the Partner app.
// ownedStoresSQL lists the store ids account $1 owns: its restaurants and
// its grocery store.
const ownedStoresSQL = `SELECT btrim(id::text) FROM restaurants WHERE created_by = $1
  UNION ALL SELECT btrim(id::text) FROM grocery_profiles WHERE user_id = $1`

func (r *MarketingRepository) OwnedRestaurantID(ctx context.Context, userID string) (string, error) {
	var id string
	// A restaurant, or else a grocery store: grocery products carry the
	// store's id as their outlet, so its coupons match its products.
	err := r.db.QueryRow(ctx, `
		SELECT id FROM (
		  (SELECT id::text AS id, 0 AS kind, is_active, created_on FROM restaurants WHERE created_by = $1)
		  UNION ALL
		  (SELECT id::text, 1, true, created_on FROM grocery_profiles WHERE user_id = $1)
		) s ORDER BY kind, is_active DESC, created_on LIMIT 1`, userID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("find partner restaurant: %w", err)
	}
	return strings.TrimSpace(id), nil
}

// AdCampaignOwnedBy reports whether the campaign exists and belongs to a
// restaurant userID owns.
func (r *MarketingRepository) AdCampaignOwnedBy(ctx context.Context, id, userID string) (found, owned bool, err error) {
	err = r.db.QueryRow(ctx, `
		SELECT true, coalesce(btrim(c.restaurant_id) IN (`+strings.ReplaceAll(ownedStoresSQL, "$1", "$2")+`), false)
		FROM ad_campaigns c WHERE c.id = $1`, id, userID).Scan(&found, &owned)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("check ad campaign owner: %w", err)
	}
	return found, owned, nil
}

// OrderParts reports whether the order exists and whether userID is its
// customer, the store that sells it, or its rider.
func (r *MarketingRepository) OrderParts(ctx context.Context, orderID, userID string) (found, customer, seller, rider bool, err error) {
	return orderParts(ctx, r.db, orderID, userID)
}

// adEndDate is the last day an ad runs: it starts on startDate (YYYY-MM-DD,
// or an ISO time that begins with one) and runs for days days, so 30 days
// from 12 Dec ends on 10 Jan. "" when the start can't be read or no length
// is set.
func adEndDate(startDate string, days int) string {
	if days <= 0 || len(startDate) < 10 {
		return ""
	}
	start, err := time.Parse("2006-01-02", startDate[:10])
	if err != nil {
		return ""
	}
	return start.AddDate(0, 0, days-1).Format("2006-01-02")
}

// ErrAdState is returned when an ad can't be paused or resumed from the
// state it is in (a stopped ad stays stopped).
var ErrAdState = errors.New("the ad can't be changed from its current state")

// PauseAdCampaign hides a running ad from customers until it is resumed.
func (r *MarketingRepository) PauseAdCampaign(ctx context.Context, id string) error {
	return r.moveAd(ctx, id, []string{"active", "upcoming"}, "paused")
}

// ResumeAdCampaign shows a paused ad again.
func (r *MarketingRepository) ResumeAdCampaign(ctx context.Context, id string) error {
	return r.moveAd(ctx, id, []string{"paused"}, "active")
}

func (r *MarketingRepository) moveAd(ctx context.Context, id string, from []string, to string) error {
	tag, err := r.db.Exec(ctx, `UPDATE ad_campaigns SET status = $3, last_updated_on = now()
WHERE id = $1 AND status = ANY($2)`, id, from, to)
	if err != nil {
		return fmt.Errorf("change ad %s: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrAdState
	}
	return nil
}

// AdRunsOn says whether an ad's dates include day (YYYY-MM-DD, the market's
// date). An ad whose dates can't be read runs, as before.
func AdRunsOn(a models.AdCampaign, day string) bool {
	if len(a.StartDate) >= 10 {
		if _, err := time.Parse("2006-01-02", a.StartDate[:10]); err == nil && day < a.StartDate[:10] {
			return false
		}
	}
	return a.EndDate == "" || day <= a.EndDate
}
