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

// AdminDay is one day of platform sales on admin's Home.
type AdminDay struct {
	Date   string  `json:"date"`
	Sales  float64 `json:"sales"`
	Orders int     `json:"orders"`
}

// AdminToday is admin's Home: what needs attention now and how Trdin is doing.
type AdminToday struct {
	LiveOrders            int        `json:"live_orders"`
	RidersOnline          int        `json:"riders_online"`
	Riders                int        `json:"riders"`
	SalesToday            float64    `json:"sales_today"`
	NeverAccepted         int        `json:"never_accepted"`
	NeverAcceptedOldest   *time.Time `json:"never_accepted_oldest,omitempty"`
	NeverAcceptedPartners int        `json:"never_accepted_partners"`
	Applications          int        `json:"applications"`
	ApplicationName       string     `json:"application_name"`
	ApplicationDays       int        `json:"application_days"`
	ChatsWaiting          int        `json:"chats_waiting"`
	ChatsWithBot          int        `json:"chats_with_bot"`
	ChatsResolved         int        `json:"chats_resolved"`
	OpenComplaints        int        `json:"open_complaints"`
	SentToAdmin           int        `json:"sent_to_admin"`
	RefundsWeek           float64    `json:"refunds_week"`
	Week                  []AdminDay `json:"week"`
	WeekSales             float64    `json:"week_sales"`
	WeekOrders            int        `json:"week_orders"`
	Restaurants           int        `json:"restaurants"`
	Groceries             int        `json:"groceries"`
	Fleets                int        `json:"fleets"`
	Customers             int        `json:"customers"`
}

// liveStatuses are orders still on their way to the customer.
const liveStatuses = `('pending','accepted','preparing','ready','picked_up','out_for_delivery','on_the_way')`

// AdminHomeRepository serves admin's Home and partner page.
type AdminHomeRepository struct {
	db *pgxpool.Pool
}

func NewAdminHomeRepository(db *pgxpool.Pool) *AdminHomeRepository {
	return &AdminHomeRepository{db: db}
}

