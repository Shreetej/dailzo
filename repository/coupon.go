package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"dailzo/models"

	"github.com/jackc/pgx/v5"
)

// Coupons are priced here, on the server, from discount_campaigns.
//
// The quote and checkout endpoints used to accept a client-sent `discount`
// amount and subtract it from the bill as-is: any client could claim any
// discount, with or without a coupon. They now take a coupon CODE and this
// file decides whether it applies to the cart and what it is worth.

// ErrCouponNotApplicable is returned by Checkout when the customer asked for a
// coupon that does not apply to this cart (unknown, not live, another
// vendor's, or below its minimum order). Failing the order is safer than
// silently charging more than the bill the customer approved.
var ErrCouponNotApplicable = errors.New("coupon not applicable")

// Why a requested coupon was not applied, reported on the quote so the app
// can drop it and tell the customer.
const (
	CouponRejectedInvalid  = "invalid"   // unknown, inactive, expired, or not for these vendors
	CouponRejectedMinOrder = "min_order" // live, but the cart is below its minimum
)

// AppliedCoupon is the outcome of pricing a coupon against a cart.
type AppliedCoupon struct {
	Code     string
	Amount   float64
	Rejected string // empty when applied
}

// couponQuerier is satisfied by both *pgxpool.Pool and pgx.Tx.
type couponQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// couponAmount is what campaign d takes off a cart worth subtotal, and false
// when the cart is below the campaign's minimum order. It never exceeds the
// subtotal.
func couponAmount(d models.DiscountCampaign, subtotal float64) (float64, bool) {
	if subtotal <= 0 || subtotal < float64(d.MinOrderValue) {
		return 0, false
	}
	var amount float64
	if d.Type == "flatOff" && d.FlatAmount != nil {
		amount = float64(*d.FlatAmount)
	} else {
		if d.Percent == nil {
			return 0, false
		}
		amount = subtotal * float64(*d.Percent) / 100
		if d.CappingAmount != nil && *d.CappingAmount > 0 && amount > float64(*d.CappingAmount) {
			amount = float64(*d.CappingAmount)
		}
	}
	if amount < 0 {
		amount = 0
	}
	if amount > subtotal {
		amount = subtotal
	}
	return round2(amount), true
}

// bestCoupon picks the campaign giving the largest discount on subtotal. A
// code can exist once per vendor (the seed gives every restaurant SAVE15), so
// several live campaigns may match the same code.
func bestCoupon(code string, campaigns []models.DiscountCampaign, subtotal float64) AppliedCoupon {
	if len(campaigns) == 0 {
		return AppliedCoupon{Code: code, Rejected: CouponRejectedInvalid}
	}
	best := AppliedCoupon{Code: code, Rejected: CouponRejectedMinOrder}
	for _, d := range campaigns {
		if amount, ok := couponAmount(d, subtotal); ok && (best.Rejected != "" || amount > best.Amount) {
			best = AppliedCoupon{Code: d.Code, Amount: amount}
		}
	}
	return best
}

// resolveCoupon prices coupon code against a cart worth subtotal whose
// products belong to vendorIDs (restaurant and outlet ids). A campaign
// applies when it is active, inside its date window, and either platform-wide
// (no restaurant_id) or owned by one of the cart's vendors.
//
// An empty code is "no coupon": zero discount, nothing rejected.
func resolveCoupon(
	ctx context.Context,
	q couponQuerier,
	code string,
	vendorIDs []string,
	subtotal float64,
	now time.Time,
) (AppliedCoupon, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return AppliedCoupon{}, nil
	}

	ids := make([]string, 0, len(vendorIDs))
	for _, id := range vendorIDs {
		// Some id columns are bpchar; compare trimmed on both sides.
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	// Dates are stored as YYYY-MM-DD strings, so they compare lexically. They
	// are the market's dates: in UTC a coupon ran 3 hours past its last day
	// in Riyadh and started 3 hours late.
	today := now.In(models.MarketLocation()).Format("2006-01-02")

	rows, err := q.Query(ctx, `
		SELECT id, restaurant_id, code, type, segment, percent, flat_amount,
		       min_order_value, capping_amount, start_date, end_date, status, active_times
		FROM discount_campaigns
		WHERE upper(code) = upper($1)
		  AND status = 'active'
		  AND start_date <= $2
		  AND (end_date IS NULL OR end_date = '' OR end_date >= $2)
		  AND (restaurant_id IS NULL OR btrim(restaurant_id) = ''
		       OR btrim(restaurant_id) = ANY($3))`,
		code, today, ids)
	if err != nil {
		return AppliedCoupon{}, fmt.Errorf("failed to look up coupon: %w", err)
	}
	defer rows.Close()

	var campaigns []models.DiscountCampaign
	for rows.Next() {
		var d models.DiscountCampaign
		var times []byte
		if err := rows.Scan(
			&d.ID, &d.RestaurantID, &d.Code, &d.Type, &d.Segment, &d.Percent,
			&d.FlatAmount, &d.MinOrderValue, &d.CappingAmount, &d.StartDate,
			&d.EndDate, &d.Status, &times,
		); err != nil {
			return AppliedCoupon{}, fmt.Errorf("failed to read coupon: %w", err)
		}
		// A discount that runs only at some hours applies only inside them.
		// Outside, it is "invalid" like an expired code: the customer app
		// knows that reason, and the public list hides it then anyway.
		if d.ActiveTimes, err = models.ParseDishTimes(times); err != nil {
			return AppliedCoupon{}, fmt.Errorf("failed to read coupon %s: %w", d.ID, err)
		}
		if d.ActiveTimes != nil && !d.ActiveTimes.AvailableAt(now, models.MarketLocation()) {
			continue
		}
		campaigns = append(campaigns, d)
	}
	if err := rows.Err(); err != nil {
		return AppliedCoupon{}, fmt.Errorf("failed to read coupons: %w", err)
	}

	return bestCoupon(code, campaigns, subtotal), nil
}

// vendorIDsForProducts returns the restaurant and outlet ids that own
// productIDs, so a vendor's own coupon only applies to that vendor's products.
func vendorIDsForProducts(ctx context.Context, q couponQuerier, productIDs []string) ([]string, error) {
	if len(productIDs) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		SELECT DISTINCT btrim(v) FROM food_products fp,
		       LATERAL unnest(ARRAY[fp.restaurant_id::text, fp.outlet_id::text]) AS v
		WHERE fp.id = ANY($1) AND v IS NOT NULL AND btrim(v) <> ''`, productIDs)
	if err != nil {
		return nil, fmt.Errorf("failed to look up cart vendors: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("failed to read cart vendor: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// applyCoupon prices couponCode against the products in a cart and returns the
// discount to bill plus the quote fields describing it.
func (r *StorefrontRepository) applyCoupon(
	ctx context.Context, couponCode string, productIDs []string, subtotal float64,
) (AppliedCoupon, error) {
	if strings.TrimSpace(couponCode) == "" {
		return AppliedCoupon{}, nil
	}
	vendors, err := vendorIDsForProducts(ctx, r.db, productIDs)
	if err != nil {
		return AppliedCoupon{}, err
	}
	return resolveCoupon(ctx, r.db, couponCode, vendors, subtotal, time.Now())
}

// withCoupon records the coupon outcome on a quote.
func withCoupon(q CartQuote, c AppliedCoupon) CartQuote {
	if c.Rejected != "" {
		q.CouponRejected = c.Rejected
		return q
	}
	if c.Code != "" {
		q.CouponCode = c.Code
	}
	return q
}
