package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"dailzo/models"

	"github.com/jackc/pgx/v5"
)

// adCols are the ad_campaigns columns every ad read uses, in scanAd's order.
const adCols = `c.id, c.restaurant_id, c.kind, c.name, c.status, c.cpc, c.target_customers,
	c.timeslot, c.outlet_ids, c.start_date, c.duration_days, c.budget_line,
	c.clicks, c.spend, c.max_clicks, c.slots`

func scanAd(row pgx.Row, extra ...any) (models.AdCampaign, error) {
	var a models.AdCampaign
	dest := []any{&a.ID, &a.RestaurantID, &a.Kind, &a.Name, &a.Status, &a.Cpc,
		&a.TargetCustomers, &a.Timeslot, &a.OutletIDs, &a.StartDate,
		&a.DurationDays, &a.BudgetLine, &a.Clicks, &a.Spend, &a.MaxClicks, &a.Slots}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return a, err
	}
	a.EndDate = adEndDate(a.StartDate, a.DurationDays)
	a.SpendAmount = math.Round(float64(a.Clicks)*a.Cpc*100) / 100
	if a.Slots == nil {
		a.Slots = []string{}
	}
	return a, nil
}

var firstNumber = regexp.MustCompile(`[0-9]+`)

// tapsFromText reads the taps bought from an ad's name or budget line
// ("300 taps", "٣٠٠ نقرة"), for apps that don't send max_clicks.
func tapsFromText(texts ...string) *int {
	digits := strings.NewReplacer("٠", "0", "١", "1", "٢", "2", "٣", "3", "٤", "4",
		"٥", "5", "٦", "6", "٧", "7", "٨", "8", "٩", "9")
	for _, t := range texts {
		if m := firstNumber.FindString(digits.Replace(t)); m != "" {
			if n, err := strconv.Atoi(m); err == nil && n > 0 {
				return &n
			}
		}
	}
	return nil
}

// ErrBadSlot is returned for a time of day that isn't one of models.AdSlots.
var ErrBadSlot = errors.New("unknown time of day for the ad")