// Today gathers admin's Home. Days are market days, the same as Reports.
func (r *AdminHomeRepository) Today(ctx context.Context) (AdminToday, error) {
	var t AdminToday
	tz := models.MarketLocation().String()
	err := r.db.QueryRow(ctx, `SELECT
  (SELECT count(*) FROM orders WHERE lower(status) IN `+liveStatuses+`)::int,
  (SELECT count(*) FROM delivery_profiles WHERE is_online AND is_active)::int,
  (SELECT count(*) FROM delivery_profiles)::int,
  (SELECT coalesce(sum(o.total_amount),0)::float8 FROM orders o
     WHERE `+rpMarket+`::date = (now() AT TIME ZONE $1)::date AND lower(o.status) NOT IN ('cancelled','rejected')),
  (SELECT count(*) FROM orders WHERE lower(status) = 'pending' AND accepted_at IS NULL)::int,
  (SELECT min(created_on) FROM orders WHERE lower(status) = 'pending' AND accepted_at IS NULL),
  (SELECT count(DISTINCT restaurant_id) FROM orders WHERE lower(status) = 'pending' AND accepted_at IS NULL)::int,
  (SELECT count(*) FROM approvals a WHERE a.status = 'pending' AND `+approvalLive+`)::int,
  (SELECT count(*) FROM support_conversations WHERE status = 'waiting_agent')::int,
  (SELECT count(*) FROM support_conversations WHERE status = 'bot' AND EXISTS (SELECT 1 FROM support_messages m WHERE m.conversation_id = support_conversations.id))::int,
  (SELECT count(*) FROM support_conversations WHERE status = 'resolved')::int,
  (SELECT count(*) FROM complaints WHERE status NOT IN ('resolved','closed'))::int,
  (SELECT count(*) FROM complaints WHERE status = 'escalated' AND needs_admin)::int
   + (SELECT count(*) FROM support_conversations WHERE needs_admin AND status <> 'resolved')::int,
  (SELECT coalesce(sum(refund_amount),0)::float8 FROM complaints WHERE resolved_on >= date_trunc('week', localtimestamp)),
  (SELECT count(*) FROM restaurants)::int,
  (SELECT count(*) FROM grocery_profiles)::int,
  (SELECT count(*) FROM delivery_vendor_profiles)::int,
  (SELECT count(*) FROM users WHERE user_type = 'customer')::int`, tz).Scan(
		&t.LiveOrders, &t.RidersOnline, &t.Riders, &t.SalesToday, &t.NeverAccepted, &t.NeverAcceptedOldest, &t.NeverAcceptedPartners,
		&t.Applications, &t.ChatsWaiting, &t.ChatsWithBot, &t.ChatsResolved, &t.OpenComplaints, &t.SentToAdmin, &t.RefundsWeek,
		&t.Restaurants, &t.Groceries, &t.Fleets, &t.Customers)
	if err != nil {
		return t, fmt.Errorf("admin today: %w", err)
	}

	// The oldest waiting application, by the name the applicant gave.
	var submitted time.Time
	err = r.db.QueryRow(ctx, `SELECT coalesce(
    (SELECT company_name FROM delivery_vendor_profiles WHERE id = a.entity_id),
    (SELECT name FROM restaurants WHERE id = a.entity_id),
    (SELECT store_name FROM grocery_profiles WHERE id = a.entity_id),
    (SELECT name FROM delivery_profiles WHERE id = a.entity_id), ''), a.submitted_at
  FROM approvals a WHERE a.status = 'pending' AND `+approvalLive+` ORDER BY a.submitted_at LIMIT 1`).Scan(&t.ApplicationName, &submitted)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return t, fmt.Errorf("admin today: %w", err)
	}
	if err == nil {
		if err := r.db.QueryRow(ctx, `SELECT (current_date - $1::date)`, submitted).Scan(&t.ApplicationDays); err != nil {
			return t, fmt.Errorf("admin today: application days: %w", err)
		}
	}

	rows, err := r.db.Query(ctx, `
WITH today AS (SELECT (now() AT TIME ZONE $1)::date AS t)
SELECT g.d::date::text, coalesce(sum(o.total_amount),0)::float8, count(o.id)::int
FROM today, generate_series(today.t - 6, today.t, interval '1 day') g(d)
LEFT JOIN orders o ON `+rpMarket+`::date = g.d::date AND lower(o.status) NOT IN ('cancelled','rejected')
GROUP BY g.d ORDER BY g.d`, tz)
	if err != nil {
		return t, fmt.Errorf("admin week: %w", err)
	}
	defer rows.Close()
	t.Week = []AdminDay{}
	for rows.Next() {
		var d AdminDay
		if err := rows.Scan(&d.Date, &d.Sales, &d.Orders); err != nil {
			return t, fmt.Errorf("admin week: %w", err)
		}
		t.Week = append(t.Week, d)
		t.WeekSales += d.Sales
		t.WeekOrders += d.Orders
	}
	return t, rows.Err()
}

// PartnerSummary is admin's page for one restaurant or grocery store.
type PartnerSummary struct {
	ID            string     `json:"id"`
	Type          string     `json:"type"`
	Name          string     `json:"name"`
	City          string     `json:"city"`
	Since         time.Time  `json:"since"`
	Rating        float64    `json:"rating"`
	TotalRatings  int        `json:"total_ratings"`
	IsActive      bool       `json:"is_active"`
	Orders30      int        `json:"orders_30"`
	Sales30       float64    `json:"sales_30"`
	Accepted30    int        `json:"accepted_30"`
	Delivered30   int        `json:"delivered_30"`
	WaitingSince  *time.Time `json:"waiting_since,omitempty"`
	Waiting       int        `json:"waiting"`
	ItemsOnSale   int        `json:"items_on_sale"`
	Items         int        `json:"items"`
	Complaints    int        `json:"complaints"`
	CommissionPct float64    `json:"commission_pct"`
	KYCStatus     string     `json:"kyc_status"`
	HasBank       bool       `json:"has_bank"`
	BankName      string     `json:"bank_name"`
	BankLast4     string     `json:"bank_last4"`
	OwnerName     string     `json:"owner_name"`
	Phone         string     `json:"phone"`
	Email         string     `json:"email"`
	OwnerUserID   string     `json:"owner_user_id"`
}

