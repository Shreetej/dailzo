package repository

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"dailzo/models"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Admin's Reports: how the whole platform did over a period, in the market's
// time zone, compared with the period before. Every figure comes from orders,
// their status history (delivery_trace_events), ratings, complaints and
// searches; nothing is estimated.

// AdminReportsRepository builds admin's Reports.
type AdminReportsRepository struct {
	db *pgxpool.Pool
}

func NewAdminReportsRepository(db *pgxpool.Pool) *AdminReportsRepository {
	return &AdminReportsRepository{db: db}
}

// ReportPeriods are the periods admin can pick.
var ReportPeriods = map[string]bool{"today": true, "7d": true, "30d": true, "month": true}

// AdminReport is every tab of admin's Reports for one period.
type AdminReport struct {
	Period    string          `json:"period"`
	From      string          `json:"from"` // YYYY-MM-DD, market days, both included
	To        string          `json:"to"`
	PrevFrom  string          `json:"prev_from"`
	PrevTo    string          `json:"prev_to"`
	Overview  ReportOverview  `json:"overview"`
	Stores    ReportStores    `json:"stores"`
	Riders    ReportRiders    `json:"riders"`
	Money     ReportMoney     `json:"money"`
	Customers ReportCustomers `json:"customers"`
}

// ReportTotals are the headline numbers of a period.
type ReportTotals struct {
	Paid      float64 `json:"paid"`      // what customers paid on orders not cancelled
	Orders    int     `json:"orders"`    // every order placed, cancelled included
	Kept      int     `json:"kept"`      // orders not cancelled
	Delivered int     `json:"delivered"` // orders placed in the period and delivered
	Customers int     `json:"customers"` // people who placed an order
}

// ReportDayTotal is one market day.
type ReportDayTotal struct {
	Date   string  `json:"date"`
	Paid   float64 `json:"paid"`
	Orders int     `json:"orders"`
}

// ReportStage is how long one step of an order took, in minutes: the middle
// order (median) and the slow end (90th percentile). Count is how many orders
// had both ends of the step; with none, both are 0.
type ReportStage struct {
	Key    string  `json:"key"` // accept | prepare | pickup | deliver | total
	Count  int     `json:"count"`
	Median float64 `json:"median"`
	P90    float64 `json:"p90"`
}

// ReportOverview is the Overview tab.
type ReportOverview struct {
	Now          ReportTotals     `json:"now"`
	Prev         ReportTotals     `json:"prev"`
	AverageOrder float64          `json:"average_order"`
	Days         []ReportDayTotal `json:"days"`
	// What happened to the orders placed in the period.
	Delivered     int           `json:"delivered"`
	InProgress    int           `json:"in_progress"`    // accepted, being made or on the way
	NeverAccepted int           `json:"never_accepted"` // still waiting for the store
	Cancelled     int           `json:"cancelled"`
	Stages        []ReportStage `json:"stages"`
	Hours         []int         `json:"hours"` // orders placed in each market hour, 0–23
}

// ReportStore is one restaurant or grocery store over the period. Sales and
// orders count only the store's own items of orders not cancelled.
type ReportStore struct {
	ID            string  `json:"id"`
	Type          string  `json:"type"` // restaurant | grocery
	Name          string  `json:"name"`
	Sales         float64 `json:"sales"`
	Orders        int     `json:"orders"`
	NeverAccepted int     `json:"never_accepted"`
	Cancelled     int     `json:"cancelled"`
	AcceptCount   int     `json:"accept_count"`
	AcceptMedian  float64 `json:"accept_median"` // minutes
	Rating        float64 `json:"rating"`        // all time
	Ratings       int     `json:"ratings"`
}

// ReportItem is one item that sold.
type ReportItem struct {
	ID    string  `json:"id"`
	Name  string  `json:"name"`
	Store string  `json:"store"`
	Units int     `json:"units"`
	Sales float64 `json:"sales"`
}

// ReportStores is the Stores tab: every active store, best first by sales.
type ReportStores struct {
	Stores      []ReportStore `json:"stores"`
	BestSellers []ReportItem  `json:"best_sellers"`
}

// ReportFleet is one fleet over the period.
type ReportFleet struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Riders     int    `json:"riders"`
	Deliveries int    `json:"deliveries"`
	Complaints int    `json:"complaints"` // found to be the rider's or fleet's fault
}

// ReportRider is one rider over the period.
type ReportRider struct {
	ID         string  `json:"id"` // delivery_profiles.id
	Name       string  `json:"name"`
	Fleet      string  `json:"fleet"`
	Deliveries int     `json:"deliveries"`
	DoorCount  int     `json:"door_count"`
	DoorMedian float64 `json:"door_median"` // picked up to delivered, minutes
	Rating     float64 `json:"rating"`      // all time
	Ratings    int     `json:"ratings"`
	Complaints int     `json:"complaints"`
}