// cleanSlots checks and de-duplicates an ad's times of day.
func cleanSlots(slots []string) ([]string, error) {
	out := []string{}
	for _, s := range slots {
		s = strings.TrimSpace(strings.ToLower(s))
		if _, ok := models.AdSlots[s]; !ok {
			return nil, fmt.Errorf("%w: %q", ErrBadSlot, s)
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	// Every time of day is the same as all day.
	if len(out) == len(models.AdSlots) {
		return []string{}, nil
	}
	return out, nil
}

// AdShowing says whether a customer sees ad a at now: it is running, its
// dates and time of day include now, and taps are left.
func AdShowing(a models.AdCampaign, now time.Time) bool {
	local := now.In(models.MarketLocation())
	if a.Status != "active" || !AdRunsOn(a, local.Format("2006-01-02")) {
		return false
	}
	if a.MaxClicks != nil && a.Clicks >= *a.MaxClicks {
		return false
	}
	return models.AdShowsAt(a.Slots, local.Hour())
}

// PublicAds are the ads customers see now, with the store each is for.
// Stores that are off, or that Trdin stopped taking orders from, are left
// out. Cost, spend and taps stay the store's own business.
func (r *MarketingRepository) PublicAds(ctx context.Context, now time.Time) ([]models.AdCampaign, error) {
	rows, err := r.db.Query(ctx, `SELECT `+adCols+`,
	   CASE WHEN rs.id IS NOT NULL THEN 'restaurant' ELSE 'grocery' END,
	   coalesce(rs.name, g.store_name, ''), coalesce(rs.image_path, '')
FROM ad_campaigns c
LEFT JOIN restaurants rs ON btrim(rs.id) = btrim(c.restaurant_id) AND rs.is_active
LEFT JOIN grocery_profiles g ON btrim(g.id) = btrim(c.restaurant_id) AND g.is_active
WHERE c.status = 'active' AND (rs.id IS NOT NULL OR g.id IS NOT NULL)
  AND NOT EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type IN ('restaurant', 'grocery')
                  AND btrim(a.partner_id) = btrim(c.restaurant_id) AND a.action = 'stop_orders' AND `+liveActionSQL+`)
ORDER BY c.created_on`)
	if err != nil {
		return nil, fmt.Errorf("read ads: %w", err)
	}
	defer rows.Close()
	out := []models.AdCampaign{}
	for rows.Next() {
		var kind, name, image string
		a, err := scanAd(rows, &kind, &name, &image)
		if err != nil {
			return nil, fmt.Errorf("read ads: %w", err)
		}
		if !AdShowing(a, now) {
			continue
		}
		a.StoreKind, a.StoreName, a.StoreImage = kind, name, image
		a.Cpc, a.BudgetLine, a.Clicks, a.Spend, a.SpendAmount, a.MaxClicks = 0, "", 0, 0, 0, nil
		out = append(out, a)
	}
	return out, rows.Err()
}

// ErrAdNotShowing is returned for a tap on an ad that isn't showing.
var ErrAdNotShowing = errors.New("this ad isn't showing")

// TapAd counts a customer's tap on an ad and charges the store for it: one
// tap per customer per ad per day, never the store's own, and none once the
// taps bought are used (the ad then ends). counted is false for a tap that
// isn't charged.
func (r *MarketingRepository) TapAd(ctx context.Context, adID, userID string, now time.Time) (counted bool, err error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("tap ad: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	a, err := scanAd(tx.QueryRow(ctx, `SELECT `+adCols+` FROM ad_campaigns c WHERE c.id = $1 FOR UPDATE`, adID))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrAdNotShowing
	}
	if err != nil {
		return false, fmt.Errorf("tap ad: %w", err)
	}
	if !AdShowing(a, now) {
		return false, ErrAdNotShowing
	}
	var own bool
	if err := tx.QueryRow(ctx, `SELECT coalesce(btrim($1) IN (`+strings.ReplaceAll(ownedStoresSQL, "$1", "$2")+`), false)`,
		a.RestaurantID, userID).Scan(&own); err != nil {
		return false, fmt.Errorf("tap ad: %w", err)
	}
	if own {
		return false, nil
	}
	day := now.In(models.MarketLocation()).Format("2006-01-02")
	tag, err := tx.Exec(ctx, `INSERT INTO ad_taps (ad_id, user_id, tap_day) VALUES ($1, $2, $3)
ON CONFLICT DO NOTHING`, adID, userID, day)
	if err != nil {
		return false, fmt.Errorf("tap ad: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	clicks := a.Clicks + 1
	status := a.Status
	if a.MaxClicks != nil && clicks >= *a.MaxClicks {
		status = "inactive"
	}
	if _, err := tx.Exec(ctx, `UPDATE ad_campaigns SET clicks = $2::int, spend = round($2::int * cpc)::int, status = $3,
  last_updated_on = localtimestamp WHERE id = $1`, adID, clicks, status); err != nil {
		return false, fmt.Errorf("tap ad: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("tap ad: %w", err)
	}
	return true, nil
}

// AdsReaching keeps the ads whose store delivers to (lat, lng): an ad for a
// store the customer can't order from would only cost the store a tap.
func (r *MarketingRepository) AdsReaching(ctx context.Context, ads []models.AdCampaign, lat, lng float64) ([]models.AdCampaign, error) {
	areas, err := storeAreas(ctx, r.db)
	if err != nil {
		return nil, fmt.Errorf("ads reaching: %w", err)
	}
	out := make([]models.AdCampaign, 0, len(ads))
	for _, a := range ads {
		if a.RestaurantID == nil {
			continue
		}
		store, ok := areas[strings.TrimSpace(*a.RestaurantID)]
		if !ok {
			continue
		}
		if _, reaches := store.Reach(lat, lng); reaches {
			out = append(out, a)
		}
	}
	return out, nil
}
