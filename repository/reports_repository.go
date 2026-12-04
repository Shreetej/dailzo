package repository

import (
	"context"
	"fmt"
	"strings"
	"time"

	"dailzo/models"
)

// ReportDay is one day of a seller's sales, in the market's time zone.
type ReportDay struct {
	Date   string  `json:"date"` // YYYY-MM-DD
	Sales  float64 `json:"sales"`
	Orders int     `json:"orders"`
}

// ReportDish is one of the seller's dishes and what it sold in the window.
type ReportDish struct {
	ProductID string  `json:"product_id"`
	Name      string  `json:"name"`
	ImageURL  string  `json:"image_url"`
	Units     int     `json:"units"`
	Revenue   float64 `json:"revenue"`
}

// ReportSearch is a customer search in the window and whether the seller has
// a dish that matches it.
type ReportSearch struct {
	Query  string `json:"query"`
	Count  int    `json:"count"`
	OnMenu bool   `json:"on_menu"`
}

// ReportPayment is how many of the seller's orders were paid one way.
type ReportPayment struct {
	Method string `json:"method"`
	Orders int    `json:"orders"`
}

// ReportSummary is the partner's Reports screen: sales by day, earnings after
// Trdin's fee, how customers paid, best sellers, dishes that didn't sell and
// what people searched for. Amounts count only the seller's own items, so a
// mixed order's other seller's lines stay out.
type ReportSummary struct {
	From         string          `json:"from"`
	To           string          `json:"to"`
	Days         []ReportDay     `json:"days"`
	Orders       int             `json:"orders"`
	Units        int             `json:"units"`
	Sales        float64         `json:"sales"`
	AverageOrder float64         `json:"average_order"`
	Delivered    int             `json:"delivered"`
	Cancelled    int             `json:"cancelled"`
	StatusCounts map[string]int  `json:"status_counts"`
	FeePct       float64         `json:"fee_pct"`
	Fee          float64         `json:"fee"`
	Earnings     float64         `json:"earnings"`
	DueNow       float64         `json:"due_now"` // earnings on delivered orders
	Payments     []ReportPayment `json:"payments"`
	BestSellers  []ReportDish    `json:"best_sellers"`
	NoOrders     []ReportDish    `json:"no_orders"`
	DishCount    int             `json:"dish_count"`
	Searches     []ReportSearch  `json:"searches"`
	RatingAvg    float64         `json:"rating_avg"`
	RatingCount  int             `json:"rating_count"`
}

// reportsNow is swapped in tests.
var reportsNow = time.Now

// orderLocalTime turns orders.created_on (a timestamp without time zone,
// written in the database session's zone) into the market's local time.
const orderLocalTime = `((o.created_on AT TIME ZONE current_setting('TimeZone')) AT TIME ZONE $3)`