// ReportRiders is the Riders tab.
type ReportRiders struct {
	Riders       int           `json:"riders"`
	OnlineNow    int           `json:"online_now"`
	Deliveries   int           `json:"deliveries"`
	Fleets       []ReportFleet `json:"fleets"`
	Stages       []ReportStage `json:"stages"`  // pickup, deliver
	OnTime       int           `json:"on_time"` // delivered by the time the customer was told
	OnTimeOf     int           `json:"on_time_of"`
	SteppedIn    int           `json:"stepped_in"` // orders Trdin gave to, offered again or took off a rider
	List         []ReportRider `json:"list"`
	NoFleetCount int           `json:"no_fleet_count"`
}

// ReportPayout is what one store or fleet earned on orders of the period.
type ReportPayout struct {
	ID     string  `json:"id"`
	Type   string  `json:"type"` // restaurant | grocery | fleet
	Name   string  `json:"name"`
	Amount float64 `json:"amount"`
	Orders int     `json:"orders"` // delivered orders (trips for a fleet)
	OnHold bool    `json:"on_hold"`
}

// ReportMethod is how customers paid.
type ReportMethod struct {
	Method string  `json:"method"` // cash | card | other
	Orders int     `json:"orders"`
	Paid   float64 `json:"paid"`
}

// ReportMoney is the Money tab. The breakdown counts delivered orders placed
// in the period, the same way partners' payouts are worked out: stores get
// their items less Trdin's commission, fleets SAR 12 a trip, and refunds come
// off whoever pays them.
type ReportMoney struct {
	Paid           float64        `json:"paid"`
	StoreItems     float64        `json:"store_items"`
	Commission     float64        `json:"commission"`
	CommissionPct  float64        `json:"commission_pct"` // commission ÷ store items
	DeliveryFees   float64        `json:"delivery_fees"`
	Trips          int            `json:"trips"`
	TripFee        float64        `json:"trip_fee"`
	RiderPay       float64        `json:"rider_pay"`
	RefundsTrdin   float64        `json:"refunds_trdin"`
	RefundsStores  float64        `json:"refunds_stores"`
	RefundsFleets  float64        `json:"refunds_fleets"`
	Refunds        float64        `json:"refunds"`
	TrdinKeeps     float64        `json:"trdin_keeps"`     // commission + delivery fees − trip pay − refunds Trdin paid
	PartnersEarned float64        `json:"partners_earned"` // store and fleet payouts
	Payouts        []ReportPayout `json:"payouts"`         // biggest first
	Methods        []ReportMethod `json:"methods"`
	Discounts      float64        `json:"discounts"`
	CouponOrders   int            `json:"coupon_orders"`
}

// ReportSearchRow is one thing customers searched for.
type ReportSearchRow struct {
	Query    string `json:"query"`
	Count    int    `json:"count"`
	Results  int    `json:"results"`   // results the latest search found
	LastSeen string `json:"last_seen"` // market time, YYYY-MM-DDTHH:MM:SS
}

// ReportCustomers is the Customers tab.
type ReportCustomers struct {
	Customers         int               `json:"customers"`
	New               int               `json:"new"` // first order ever in the period
	Returning         int               `json:"returning"`
	OrdersPerCustomer float64           `json:"orders_per_customer"`
	AverageOrder      float64           `json:"average_order"`
	Searches          int               `json:"searches"`
	NoResults         int               `json:"no_results"`
	TopSearches       []ReportSearchRow `json:"top_searches"`
	Unfound           []ReportSearchRow `json:"unfound"`
}

// adminReportsNow is swapped in tests.
var adminReportsNow = time.Now

// reportWindow turns a period into its market days and the period before.
func reportWindow(period string, now time.Time) (from, to, prevFrom, prevTo time.Time) {
	to = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	switch period {
	case "today":
		from = to
		prevFrom, prevTo = to.AddDate(0, 0, -1), to.AddDate(0, 0, -1)
	case "7d", "30d":
		n := 7
		if period == "30d" {
			n = 30
		}
		from = to.AddDate(0, 0, -(n - 1))
		prevTo = from.AddDate(0, 0, -1)
		prevFrom = prevTo.AddDate(0, 0, -(n - 1))
	case "month":
		from = time.Date(to.Year(), to.Month(), 1, 0, 0, 0, 0, to.Location())
		// The same days of last month, cut at its last day.
		prevFrom = from.AddDate(0, -1, 0)
		lastOfPrev := from.AddDate(0, 0, -1)
		prevTo = prevFrom.AddDate(0, 0, to.Day()-1)
		if prevTo.After(lastOfPrev) {
			prevTo = lastOfPrev
		}
	}
	return
}

