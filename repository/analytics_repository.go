package repository

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// defaultCommissionPct is used only for a seller with no rate on record. It
// matches the commission_rate column default.
const defaultCommissionPct = 0.15

// commissionPct is the share Trdin keeps from the seller's sales: the rate an
// admin set on their restaurant or grocery store (Admin › Partners › Set
// commission). The rest is the seller's payout.
func (r *AnalyticsRepository) commissionPct(ctx context.Context, role, sellerID string) (float64, error) {
	q := `SELECT commission_rate::float8 FROM restaurants
	      WHERE trim(created_by) = trim($1) AND commission_rate IS NOT NULL ORDER BY created_on LIMIT 1`
	if roleToKind(role) == "grocery" {
		q = `SELECT commission_rate::float8 FROM grocery_profiles
		     WHERE trim(user_id) = trim($1) AND commission_rate IS NOT NULL ORDER BY created_on LIMIT 1`
	}
	var rate float64
	err := r.db.QueryRow(ctx, q, sellerID).Scan(&rate)
	if errors.Is(err, pgx.ErrNoRows) {
		return defaultCommissionPct, nil
	}
	if err != nil {
		return 0, fmt.Errorf("commission rate: %w", err)
	}
	return rate / 100, nil
}

// AnalyticsRepository powers the vendor "Product Intelligence" dashboard
// sections (top products, top categories, low/no-sales). Sales are aggregated
// from the orders.items jsonb array — order_items/product_variants are not
// populated on the customer golden path, so the jsonb is the system of record
// for what actually sold. Products are joined to food_products on the trimmed
// id (ids carry trailing padding) and filtered by kind ('food'|'grocery').
type AnalyticsRepository struct {
	db *pgxpool.Pool
}

func NewAnalyticsRepository(db *pgxpool.Pool) *AnalyticsRepository {
	return &AnalyticsRepository{db: db}
}

// ProductTrend is one top-selling product with period-over-period movement.
type ProductTrend struct {
	ProductID string  `json:"product_id"`
	Name      string  `json:"name"`
	Category  string  `json:"category"`
	UnitsSold int     `json:"units_sold"`
	Revenue   float64 `json:"revenue"`
	TrendPct  float64 `json:"trend_pct"`
	Rank      int     `json:"rank"`
}

// CategoryTrend is one category aggregate with period-over-period movement.
type CategoryTrend struct {
	Category  string  `json:"category"`
	UnitsSold int     `json:"units_sold"`
	Revenue   float64 `json:"revenue"`
	TrendPct  float64 `json:"trend_pct"`
}

// LowSeller is a product that has sold before but is moving slowly / has gone
// quiet in the recent window — a candidate for a promo or delisting.
type LowSeller struct {
	ProductID     string `json:"product_id"`
	Name          string `json:"name"`
	Category      string `json:"category"`
	UnitsSold     int    `json:"units_sold"`
	LastSoldAt    string `json:"last_sold_at"`
	DaysSinceSold int    `json:"days_since_sold"`
}

// roleToKind maps the app's vendor role onto food_products.kind.
func roleToKind(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "grocery":
		return "grocery"
	default: // restaurant / food / unknown → food menu
		return "food"
	}
}

// sellerOwns is a condition that the seller whose user id is the query
// argument arg (the restaurant's creator or the grocery store's user) sells
// product fp. Every vendor figure is the caller's own: these used to add up
// all sellers.
func sellerOwns(arg string) string {
	return `(EXISTS (SELECT 1 FROM restaurants rs WHERE rs.id = fp.restaurant_id AND trim(rs.created_by) = trim(` + arg + `))
  OR EXISTS (SELECT 1 FROM grocery_profiles gp WHERE gp.id = fp.outlet_id AND trim(gp.user_id) = trim(` + arg + `)))`
}

// timeframeDays parses "7d"/"30d"/"90" into a day count (default 7).
func timeframeDays(tf string) int {
	tf = strings.TrimSpace(strings.ToLower(tf))
	tf = strings.TrimSuffix(tf, "d")
	if n, err := strconv.Atoi(tf); err == nil && n > 0 {
		return n
	}
	return 7
}