// Report builds the summary for the last `days` days, today included.
func (r *AnalyticsRepository) Report(ctx context.Context, role, sellerID string, days int) (ReportSummary, error) {
	if days <= 0 || days > 366 {
		days = 7
	}
	loc := models.MarketLocation()
	now := reportsNow().In(loc)
	to := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	from := to.AddDate(0, 0, -(days - 1))
	kind := roleToKind(role)
	pct, err := r.commissionPct(ctx, role, sellerID)
	if err != nil {
		return ReportSummary{}, err
	}
	out := ReportSummary{
		From:         from.Format("2006-01-02"),
		To:           to.Format("2006-01-02"),
		StatusCounts: map[string]int{},
		FeePct:       pct,
		Days:         make([]ReportDay, 0, days),
		Payments:     []ReportPayment{},
		BestSellers:  []ReportDish{},
		NoOrders:     []ReportDish{},
		Searches:     []ReportSearch{},
	}
	byDate := map[string]*ReportDay{}
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		out.Days = append(out.Days, ReportDay{Date: d.Format("2006-01-02")})
		byDate[d.Format("2006-01-02")] = &out.Days[len(out.Days)-1]
	}

	// The seller's lines of every order in the window, one row per order.
	rows, err := r.db.Query(ctx, `
WITH lines AS (
  SELECT o.id, lower(coalesce(o.status,'')) AS status, coalesce(o.payment_method,'') AS method,
         `+orderLocalTime+`::date AS day,
         trim(fp.id) AS pid, (e->>'quantity')::int AS qty,
         (e->>'quantity')::int * (e->>'price')::numeric AS amount
  FROM orders o
  CROSS JOIN LATERAL jsonb_array_elements(coalesce(o.items, '[]'::jsonb)) e
  JOIN food_products fp ON trim(fp.id) = trim(e->>'product_id') AND fp.kind = $1 AND `+sellerOwns("$2")+`
  WHERE `+orderLocalTime+`::date BETWEEN $4::date AND $5::date
)
SELECT id, status, method, day::text, sum(qty)::int, sum(amount)::float8
FROM lines GROUP BY id, status, method, day`,
		kind, sellerID, loc.String(), out.From, out.To)
	if err != nil {
		return out, fmt.Errorf("report orders: %w", err)
	}
	payments := map[string]int{}
	var deliveredSales float64
	for rows.Next() {
		var id, status, method, day string
		var units int
		var amount float64
		if err := rows.Scan(&id, &status, &method, &day, &units, &amount); err != nil {
			rows.Close()
			return out, fmt.Errorf("report orders: %w", err)
		}
		out.StatusCounts[status]++
		if status == "cancelled" || status == "rejected" {
			out.Cancelled++
			continue
		}
		out.Orders++
		out.Units += units
		out.Sales += amount
		if status == "delivered" {
			out.Delivered++
			deliveredSales += amount
		}
		if d, ok := byDate[day]; ok {
			d.Sales += amount
			d.Orders++
		}
		payments[strings.TrimSpace(method)]++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("report orders: %w", err)
	}
	if out.Orders > 0 {
		out.AverageOrder = round2(out.Sales / float64(out.Orders))
	}
	out.Sales = round2(out.Sales)
	out.Fee = round2(out.Sales * pct)
	out.Earnings = round2(out.Sales - out.Fee)
	out.DueNow = round2(deliveredSales * (1 - pct))
	for m, n := range payments {
		out.Payments = append(out.Payments, ReportPayment{Method: m, Orders: n})
	}
	sortPayments(out.Payments)

	// Every dish on the menu with what it sold (cancelled orders left out).
	rows, err = r.db.Query(ctx, `
WITH sold AS (
  SELECT trim(e->>'product_id') AS pid, sum((e->>'quantity')::int)::int AS units,
         sum((e->>'quantity')::int * (e->>'price')::numeric)::float8 AS revenue
  FROM orders o CROSS JOIN LATERAL jsonb_array_elements(coalesce(o.items, '[]'::jsonb)) e
  WHERE `+orderLocalTime+`::date BETWEEN $4::date AND $5::date
    AND lower(coalesce(o.status,'')) NOT IN ('cancelled','rejected')
  GROUP BY 1
)
SELECT trim(fp.id), trim(fp.name), coalesce(fp.image_url,''), coalesce(s.units,0), coalesce(s.revenue,0)
FROM food_products fp LEFT JOIN sold s ON s.pid = trim(fp.id)
WHERE fp.kind = $1 AND `+sellerOwns("$2")+`
ORDER BY coalesce(s.units,0) DESC, coalesce(fp.sort_order, 0), fp.name`,
		kind, sellerID, loc.String(), out.From, out.To)
	if err != nil {
		return out, fmt.Errorf("report dishes: %w", err)
	}
	for rows.Next() {
		var d ReportDish
		if err := rows.Scan(&d.ProductID, &d.Name, &d.ImageURL, &d.Units, &d.Revenue); err != nil {
			rows.Close()
			return out, fmt.Errorf("report dishes: %w", err)
		}
		out.DishCount++
		d.Revenue = round2(d.Revenue)
		if d.Units > 0 {
			if len(out.BestSellers) < 5 {
				out.BestSellers = append(out.BestSellers, d)
			}
		} else {
			out.NoOrders = append(out.NoOrders, d)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("report dishes: %w", err)
	}

	// What customers searched for, and whether one of the seller's dishes
	// matches it.
	rows, err = r.db.Query(ctx, `
SELECT q, count(*)::int,
       EXISTS (SELECT 1 FROM food_products fp WHERE fp.kind = $1 AND `+sellerOwns("$2")+`
               AND (fp.name ILIKE '%' || q || '%' OR coalesce(fp.category,'') ILIKE '%' || q || '%'))
FROM (SELECT lower(trim(query)) AS q, kind, created_on FROM search_logs) s
WHERE length(q) >= 2
  -- Searches made from the other side of the app (or that only find the
  -- other kind's items, since most searches aren't tagged) belong to the
  -- other kind of seller: "atta" isn't a restaurant's lost order.
  AND (s.kind = $1 OR (s.kind IS NULL AND NOT (
        EXISTS (SELECT 1 FROM food_products o WHERE o.kind <> $1
                AND (o.name ILIKE '%' || q || '%' OR coalesce(o.category,'') ILIKE '%' || q || '%'))
    AND NOT EXISTS (SELECT 1 FROM food_products m WHERE m.kind = $1
                AND (m.name ILIKE '%' || q || '%' OR coalesce(m.category,'') ILIKE '%' || q || '%')))))
  AND ((s.created_on AT TIME ZONE current_setting('TimeZone')) AT TIME ZONE $3)::date BETWEEN $4::date AND $5::date
GROUP BY q ORDER BY count(*) DESC, q LIMIT 6`,
		kind, sellerID, loc.String(), out.From, out.To)
	if err != nil {
		return out, fmt.Errorf("report searches: %w", err)
	}
	for rows.Next() {
		var s ReportSearch
		if err := rows.Scan(&s.Query, &s.Count, &s.OnMenu); err != nil {
			rows.Close()
			return out, fmt.Errorf("report searches: %w", err)
		}
		out.Searches = append(out.Searches, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("report searches: %w", err)
	}

	// All-time rating of the seller's restaurants.
	if err := r.db.QueryRow(ctx, `
SELECT coalesce(avg(rt.rating),0)::float8, count(*)::int FROM ratings rt
WHERE rt.entity_id IN (SELECT id FROM restaurants WHERE trim(created_by) = trim($1)
                       UNION SELECT vo.id FROM vendor_outlets vo JOIN restaurants rs ON rs.id = vo.restaurant_id
                             WHERE trim(rs.created_by) = trim($1))`, sellerID).
		Scan(&out.RatingAvg, &out.RatingCount); err != nil {
		return out, fmt.Errorf("report rating: %w", err)
	}
	out.RatingAvg = round2(out.RatingAvg)
	return out, nil
}

func sortPayments(p []ReportPayment) {
	for i := 1; i < len(p); i++ {
		for j := i; j > 0 && (p[j].Orders > p[j-1].Orders || (p[j].Orders == p[j-1].Orders && p[j].Method < p[j-1].Method)); j-- {
			p[j], p[j-1] = p[j-1], p[j]
		}
	}
}