const (
	// rpMarket is orders.created_on (written in the database session's zone)
	// in the market's zone; $1 is the market zone.
	rpMarket = `((o.created_on AT TIME ZONE current_setting('TimeZone')) AT TIME ZONE $1)`
	// rpWindow keeps orders placed between market days $2 and $3.
	rpWindow = rpMarket + `::date BETWEEN $2::date AND $3::date`
	// rpCancelled is a cancelled or rejected order.
	rpCancelled = `lower(coalesce(o.status, '')) IN ('cancelled', 'rejected')`
	// rpTimes is when each step of an order in the window first happened,
	// from its status history. Orders from before the history was kept fall
	// back to the old columns, which are mostly empty.
	rpTimes = `ot AS (
  SELECT o.id, o.created_on AS placed, o.estimated_delivery_time AS eta, o.delivery_person_id AS rider,
    coalesce(min(t.timestamp) FILTER (WHERE t.status IN ('confirmed', 'accepted', 'preparing')), o.accepted_at) AS accepted,
    min(t.timestamp) FILTER (WHERE t.status = 'ready') AS ready,
    min(t.timestamp) FILTER (WHERE t.status IN ('picked_up', 'in_transit', 'out_for_delivery')) AS picked,
    coalesce(min(t.timestamp) FILTER (WHERE t.status = 'delivered'), o.actual_delivery_time) AS delivered
  FROM orders o LEFT JOIN delivery_trace_events t ON t.order_id = o.id AND t.notes = 'status'
  WHERE ` + rpWindow + `
  GROUP BY o.id)`
	// rpLines is every item of an order in the window that belongs to a
	// store, with the store it belongs to.
	rpLines = `lines AS (
  SELECT o.id AS oid, lower(coalesce(o.status, '')) AS ost, coalesce(fp.restaurant_id, fp.outlet_id) AS store,
    CASE WHEN fp.kind = 'grocery' THEN 'grocery' ELSE 'restaurant' END AS typ,
    trim(fp.id) AS pid, (e->>'quantity')::int AS qty,
    (e->>'quantity')::int * (e->>'price')::numeric AS amt
  FROM orders o
  CROSS JOIN LATERAL jsonb_array_elements(coalesce(o.items, '[]'::jsonb)) e
  JOIN food_products fp ON trim(fp.id) = trim(e->>'product_id')
  WHERE ` + rpWindow + ` AND coalesce(fp.restaurant_id, fp.outlet_id) IS NOT NULL)`
	// rpKept is an order the customer paid for: anything not cancelled.
	rpKept = `NOT ` + rpCancelled
)

// rpStores is every restaurant and grocery store with its commission rate
// (Trdin's default where none is set) and whether it is active.
var rpStores = fmt.Sprintf(`st AS (
  SELECT rs.id, 'restaurant' AS typ, coalesce(rs.name, '') AS name,
    coalesce(rs.commission_rate::float8 / 100, %[1]v) AS rate, coalesce(rs.is_active, true) AS active
  FROM restaurants rs
  UNION ALL
  SELECT gp.id, 'grocery', coalesce(gp.store_name, ''), coalesce(gp.commission_rate::float8 / 100, %[1]v),
    coalesce(gp.is_active, true)
  FROM grocery_profiles gp)`, defaultCommissionPct)

// Report builds every tab of admin's Reports for one period.
func (r *AdminReportsRepository) Report(ctx context.Context, period string) (AdminReport, error) {
	if !ReportPeriods[period] {
		return AdminReport{}, fmt.Errorf("unknown period %q", period)
	}
	loc := models.MarketLocation()
	from, to, prevFrom, prevTo := reportWindow(period, adminReportsNow().In(loc))
	day := func(t time.Time) string { return t.Format("2006-01-02") }
	out := AdminReport{Period: period, From: day(from), To: day(to), PrevFrom: day(prevFrom), PrevTo: day(prevTo)}
	args := []any{loc.String(), out.From, out.To}

	var err error
	if out.Overview.Now, err = r.totals(ctx, loc.String(), out.From, out.To); err != nil {
		return out, err
	}
	if out.Overview.Prev, err = r.totals(ctx, loc.String(), out.PrevFrom, out.PrevTo); err != nil {
		return out, err
	}
	if err := r.overview(ctx, args, from, to, &out.Overview); err != nil {
		return out, err
	}
	if err := r.stores(ctx, args, &out.Stores); err != nil {
		return out, err
	}
	if err := r.riders(ctx, args, &out.Riders); err != nil {
		return out, err
	}
	if err := r.money(ctx, args, &out.Money); err != nil {
		return out, err
	}
	if err := r.customers(ctx, args, &out.Customers); err != nil {
		return out, err
	}
	out.Customers.Customers = out.Overview.Now.Customers
	out.Customers.AverageOrder = out.Overview.AverageOrder
	if out.Customers.Customers > 0 {
		out.Customers.OrdersPerCustomer = round2(float64(out.Overview.Now.Orders) / float64(out.Customers.Customers))
	}
	out.Customers.Returning = out.Customers.Customers - out.Customers.New
	return out, nil
}