// Partner reads one restaurant or grocery store for admin.
func (r *AdminHomeRepository) Partner(ctx context.Context, id string) (PartnerSummary, error) {
	p := PartnerSummary{ID: id}
	err := r.db.QueryRow(ctx, `
SELECT 'restaurant', name, coalesce(created_by,''), created_on, coalesce(rating,0)::float8, coalesce(total_ratings,0),
       coalesce(is_active,true), coalesce(commission_rate,0)::float8, coalesce(kyc_status,'')
FROM restaurants WHERE id = $1
UNION ALL
SELECT 'grocery', store_name, coalesce(user_id,''), created_on, coalesce(rating,0)::float8, 0,
       coalesce(is_active,true), coalesce(commission_rate,0)::float8, coalesce(kyc_status,'')
FROM grocery_profiles WHERE id = $1 LIMIT 1`, id).Scan(&p.Type, &p.Name, &p.OwnerUserID, &p.Since, &p.Rating, &p.TotalRatings,
		&p.IsActive, &p.CommissionPct, &p.KYCStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrBusinessNotFound
	}
	if err != nil {
		return p, fmt.Errorf("admin partner: %w", err)
	}
	kind := "food"
	if p.Type == "grocery" {
		kind = "grocery"
	}
	err = r.db.QueryRow(ctx, `SELECT
  count(*) FILTER (WHERE lower(o.status) NOT IN ('cancelled','rejected'))::int,
  coalesce(sum(o.total_amount) FILTER (WHERE lower(o.status) NOT IN ('cancelled','rejected')),0)::float8,
  count(*) FILTER (WHERE o.accepted_at IS NOT NULL OR lower(o.status) IN ('preparing','ready','picked_up','delivered'))::int,
  count(*) FILTER (WHERE lower(o.status) = 'delivered')::int,
  count(*) FILTER (WHERE lower(o.status) = 'pending' AND o.accepted_at IS NULL)::int,
  min(o.created_on) FILTER (WHERE lower(o.status) = 'pending' AND o.accepted_at IS NULL),
  (SELECT count(*) FROM food_products fp WHERE (fp.restaurant_id = $1 OR fp.outlet_id = $1) AND fp.kind = $2 AND fp.is_active)::int,
  (SELECT count(*) FROM food_products fp WHERE (fp.restaurant_id = $1 OR fp.outlet_id = $1) AND fp.kind = $2)::int,
  (SELECT count(*) FROM complaints c JOIN orders co ON co.id = c.order_id WHERE co.restaurant_id = $1)::int
FROM orders o WHERE o.restaurant_id = $1 AND o.created_on >= localtimestamp - interval '30 days'`, id, kind).Scan(
		&p.Orders30, &p.Sales30, &p.Accepted30, &p.Delivered30, &p.Waiting, &p.WaitingSince, &p.ItemsOnSale, &p.Items, &p.Complaints)
	if err != nil {
		return p, fmt.Errorf("admin partner: %w", err)
	}
	// Owner, contact and bank come from the same place the partner's own
	// Business profile reads them.
	if p.Type == "restaurant" && p.OwnerUserID != "" {
		if b, err := NewRegistrationRepository(r.db).MyBusiness(ctx, p.OwnerUserID); err == nil {
			p.City, p.HasBank, p.BankName, p.BankLast4 = b.City, b.HasBank, b.BankName, b.BankLast4
			p.OwnerName, p.Phone, p.Email = b.OwnerName, b.Phone, b.Email
		}
	} else {
		var bank []byte
		_ = r.db.QueryRow(ctx, `SELECT coalesce(city,''), coalesce(owner_name,''), coalesce(phone,''), coalesce(email,''),
  coalesce(bank_details,'{}'::jsonb) FROM grocery_profiles WHERE id = $1`, id).Scan(&p.City, &p.OwnerName, &p.Phone, &p.Email, &bank)
		p.HasBank, p.BankName, p.BankLast4 = bankFrom(bank)
	}
	return p, nil
}

// bankFrom reads bank_details: whether there's an account, its bank and the
// last 4 digits.
func bankFrom(raw []byte) (bool, string, string) {
	var bd map[string]any
	if json.Unmarshal(raw, &bd) != nil {
		return false, "", ""
	}
	acct, _ := bd["account_number"].(string)
	if acct == "" {
		acct, _ = bd["bank_account_number"].(string)
	}
	acct = strings.TrimSpace(acct)
	if acct == "" {
		return false, "", ""
	}
	name, _ := bd["bank_name"].(string)
	last4 := acct
	if len(acct) > 4 {
		last4 = acct[len(acct)-4:]
	}
	return true, strings.TrimSpace(name), last4
}
