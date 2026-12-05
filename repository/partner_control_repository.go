package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// PartnerProfile is the top of admin's page for one partner: who they are
// and their numbers. Fields that don't apply to the type stay empty.
type PartnerProfile struct {
	Type   string `json:"type"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	City   string `json:"city"`
	Active bool   `json:"active"`
	Owner  string `json:"owner,omitempty"`
	Phone  string `json:"phone,omitempty"`
	// Rider.
	FleetID   string `json:"fleet_id,omitempty"`
	FleetName string `json:"fleet_name,omitempty"`
	Vehicle   string `json:"vehicle,omitempty"`
	Online    bool   `json:"online"`
	// Fleet: its active riders.
	Riders int `json:"riders"`
	// Rider and fleet: deliveries since Monday, open complaints about
	// their orders, and the rider's rating from customers.
	TripsWeek  int     `json:"trips_week"`
	Complaints int     `json:"complaints"`
	Rating     float64 `json:"rating"`
	Ratings    int     `json:"ratings"`
	// Fleet money: its next payout and whether it set rider rewards.
	Payout    *TripsPayoutSummary `json:"payout,omitempty"`
	RewardsOn bool                `json:"rewards_on"`
}

// PartnerControl is admin's page for one partner: the profile and every
// action Trdin or their fleet took, newest first.
type PartnerControl struct {
	Partner PartnerProfile  `json:"partner"`
	History []PartnerAction `json:"history"`
}

// Control reads admin's page for one partner.
func (r *PartnerActionsRepository) Control(ctx context.Context, typ, id string) (PartnerControl, error) {
	out := PartnerControl{}
	p, err := loadPartner(ctx, r.db, typ, id)
	if err != nil {
		return out, err
	}
	out.Partner = PartnerProfile{Type: typ, ID: id, Name: p.name, Active: p.active}
	pp := &out.Partner
	switch typ {
	case "rider":
		var userID string
		err = r.db.QueryRow(ctx, `SELECT coalesce(dp.user_id, ''), coalesce(dp.city, ''), coalesce(dp.phone, ''),
  coalesce(dp.vehicle_type, ''), coalesce(dp.vendor_id, ''), coalesce(v.company_name, ''), coalesce(dp.is_online, false)
FROM delivery_profiles dp LEFT JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id WHERE dp.id = $1`, id).
			Scan(&userID, &pp.City, &pp.Phone, &pp.Vehicle, &pp.FleetID, &pp.FleetName, &pp.Online)
		if err != nil {
			return out, fmt.Errorf("read rider: %w", err)
		}
		var rating *float64
		err = r.db.QueryRow(ctx, `SELECT
  (SELECT count(*) FROM orders o WHERE o.delivery_person_id = $1 AND lower(o.status) = 'delivered'
     AND coalesce(o.actual_delivery_time, o.last_updated_on) >= date_trunc('week', localtimestamp))::int,
  (SELECT count(*) FROM complaints c JOIN orders o ON o.id = c.order_id
     WHERE o.delivery_person_id = $1 AND c.status IN ('open', 'investigating', 'escalated'))::int,
  (SELECT avg(rating)::float8 FROM ratings WHERE entity_type = 'delivery' AND entity_id = $1),
  (SELECT count(*) FROM ratings WHERE entity_type = 'delivery' AND entity_id = $1)::int`, userID).
			Scan(&pp.TripsWeek, &pp.Complaints, &rating, &pp.Ratings)
		if err != nil {
			return out, fmt.Errorf("rider numbers: %w", err)
		}
		if rating != nil {
			pp.Rating = *rating
		}
	case "fleet":
		var ownerUserID string
		err = r.db.QueryRow(ctx, `SELECT coalesce(user_id, ''), coalesce(city, ''), coalesce(owner_name, ''), coalesce(phone, '')
FROM delivery_vendor_profiles WHERE id = $1`, id).Scan(&ownerUserID, &pp.City, &pp.Owner, &pp.Phone)
		if err != nil {
			return out, fmt.Errorf("read fleet: %w", err)
		}
		err = r.db.QueryRow(ctx, `SELECT
  (SELECT count(*) FROM delivery_profiles WHERE vendor_id = $1 AND coalesce(is_active, false))::int,
  (SELECT count(*) FROM orders o JOIN delivery_profiles dp ON dp.user_id = o.delivery_person_id
     WHERE dp.vendor_id = $1 AND lower(o.status) = 'delivered'
       AND coalesce(o.actual_delivery_time, o.last_updated_on) >= date_trunc('week', localtimestamp))::int,
  (SELECT count(*) FROM complaints c JOIN orders o ON o.id = c.order_id
     JOIN delivery_profiles dp ON dp.user_id = o.delivery_person_id
     WHERE dp.vendor_id = $1 AND c.status IN ('open', 'investigating', 'escalated'))::int,
  coalesce((SELECT enabled FROM fleet_rewards WHERE fleet_id = $1), false)`, id).
			Scan(&pp.Riders, &pp.TripsWeek, &pp.Complaints, &pp.RewardsOn)
		if err != nil {
			return out, fmt.Errorf("fleet numbers: %w", err)
		}
		if ownerUserID != "" {
			pay, err := NewDeliveryVendorRepository(r.db).GetFleetPayoutSummary(ctx, ownerUserID)
			if err != nil {
				return out, err
			}
			pp.Payout = &pay
		}
	case "restaurant", "grocery":
		// Stores' numbers come from GET /admin/partners/:id/summary.
		q := `SELECT coalesce(city, '') FROM grocery_profiles WHERE id = $1`
		if typ == "restaurant" {
			q = `SELECT coalesce((SELECT v.address->>'city' FROM vendor_outlets v WHERE v.restaurant_id = $1
  ORDER BY v.is_active DESC LIMIT 1), '')`
		}
		if err := r.db.QueryRow(ctx, q, id).Scan(&pp.City); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return out, fmt.Errorf("read store city: %w", err)
		}
	}
	if out.History, err = r.History(ctx, typ, id); err != nil {
		return out, err
	}
	return out, nil
}

// PartnerListItem is one row of admin's Partners list. Status: suspended |
// stopped (no new orders) | on_hold (payouts held) | inactive | active.
type PartnerListItem struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	City    string `json:"city"`
	Fleet   string `json:"fleet,omitempty"`
	FleetID string `json:"fleet_id,omitempty"`
	Riders  int    `json:"riders"`
	Status  string `json:"status"`
}

// Partners lists every store, fleet and rider, by name.
func (r *PartnerActionsRepository) Partners(ctx context.Context) ([]PartnerListItem, error) {
	rows, err := r.db.Query(ctx, `WITH p AS (
  SELECT 'restaurant' AS typ, rs.id, coalesce(rs.name, '') AS name,
    coalesce((SELECT v.address->>'city' FROM vendor_outlets v WHERE v.restaurant_id = rs.id ORDER BY v.is_active DESC LIMIT 1), '') AS city,
    '' AS fleet, '' AS fleet_id, 0 AS riders, coalesce(rs.is_active, true) AS active FROM restaurants rs
  UNION ALL
  SELECT 'grocery', g.id, coalesce(g.store_name, ''), coalesce(g.city, ''), '', '', 0, coalesce(g.is_active, true) FROM grocery_profiles g
  UNION ALL
  SELECT 'fleet', v.id, coalesce(v.company_name, ''), coalesce(v.city, ''), '', '',
    (SELECT count(*) FROM delivery_profiles dp WHERE dp.vendor_id = v.id AND coalesce(dp.is_active, false))::int,
    coalesce(v.is_active, true) FROM delivery_vendor_profiles v
  UNION ALL
  SELECT 'rider', dp.id, coalesce(dp.name, ''), coalesce(dp.city, ''), coalesce(v.company_name, ''), coalesce(dp.vendor_id, ''), 0,
    coalesce(dp.is_active, true)
  FROM delivery_profiles dp LEFT JOIN delivery_vendor_profiles v ON v.id = dp.vendor_id)
SELECT p.typ, p.id, p.name, p.city, p.fleet, p.fleet_id, p.riders,
  CASE WHEN EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type = p.typ AND a.partner_id = p.id AND a.action = 'suspend' AND `+liveActionSQL+`) THEN 'suspended'
       WHEN EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type = p.typ AND a.partner_id = p.id AND a.action = 'stop_orders' AND `+liveActionSQL+`) THEN 'stopped'
       WHEN EXISTS (SELECT 1 FROM partner_actions a WHERE a.partner_type = p.typ AND a.partner_id = p.id AND a.action = 'hold_payouts' AND `+liveActionSQL+`) THEN 'on_hold'
       WHEN NOT p.active THEN 'inactive' ELSE 'active' END
FROM p ORDER BY lower(p.name), p.id`)
	if err != nil {
		return nil, fmt.Errorf("partners: %w", err)
	}
	defer rows.Close()
	out := []PartnerListItem{}
	for rows.Next() {
		var p PartnerListItem
		if err := rows.Scan(&p.Type, &p.ID, &p.Name, &p.City, &p.Fleet, &p.FleetID, &p.Riders, &p.Status); err != nil {
			return nil, fmt.Errorf("scan partner: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