func (r *AdminReportsRepository) totals(ctx context.Context, tz, from, to string) (ReportTotals, error) {
	var t ReportTotals
	err := r.db.QueryRow(ctx, `SELECT
  coalesce(sum(o.total_amount) FILTER (WHERE `+rpKept+`), 0)::float8,
  count(*)::int,
  count(*) FILTER (WHERE `+rpKept+`)::int,
  count(*) FILTER (WHERE lower(o.status) = 'delivered')::int,
  count(DISTINCT o.user_id)::int
FROM orders o WHERE `+rpWindow, tz, from, to).Scan(&t.Paid, &t.Orders, &t.Kept, &t.Delivered, &t.Customers)
	if err != nil {
		return t, fmt.Errorf("report totals: %w", err)
	}
	t.Paid = round2(t.Paid)
	return t, nil
}

// stagesSQL is each step's time over the orders in ot that went through it.
// $4 lists the steps wanted.
const stagesSQL = `, steps AS (
  SELECT 'accept' AS k, extract(epoch FROM accepted - placed) / 60 AS m FROM ot WHERE accepted >= placed
  UNION ALL SELECT 'prepare', extract(epoch FROM ready - accepted) / 60 FROM ot WHERE ready >= accepted
  UNION ALL SELECT 'pickup', extract(epoch FROM picked - ready) / 60 FROM ot WHERE picked >= ready
  UNION ALL SELECT 'deliver', extract(epoch FROM delivered - picked) / 60 FROM ot WHERE delivered >= picked
  UNION ALL SELECT 'total', extract(epoch FROM delivered - placed) / 60 FROM ot WHERE delivered >= placed)
SELECT k, count(*)::int, percentile_cont(0.5) WITHIN GROUP (ORDER BY m)::float8,
  percentile_cont(0.9) WITHIN GROUP (ORDER BY m)::float8
FROM steps WHERE k = ANY($4) GROUP BY k`

func (r *AdminReportsRepository) stages(ctx context.Context, args []any, keys []string) ([]ReportStage, error) {
	rows, err := r.db.Query(ctx, `WITH `+rpTimes+stagesSQL, append(args, keys)...)
	if err != nil {
		return nil, fmt.Errorf("report times: %w", err)
	}
	defer rows.Close()
	got := map[string]ReportStage{}
	for rows.Next() {
		var s ReportStage
		if err := rows.Scan(&s.Key, &s.Count, &s.Median, &s.P90); err != nil {
			return nil, fmt.Errorf("report times: %w", err)
		}
		s.Median, s.P90 = round1(s.Median), round1(s.P90)
		got[s.Key] = s
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("report times: %w", err)
	}
	out := make([]ReportStage, 0, len(keys))
	for _, k := range keys {
		s := got[k]
		s.Key = k
		out = append(out, s)
	}
	return out, nil
}