// ProductTrends returns the seller's top-selling products of a kind in the
// window, with a trend % vs the immediately preceding window of equal length.
func (r *AnalyticsRepository) ProductTrends(ctx context.Context, role, timeframe, sellerID string) ([]ProductTrend, error) {
	days := timeframeDays(timeframe)
	kind := roleToKind(role)
	q := `
WITH cur AS (
  SELECT trim(e->>'product_id') AS pid,
         max(e->>'name') AS name,
         sum((e->>'quantity')::int) AS units,
         sum((e->>'quantity')::int * (e->>'price')::numeric) AS revenue
  FROM orders o CROSS JOIN LATERAL jsonb_array_elements(o.items) e
  WHERE o.order_date >= now() - make_interval(days => $1)
  GROUP BY 1
),
prev AS (
  SELECT trim(e->>'product_id') AS pid, sum((e->>'quantity')::int) AS units
  FROM orders o CROSS JOIN LATERAL jsonb_array_elements(o.items) e
  WHERE o.order_date >= now() - make_interval(days => $1 * 2)
    AND o.order_date <  now() - make_interval(days => $1)
  GROUP BY 1
)
SELECT trim(fp.id), cur.name, coalesce(fp.category,''),
       cur.units, cur.revenue,
       CASE WHEN coalesce(prev.units,0) = 0 THEN 100.0
            ELSE round((cur.units - prev.units) * 100.0 / prev.units, 1) END AS trend_pct
FROM cur
JOIN food_products fp ON trim(fp.id) = cur.pid AND fp.kind = $2 AND ` + sellerOwns("$3") + `
LEFT JOIN prev ON prev.pid = cur.pid
ORDER BY cur.units DESC, cur.revenue DESC
LIMIT 10`
	rows, err := r.db.Query(ctx, q, days, kind, sellerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProductTrend{}
	rank := 0
	for rows.Next() {
		rank++
		var t ProductTrend
		if err := rows.Scan(&t.ProductID, &t.Name, &t.Category, &t.UnitsSold, &t.Revenue, &t.TrendPct); err != nil {
			return nil, err
		}
		t.Rank = rank
		out = append(out, t)
	}
	return out, rows.Err()
}

// CategoryTrends returns the seller's top categories of a kind in the
// window, with a trend % vs the preceding window.
func (r *AnalyticsRepository) CategoryTrends(ctx context.Context, role, timeframe, sellerID string) ([]CategoryTrend, error) {
	days := timeframeDays(timeframe)
	kind := roleToKind(role)
	q := `
WITH cur AS (
  SELECT coalesce(fp.category,'Uncategorised') AS category,
         sum((e->>'quantity')::int) AS units,
         sum((e->>'quantity')::int * (e->>'price')::numeric) AS revenue
  FROM orders o CROSS JOIN LATERAL jsonb_array_elements(o.items) e
  JOIN food_products fp ON trim(fp.id) = trim(e->>'product_id') AND fp.kind = $2 AND ` + sellerOwns("$3") + `
  WHERE o.order_date >= now() - make_interval(days => $1)
  GROUP BY 1
),
prev AS (
  SELECT coalesce(fp.category,'Uncategorised') AS category,
         sum((e->>'quantity')::int) AS units
  FROM orders o CROSS JOIN LATERAL jsonb_array_elements(o.items) e
  JOIN food_products fp ON trim(fp.id) = trim(e->>'product_id') AND fp.kind = $2 AND ` + sellerOwns("$3") + `
  WHERE o.order_date >= now() - make_interval(days => $1 * 2)
    AND o.order_date <  now() - make_interval(days => $1)
  GROUP BY 1
)
SELECT cur.category, cur.units, cur.revenue,
       CASE WHEN coalesce(prev.units,0) = 0 THEN 100.0
            ELSE round((cur.units - prev.units) * 100.0 / prev.units, 1) END AS trend_pct
FROM cur LEFT JOIN prev ON prev.category = cur.category
ORDER BY cur.units DESC, cur.revenue DESC
LIMIT 8`
	rows, err := r.db.Query(ctx, q, days, kind, sellerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CategoryTrend{}
	for rows.Next() {
		var t CategoryTrend
		if err := rows.Scan(&t.Category, &t.UnitsSold, &t.Revenue, &t.TrendPct); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// PayoutSummary is the vendor's next scheduled payout: net of delivered-order
// revenue for the role, with the payout date driven by the reconciliation
// cadence (docs/PAYMENTS_REDESIGN.md).
type PayoutSummary struct {
	NextPayoutDate string  `json:"next_payout_date"`
	Amount         float64 `json:"amount"`
	Status         string  `json:"status"`
}

// TripsPayoutSummary is a delivery payout: delivered trips and fleet
// rewards. Amount is what is paid: a fleet's trips less the rewards its
// riders earned, or a rider's trips plus the rewards they earned.
type TripsPayoutSummary struct {
	PayoutSummary
	TripsAmount float64 `json:"trips_amount"`
	Rewards     float64 `json:"rewards"`
	// Refunds charged to the fleet (complaints and cancelled orders); only
	// set for a fleet.
	Refunds float64 `json:"refunds"`
}

// PayoutSummary computes the seller's payout: their own items in delivered
// orders (of the role's kind), net of platform commission, dated to the next
// reconciliation run. Counting items rather than order totals keeps a mixed
// food-and-grocery order's other seller's items out.
func (r *AnalyticsRepository) PayoutSummary(ctx context.Context, role, sellerID string) (PayoutSummary, error) {
	// Only what no weekly statement has covered yet: it added up every
	// delivered order ever, so once a week was paid, home showed the
	// store's lifetime earnings as its next payout.
	var since time.Time
	if err := r.db.QueryRow(ctx, `SELECT coalesce(max(week_start) + 7, '1970-01-01'::date)::timestamp
		FROM payout_statements WHERE partner_type IN ('restaurant', 'grocery') AND trim(owner_user_id) = trim($1)`,
		sellerID).Scan(&since); err != nil {
		return PayoutSummary{}, fmt.Errorf("payout since: %w", err)
	}
	var gross float64
	if err := r.db.QueryRow(ctx,
		`SELECT coalesce(sum((e->>'quantity')::int * (e->>'price')::numeric), 0)
		 FROM orders o CROSS JOIN LATERAL jsonb_array_elements(coalesce(o.items, '[]'::jsonb)) e
		 JOIN food_products fp ON trim(fp.id) = trim(e->>'product_id') AND fp.kind = $1 AND `+sellerOwns("$2")+`
		 WHERE lower(o.status) = 'delivered'
		   AND coalesce((SELECT max(t.timestamp) FROM delivery_trace_events t WHERE t.order_id = o.id AND t.status = 'delivered'),
		                o.status_changed_on, o.last_updated_on) >= $3`, roleToKind(role), sellerID, since).
		Scan(&gross); err != nil {
		return PayoutSummary{}, err
	}
	pct, err := r.commissionPct(ctx, role, sellerID)
	if err != nil {
		return PayoutSummary{}, err
	}
	net := gross * (1 - pct)

	// Refunds charged to the seller come out of their payout: complaint
	// refunds and refunds for orders Trdin cancelled. Trdin may also hold
	// the payout of any of the seller's stores.
	var refunds float64
	var held bool
	if err := r.db.QueryRow(ctx, `WITH mine AS (
		  SELECT id FROM restaurants WHERE trim(created_by) = trim($1)
		  UNION SELECT id FROM grocery_profiles WHERE trim(user_id) = trim($1))
		SELECT (SELECT coalesce(sum(c.refund_amount),0) FROM complaints c
		    WHERE c.refund_paid_by IN ('restaurant','grocery') AND c.refund_payer_id IN (SELECT id FROM mine)
		      AND coalesce(c.resolved_on, c.created_on) >= $2)::float8
		  + (SELECT coalesce(sum(o.refund_amount),0) FROM orders o
		    WHERE o.refund_paid_by IN ('restaurant','grocery') AND o.refund_payer_id IN (SELECT id FROM mine)
		      AND coalesce(o.cancelled_on, o.last_updated_on) >= $2)::float8,
		  EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type IN ('restaurant','grocery')
		    AND a.partner_id IN (SELECT id FROM mine) AND a.action = 'hold_payouts' AND `+liveActionSQL+`)`,
		sellerID, since).Scan(&refunds, &held); err != nil {
		return PayoutSummary{}, fmt.Errorf("payout refunds: %w", err)
	}
	net -= refunds

	// Payout date follows the reconciliation cadence. Prefer the config's
	// precomputed next_run_on; fall back to a cadence-based estimate.
	date, err := nextPayoutDate(ctx, r.db)
	if err != nil {
		return PayoutSummary{}, err
	}

	status := "pending"
	switch {
	case held:
		status = "on_hold"
	case net > 0:
		status = "scheduled"
	}
	return PayoutSummary{
		NextPayoutDate: date.Format("2006-01-02"),
		Amount:         math.Round(net*100) / 100,
		Status:         status,
	}, nil
}

// ── Vendor store status (open/closed) ───────────────────────────────────────

// GetStoreStatus returns whether the vendor's store is open (defaults to open
// when no row exists yet).
func (r *AnalyticsRepository) GetStoreStatus(ctx context.Context, userID string) (bool, error) {
	var isOpen bool
	err := r.db.QueryRow(ctx,
		`SELECT is_open FROM vendor_store_status WHERE user_id = $1`, userID).
		Scan(&isOpen)
	if err != nil {
		if err == pgx.ErrNoRows {
			return true, nil
		}
		return true, err
	}
	return isOpen, nil
}

// SetStoreStatus upserts the vendor's open/closed switch.
func (r *AnalyticsRepository) SetStoreStatus(ctx context.Context, userID string, isOpen bool) error {
	_, err := r.db.Exec(ctx,
		`INSERT INTO vendor_store_status (user_id, is_open, updated_on)
		 VALUES ($1, $2, CURRENT_TIMESTAMP)
		 ON CONFLICT (user_id) DO UPDATE SET is_open = $2, updated_on = CURRENT_TIMESTAMP`,
		userID, isOpen)
	return err
}

// ── Search-demand logging ────────────────────────────────────────────────────

// LogSearch records one customer search query and how many catalog items it
// matched. Zero/low result_count is what surfaces as unmet demand for vendors.
// ErrBadSearchLog is a search log that can't be a real search.
var ErrBadSearchLog = errors.New("not a search")

// searchLogGap is how long the same person's same search counts once.
const searchLogGap = 10 * time.Minute

// LogSearch records one customer search. searcher is who made it (their
// account, else a hash of where it came from); the same searcher's same
// words within searchLogGap are recorded once, so a repeated search (or a
// script) can't inflate what partners see. Only food and grocery searches
// are tagged with a kind; anything else is left untagged.
func (r *AnalyticsRepository) LogSearch(ctx context.Context, userID, searcher, query, city, kind string, resultCount int) error {
	query = strings.Join(strings.Fields(query), " ")
	city = strings.TrimSpace(city)
	if query == "" {
		return nil
	}
	if len([]rune(query)) > 100 || len([]rune(city)) > 100 || resultCount < 0 || resultCount > 100000 || searcher == "" {
		return ErrBadSearchLog
	}
	if kind != "food" && kind != "grocery" {
		kind = ""
	}
	id := "SRCH" + strconv.FormatInt(time.Now().UnixNano(), 10)
	_, err := r.db.Exec(ctx,
		`INSERT INTO search_logs (id, user_id, searcher, query, city, result_count, kind)
		 SELECT $1, $2, $3::varchar, $4::text, $5, $6, $7
		 WHERE NOT EXISTS (SELECT 1 FROM search_logs
		   WHERE searcher = $3::varchar AND lower(query) = lower($4::text)
		     AND created_on > localtimestamp - make_interval(secs => $8))`,
		id, nullIfEmptyStr(userID), searcher, query, nullIfEmptyStr(city), resultCount, nullIfEmptyStr(kind),
		searchLogGap.Seconds())
	if err != nil {
		return fmt.Errorf("log search: %w", err)
	}
	return nil
}

func nullIfEmptyStr(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// UnmetDemand aggregates search_logs into the queries that repeatedly returned
// no (or almost no) catalog results in the window — the strongest signal of
// products a vendor should add.
func (r *AnalyticsRepository) UnmetDemand(ctx context.Context, role, timeframe string) ([]UnmetDemand, error) {
	days := timeframeDays(timeframe)
	kind := roleToKind(role)
	const q = `
SELECT lower(query) AS q,
       count(*) AS search_count,
       coalesce(max(city), '') AS city,
       to_char(max(created_on), 'YYYY-MM-DD"T"HH24:MI:SS') AS last_seen
FROM search_logs
WHERE created_on >= now() - make_interval(days => $1)
  AND result_count = 0
  AND (kind IS NULL OR kind = $2)
GROUP BY lower(query)
ORDER BY search_count DESC, last_seen DESC
LIMIT 10`
	rows, err := r.db.Query(ctx, q, days, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UnmetDemand{}
	for rows.Next() {
		var u UnmetDemand
		if err := rows.Scan(&u.Query, &u.SearchCount, &u.City, &u.LastSeenAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// UnmetDemand is one search query that repeatedly returned no results.
type UnmetDemand struct {
	Query       string `json:"query"`
	SearchCount int    `json:"search_count"`
	City        string `json:"city"`
	LastSeenAt  string `json:"last_seen_at"`
}

// UnmetDemandAdmin is the platform-wide view of UnmetDemand: unlike the
// per-role vendor version, it doesn't filter by kind (grocery vs food) at
// all, since an admin needs visibility across every partner type.
func (r *AnalyticsRepository) UnmetDemandAdmin(ctx context.Context, timeframe string) ([]UnmetDemand, error) {
	days := timeframeDays(timeframe)
	const q = `
SELECT lower(query) AS q,
       count(*) AS search_count,
       coalesce(max(city), '') AS city,
       to_char(max(created_on), 'YYYY-MM-DD"T"HH24:MI:SS') AS last_seen
FROM search_logs
WHERE created_on >= now() - make_interval(days => $1)
  AND result_count = 0
GROUP BY lower(query)
ORDER BY search_count DESC, last_seen DESC
LIMIT 20`
	rows, err := r.db.Query(ctx, q, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UnmetDemand{}
	for rows.Next() {
		var u UnmetDemand
		if err := rows.Scan(&u.Query, &u.SearchCount, &u.City, &u.LastSeenAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// LowSellers returns products of a kind that have sold at least once but are
// moving slowly — ranked by staleness (days since last sale) then fewest units
// in the window, so the partner can promote or delist them.
func (r *AnalyticsRepository) LowSellers(ctx context.Context, role, timeframe, sellerID string) ([]LowSeller, error) {
	days := timeframeDays(timeframe)
	kind := roleToKind(role)
	q := `
WITH sales AS (
  SELECT trim(e->>'product_id') AS pid,
         max(o.order_date) AS last_sold,
         sum(CASE WHEN o.order_date >= now() - make_interval(days => $1)
                  THEN (e->>'quantity')::int ELSE 0 END) AS units_win
  FROM orders o CROSS JOIN LATERAL jsonb_array_elements(o.items) e
  GROUP BY 1
)
SELECT trim(fp.id), fp.name, coalesce(fp.category,''),
       s.units_win,
       to_char(s.last_sold, 'YYYY-MM-DD"T"HH24:MI:SS'),
       greatest(extract(day from now() - s.last_sold)::int, 0) AS days_since
FROM sales s
JOIN food_products fp ON trim(fp.id) = s.pid AND fp.kind = $2 AND ` + sellerOwns("$3") + `
ORDER BY days_since DESC, s.units_win ASC
LIMIT 10`
	rows, err := r.db.Query(ctx, q, days, kind, sellerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LowSeller{}
	for rows.Next() {
		var t LowSeller
		if err := rows.Scan(&t.ProductID, &t.Name, &t.Category, &t.UnitsSold, &t.LastSoldAt, &t.DaysSinceSold); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}