func (r *AdminReportsRepository) overview(ctx context.Context, args []any, from, to time.Time, o *ReportOverview) error {
	if o.Now.Kept > 0 {
		o.AverageOrder = round2(o.Now.Paid / float64(o.Now.Kept))
	}
	byDate := map[string]int{}
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		byDate[d.Format("2006-01-02")] = len(o.Days)
		o.Days = append(o.Days, ReportDayTotal{Date: d.Format("2006-01-02")})
	}
	o.Hours = make([]int, 24)
	rows, err := r.db.Query(ctx, `SELECT `+rpMarket+`::date::text, extract(hour FROM `+rpMarket+`)::int,
  lower(coalesce(o.status, '')), coalesce(o.total_amount, 0)::float8
FROM orders o WHERE `+rpWindow, args...)
	if err != nil {
		return fmt.Errorf("report orders: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var date, status string
		var hour int
		var paid float64
		if err := rows.Scan(&date, &hour, &status, &paid); err != nil {
			return fmt.Errorf("report orders: %w", err)
		}
		if hour >= 0 && hour < 24 {
			o.Hours[hour]++
		}
		switch status {
		case "cancelled", "rejected":
			o.Cancelled++
			continue
		case "delivered":
			o.Delivered++
		case "pending":
			o.NeverAccepted++
		default:
			o.InProgress++
		}
		if i, ok := byDate[date]; ok {
			o.Days[i].Paid += paid
			o.Days[i].Orders++
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("report orders: %w", err)
	}
	for i := range o.Days {
		o.Days[i].Paid = round2(o.Days[i].Paid)
	}
	o.Stages, err = r.stages(ctx, args, []string{"accept", "prepare", "pickup", "deliver", "total"})
	return err
}

func (r *AdminReportsRepository) stores(ctx context.Context, args []any, s *ReportStores) error {
	rows, err := r.db.Query(ctx, `WITH `+rpStores+`, `+rpLines+`, `+rpTimes+`,
per AS (
  SELECT store, oid, min(ost) AS ost, sum(amt) AS amt FROM lines GROUP BY store, oid),
acc AS (
  SELECT p.store, count(*)::int AS n,
    percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM ot.accepted - ot.placed) / 60)::float8 AS med
  FROM per p JOIN ot ON ot.id = p.oid WHERE ot.accepted >= ot.placed GROUP BY p.store),
rt AS (
  SELECT st.id, avg(r.rating)::float8 AS avg, count(r.*)::int AS n
  FROM st JOIN ratings r ON (st.typ = 'restaurant' AND r.entity_type IN ('restaurant', 'outlet')
      AND (r.entity_id = st.id OR r.entity_id IN (SELECT v.id FROM vendor_outlets v WHERE v.restaurant_id = st.id)))
    OR (st.typ = 'grocery' AND r.entity_type = 'grocery' AND r.entity_id = st.id)
  GROUP BY st.id)
SELECT st.id, st.typ, st.name,
  coalesce((SELECT sum(amt) FROM per WHERE per.store = st.id AND per.ost NOT IN ('cancelled', 'rejected')), 0)::float8,
  (SELECT count(*) FROM per WHERE per.store = st.id AND per.ost NOT IN ('cancelled', 'rejected'))::int,
  (SELECT count(*) FROM per WHERE per.store = st.id AND per.ost = 'pending')::int,
  (SELECT count(*) FROM per WHERE per.store = st.id AND per.ost IN ('cancelled', 'rejected'))::int,
  coalesce(acc.n, 0), coalesce(acc.med, 0), coalesce(rt.avg, 0), coalesce(rt.n, 0)
FROM st LEFT JOIN acc ON acc.store = st.id LEFT JOIN rt ON rt.id = st.id
-- Stores switched off stay out unless they still had orders.
WHERE st.active OR EXISTS (SELECT 1 FROM per WHERE per.store = st.id)`, args...)
	if err != nil {
		return fmt.Errorf("report stores: %w", err)
	}
	defer rows.Close()
	s.Stores = []ReportStore{}
	for rows.Next() {
		var x ReportStore
		if err := rows.Scan(&x.ID, &x.Type, &x.Name, &x.Sales, &x.Orders, &x.NeverAccepted, &x.Cancelled,
			&x.AcceptCount, &x.AcceptMedian, &x.Rating, &x.Ratings); err != nil {
			return fmt.Errorf("report stores: %w", err)
		}
		x.ID, x.Name = strings.TrimSpace(x.ID), strings.TrimSpace(x.Name)
		x.Sales, x.AcceptMedian, x.Rating = round2(x.Sales), round1(x.AcceptMedian), round1(x.Rating)
		s.Stores = append(s.Stores, x)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("report stores: %w", err)
	}
	sort.SliceStable(s.Stores, func(i, j int) bool {
		a, b := s.Stores[i], s.Stores[j]
		if a.Sales != b.Sales {
			return a.Sales > b.Sales
		}
		if a.Orders != b.Orders {
			return a.Orders > b.Orders
		}
		return a.Name < b.Name
	})

	rows, err = r.db.Query(ctx, `WITH `+rpLines+`
SELECT l.pid, coalesce(trim(fp.name), ''),
  coalesce((SELECT rs.name FROM restaurants rs WHERE rs.id = l.store),
           (SELECT gp.store_name FROM grocery_profiles gp WHERE gp.id = l.store), ''),
  sum(l.qty)::int, sum(l.amt)::float8
FROM lines l JOIN food_products fp ON trim(fp.id) = l.pid
WHERE l.ost NOT IN ('cancelled', 'rejected')
GROUP BY l.pid, fp.name, l.store ORDER BY sum(l.qty) DESC, sum(l.amt) DESC, fp.name LIMIT 5`, args...)
	if err != nil {
		return fmt.Errorf("report best sellers: %w", err)
	}
	defer rows.Close()
	s.BestSellers = []ReportItem{}
	for rows.Next() {
		var it ReportItem
		if err := rows.Scan(&it.ID, &it.Name, &it.Store, &it.Units, &it.Sales); err != nil {
			return fmt.Errorf("report best sellers: %w", err)
		}
		it.Sales = round2(it.Sales)
		s.BestSellers = append(s.BestSellers, it)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("report best sellers: %w", err)
	}
	return nil
}

// rpSteppedIn is a step Trdin took on an order's rider.
const rpSteppedIn = `('trdin_assigned', 'trdin_reoffered', 'trdin_released')`

func (r *AdminReportsRepository) riders(ctx context.Context, args []any, x *ReportRiders) error {
	if err := r.db.QueryRow(ctx, `SELECT
  (SELECT count(*) FROM delivery_profiles WHERE coalesce(is_active, true))::int,
  (SELECT count(*) FROM delivery_profiles WHERE coalesce(is_active, true) AND coalesce(is_online, false))::int,
  (SELECT count(*) FROM orders o WHERE `+rpWindow+` AND lower(o.status) = 'delivered' AND o.delivery_person_id IS NOT NULL)::int,
  (SELECT count(DISTINCT t.order_id) FROM delivery_trace_events t JOIN orders o ON o.id = t.order_id
     WHERE `+rpWindow+` AND t.status IN `+rpSteppedIn+`)::int,
  (SELECT count(*) FROM delivery_profiles WHERE coalesce(is_active, true) AND vendor_id IS NULL)::int`, args...).
		Scan(&x.Riders, &x.OnlineNow, &x.Deliveries, &x.SteppedIn, &x.NoFleetCount); err != nil {
		return fmt.Errorf("report riders: %w", err)
	}

	// Fleets switched off stay out unless their riders delivered.
	rows, err := r.db.Query(ctx, `SELECT f.id, f.name, f.riders, f.deliveries, f.complaints FROM (SELECT v.id, coalesce(v.company_name, '') AS name,
  (SELECT count(*) FROM delivery_profiles dp WHERE dp.vendor_id = v.id AND coalesce(dp.is_active, true))::int AS riders,
  (SELECT count(*) FROM orders o JOIN delivery_profiles dp ON dp.user_id = o.delivery_person_id
     WHERE dp.vendor_id = v.id AND `+rpWindow+` AND lower(o.status) = 'delivered')::int AS deliveries,
  (SELECT count(*) FROM complaints c JOIN orders o ON o.id = c.order_id
     JOIN delivery_profiles dp ON dp.user_id = o.delivery_person_id
     WHERE dp.vendor_id = v.id AND c.culprit IN ('rider', 'fleet') AND `+rpWindow+`)::int AS complaints,
  coalesce(v.is_active, true) AS active
FROM delivery_vendor_profiles v) f WHERE f.active OR f.deliveries > 0
ORDER BY f.deliveries DESC, f.name`, args...)
	if err != nil {
		return fmt.Errorf("report fleets: %w", err)
	}
	defer rows.Close()
	x.Fleets = []ReportFleet{}
	for rows.Next() {
		var f ReportFleet
		if err := rows.Scan(&f.ID, &f.Name, &f.Riders, &f.Deliveries, &f.Complaints); err != nil {
			return fmt.Errorf("report fleets: %w", err)
		}
		f.ID, f.Name = strings.TrimSpace(f.ID), strings.TrimSpace(f.Name)
		x.Fleets = append(x.Fleets, f)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("report fleets: %w", err)
	}

	if x.Stages, err = r.stages(ctx, args, []string{"pickup", "deliver"}); err != nil {
		return err
	}
	if err := r.db.QueryRow(ctx, `WITH `+rpTimes+`
SELECT count(*) FILTER (WHERE delivered <= eta)::int, count(*)::int
FROM ot WHERE delivered IS NOT NULL AND eta IS NOT NULL`, args...).Scan(&x.OnTime, &x.OnTimeOf); err != nil {
		return fmt.Errorf("report on time: %w", err)
	}

	rows, err = r.db.Query(ctx, `WITH `+rpTimes+`
SELECT dp.id, coalesce(dp.name, ''), coalesce(v.company_name, ''),
  (SELECT count(*) FROM ot WHERE ot.rider = dp.user_id AND ot.delivered IS NOT NULL)::int,
  (SELECT count(*) FROM ot WHERE ot.rider = dp.user_id AND ot.delivered >= ot.picked)::int,
  coalesce((SELECT percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM ot.delivered - ot.picked) / 60)
     FROM ot WHERE ot.rider = dp.user_id AND ot.delivered >= ot.picked), 0)::float8,
  coalesce((SELECT avg(rating) FROM ratings WHERE entity_type = 'delivery' AND entity_id = dp.user_id), 0)::float8,
  (SELECT count(*) FROM ratings WHERE entity_type = 'delivery' AND entity_id = dp.user_id)::int,
  (SELECT count(*) FROM complaints c JOIN ot ON ot.id = c.order_id WHERE ot.rider = dp.user_id AND c.culprit = 'rider')::int
FROM delivery_profiles dp LEFT JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id
WHERE coalesce(dp.is_active, true)`, args...)
	if err != nil {
		return fmt.Errorf("report rider list: %w", err)
	}
	defer rows.Close()
	x.List = []ReportRider{}
	for rows.Next() {
		var d ReportRider
		if err := rows.Scan(&d.ID, &d.Name, &d.Fleet, &d.Deliveries, &d.DoorCount, &d.DoorMedian, &d.Rating, &d.Ratings,
			&d.Complaints); err != nil {
			return fmt.Errorf("report rider list: %w", err)
		}
		d.ID, d.Name, d.Fleet = strings.TrimSpace(d.ID), strings.TrimSpace(d.Name), strings.TrimSpace(d.Fleet)
		d.DoorMedian, d.Rating = round1(d.DoorMedian), round1(d.Rating)
		x.List = append(x.List, d)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("report rider list: %w", err)
	}
	sort.SliceStable(x.List, func(i, j int) bool {
		if x.List[i].Deliveries != x.List[j].Deliveries {
			return x.List[i].Deliveries > x.List[j].Deliveries
		}
		return x.List[i].Name < x.List[j].Name
	})
	return nil
}

func (r *AdminReportsRepository) money(ctx context.Context, args []any, m *ReportMoney) error {
	m.TripFee = deliveryFeePerTrip
	// Delivered orders: what customers paid, delivery fees and trips.
	if err := r.db.QueryRow(ctx, `SELECT coalesce(sum(o.total_amount), 0)::float8, coalesce(sum(o.delivery_fee), 0)::float8,
  count(*) FILTER (WHERE o.delivery_person_id IS NOT NULL)::int
FROM orders o WHERE `+rpWindow+` AND lower(o.status) = 'delivered'`, args...).
		Scan(&m.Paid, &m.DeliveryFees, &m.Trips); err != nil {
		return fmt.Errorf("report money: %w", err)
	}

	// Refunds on orders of the period and complaints raised in it, by who
	// paid them. Anything not charged to a store or fleet is Trdin's.
	rows, err := r.db.Query(ctx, `WITH rf AS (
  SELECT o.refund_paid_by AS payer, o.refund_payer_id AS pid, o.refund_amount AS amt FROM orders o
  WHERE `+rpWindow+` AND coalesce(o.refund_amount, 0) > 0
  UNION ALL
  SELECT c.refund_paid_by, c.refund_payer_id, c.refund_amount FROM complaints c
  WHERE coalesce(c.refund_amount, 0) > 0
    AND ((c.created_on AT TIME ZONE current_setting('TimeZone')) AT TIME ZONE $1)::date BETWEEN $2::date AND $3::date)
SELECT coalesce(payer, ''), coalesce(trim(pid), ''), sum(amt)::float8 FROM rf GROUP BY 1, 2`, args...)
	if err != nil {
		return fmt.Errorf("report refunds: %w", err)
	}
	defer rows.Close()
	refundsBy := map[string]float64{} // payer id → refunds charged to it
	for rows.Next() {
		var payer, pid string
		var amt float64
		if err := rows.Scan(&payer, &pid, &amt); err != nil {
			return fmt.Errorf("report refunds: %w", err)
		}
		switch payer {
		case "restaurant", "grocery":
			m.RefundsStores += amt
			refundsBy[pid] += amt
		case "fleet":
			m.RefundsFleets += amt
			refundsBy[pid] += amt
		default:
			m.RefundsTrdin += amt
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("report refunds: %w", err)
	}

	// What each store earned on its items of delivered orders.
	m.Payouts = []ReportPayout{}
	rows, err = r.db.Query(ctx, `WITH `+rpStores+`, `+rpLines+`
SELECT st.id, st.typ, st.name, sum(l.amt)::float8, st.rate, count(DISTINCT l.oid)::int,
  EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type = st.typ AND a.partner_id = st.id
    AND a.action = 'hold_payouts' AND `+liveActionSQL+`)
FROM lines l JOIN st ON st.id = l.store AND st.typ = l.typ
WHERE l.ost = 'delivered' GROUP BY st.id, st.typ, st.name, st.rate`, args...)
	if err != nil {
		return fmt.Errorf("report store payouts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var p ReportPayout
		var items, rate float64
		if err := rows.Scan(&p.ID, &p.Type, &p.Name, &items, &rate, &p.Orders, &p.OnHold); err != nil {
			return fmt.Errorf("report store payouts: %w", err)
		}
		p.ID, p.Name = strings.TrimSpace(p.ID), strings.TrimSpace(p.Name)
		m.StoreItems += items
		m.Commission += items * rate
		p.Amount = round2(items*(1-rate) - refundsBy[p.ID])
		m.Payouts = append(m.Payouts, p)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("report store payouts: %w", err)
	}

	// What each fleet earned: SAR 12 a trip, less refunds charged to it.
	rows, err = r.db.Query(ctx, `SELECT v.id, coalesce(v.company_name, ''), count(o.id)::int,
  EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type = 'fleet' AND a.partner_id = v.id
    AND a.action = 'hold_payouts' AND `+liveActionSQL+`)
FROM orders o JOIN delivery_profiles dp ON dp.user_id = o.delivery_person_id
JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id
WHERE `+rpWindow+` AND lower(o.status) = 'delivered' GROUP BY v.id, v.company_name`, args...)
	if err != nil {
		return fmt.Errorf("report fleet payouts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		p := ReportPayout{Type: "fleet"}
		if err := rows.Scan(&p.ID, &p.Name, &p.Orders, &p.OnHold); err != nil {
			return fmt.Errorf("report fleet payouts: %w", err)
		}
		p.ID, p.Name = strings.TrimSpace(p.ID), strings.TrimSpace(p.Name)
		p.Amount = round2(float64(p.Orders)*deliveryFeePerTrip - refundsBy[p.ID])
		m.Payouts = append(m.Payouts, p)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("report fleet payouts: %w", err)
	}
	for _, p := range m.Payouts {
		m.PartnersEarned += p.Amount
	}
	sort.SliceStable(m.Payouts, func(i, j int) bool {
		if m.Payouts[i].Amount != m.Payouts[j].Amount {
			return m.Payouts[i].Amount > m.Payouts[j].Amount
		}
		return m.Payouts[i].Name < m.Payouts[j].Name
	})

	m.RiderPay = float64(m.Trips) * deliveryFeePerTrip
	m.Refunds = m.RefundsTrdin + m.RefundsStores + m.RefundsFleets
	m.TrdinKeeps = m.Commission + m.DeliveryFees - m.RiderPay - m.RefundsTrdin
	if m.StoreItems > 0 {
		m.CommissionPct = round1(m.Commission / m.StoreItems * 100)
	}
	for _, v := range []*float64{&m.Paid, &m.StoreItems, &m.Commission, &m.DeliveryFees, &m.RiderPay, &m.RefundsTrdin,
		&m.RefundsStores, &m.RefundsFleets, &m.Refunds, &m.TrdinKeeps, &m.PartnersEarned} {
		*v = round2(*v)
	}

	// How customers paid for orders not cancelled, and discounts given.
	rows, err = r.db.Query(ctx, `SELECT CASE
    WHEN lower(coalesce(o.payment_method, '')) ~ '(cash|cod)' THEN 'cash'
    WHEN lower(coalesce(o.payment_method, '')) ~ '(card|online|mada|apple|stc|visa|master)' THEN 'card'
    ELSE 'other' END,
  count(*)::int, coalesce(sum(o.total_amount), 0)::float8
FROM orders o WHERE `+rpWindow+` AND `+rpKept+` GROUP BY 1 ORDER BY 2 DESC, 1`, args...)
	if err != nil {
		return fmt.Errorf("report payment methods: %w", err)
	}
	defer rows.Close()
	m.Methods = []ReportMethod{}
	for rows.Next() {
		var x ReportMethod
		if err := rows.Scan(&x.Method, &x.Orders, &x.Paid); err != nil {
			return fmt.Errorf("report payment methods: %w", err)
		}
		x.Paid = round2(x.Paid)
		m.Methods = append(m.Methods, x)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("report payment methods: %w", err)
	}
	if err := r.db.QueryRow(ctx, `SELECT coalesce(sum(o.discount_amount), 0)::float8,
  count(*) FILTER (WHERE coalesce(trim(o.coupon_code), '') <> '')::int
FROM orders o WHERE `+rpWindow+` AND `+rpKept, args...).Scan(&m.Discounts, &m.CouponOrders); err != nil {
		return fmt.Errorf("report discounts: %w", err)
	}
	m.Discounts = round2(m.Discounts)
	return nil
}

func (r *AdminReportsRepository) customers(ctx context.Context, args []any, c *ReportCustomers) error {
	// New: the customer's first order ever was placed in the period.
	if err := r.db.QueryRow(ctx, `SELECT count(*)::int FROM (
  SELECT o.user_id FROM orders o WHERE o.user_id IS NOT NULL GROUP BY o.user_id
  HAVING `+strings.ReplaceAll(rpMarket, "o.created_on", "min(o.created_on)")+`::date BETWEEN $2::date AND $3::date) n`, args...).
		Scan(&c.New); err != nil {
		return fmt.Errorf("report new customers: %w", err)
	}

	const searchMarket = `((s.created_on AT TIME ZONE current_setting('TimeZone')) AT TIME ZONE $1)`
	if err := r.db.QueryRow(ctx, `SELECT count(*)::int, count(*) FILTER (WHERE coalesce(s.result_count, 0) = 0)::int
FROM search_logs s WHERE length(trim(s.query)) >= 2 AND `+searchMarket+`::date BETWEEN $2::date AND $3::date`, args...).
		Scan(&c.Searches, &c.NoResults); err != nil {
		return fmt.Errorf("report searches: %w", err)
	}

	read := func(where string, limit int) ([]ReportSearchRow, error) {
		rows, err := r.db.Query(ctx, `WITH s AS (
  SELECT lower(trim(s.query)) AS q, coalesce(s.result_count, 0) AS n, s.created_on,
    to_char(`+searchMarket+`, 'YYYY-MM-DD"T"HH24:MI:SS') AS seen
  FROM search_logs s WHERE length(trim(s.query)) >= 2 AND `+searchMarket+`::date BETWEEN $2::date AND $3::date AND `+where+`)
SELECT q, count(*)::int, (array_agg(n ORDER BY created_on DESC))[1], max(seen)
FROM s GROUP BY q ORDER BY count(*) DESC, max(created_on) DESC LIMIT `+fmt.Sprint(limit), args...)
		if err != nil {
			return nil, fmt.Errorf("report search list: %w", err)
		}
		defer rows.Close()
		out := []ReportSearchRow{}
		for rows.Next() {
			var x ReportSearchRow
			if err := rows.Scan(&x.Query, &x.Count, &x.Results, &x.LastSeen); err != nil {
				return nil, fmt.Errorf("report search list: %w", err)
			}
			out = append(out, x)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("report search list: %w", err)
		}
		return out, nil
	}
	var err error
	if c.TopSearches, err = read("true", 6); err != nil {
		return err
	}
	c.Unfound, err = read("coalesce(s.result_count, 0) = 0", 20)
	return err
}
