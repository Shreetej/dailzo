package models

import (
	"encoding/json"
	"time"
)

// DiscountCampaign is a vendor-created discount from the Partner app.
// JSON field names match the Partner app's DiscountCampaign model.
type DiscountCampaign struct {
	ID            string  `json:"id"`
	RestaurantID  *string `json:"restaurant_id,omitempty"`
	Code          string  `json:"code"`
	Type          string  `json:"type"`    // percentage | flatOff | eliteExclusive
	Segment       string  `json:"segment"` // all | newCustomers | returningCustomers | dormantCustomers
	Percent       *int    `json:"percent"`
	FlatAmount    *int    `json:"flat_amount"`
	MinOrderValue int     `json:"min_order_value"`
	CappingAmount *int    `json:"capping_amount"`
	StartDate     string  `json:"start_date"`
	EndDate       *string `json:"end_date"`
	Status        string  `json:"status"` // active | upcoming | inactive
	// ActiveTimes limits the discount to some days and hours ("Sun–Thu,
	// 3 to 6 PM"), in the market's time. Nil: whenever the store is open.
	ActiveTimes *DishTimes `json:"active_times,omitempty"`
	// Read-only: whether it can be used right now, and when it next can.
	DishAvailability
	// Read-only: orders placed with this code and the discount they got.
	Uses  int     `json:"uses"`
	Given float64 `json:"given"`
}

// AdCampaign is a vendor ad campaign (quick pack or custom listing ad).
type AdCampaign struct {
	ID              string   `json:"id"`
	RestaurantID    *string  `json:"restaurant_id,omitempty"`
	Kind            string   `json:"kind"` // quickPack | custom
	Name            string   `json:"name"`
	Status          string   `json:"status"`
	Cpc             float64  `json:"cpc"`
	TargetCustomers string   `json:"target_customers"`
	Timeslot        string   `json:"timeslot"`
	OutletIDs       []string `json:"outlet_ids"`
	StartDate       string   `json:"start_date"`
	DurationDays    int      `json:"duration_days"`
	// EndDate is read-only: the last day it runs, from the start date and
	// the number of days ("" when the start date can't be read).
	EndDate    string `json:"end_date"`
	BudgetLine string `json:"budget_line"`
	Clicks     int    `json:"clicks"`
	// Spend is the whole-riyal spend older apps read; SpendAmount is exact.
	Spend       int     `json:"spend"`
	SpendAmount float64 `json:"spend_amount"`
	// MaxClicks is the taps bought: the ad ends once they are used. nil when
	// unknown (shown until its last day).
	MaxClicks *int `json:"max_clicks,omitempty"`
	// Slots are the times of day it shows (AdSlots); empty = all day.
	Slots []string `json:"slots"`
	// Read-only, for the customer app: the store the ad is for.
	StoreKind  string `json:"store_kind,omitempty"` // restaurant | grocery
	StoreName  string `json:"store_name,omitempty"`
	StoreImage string `json:"store_image,omitempty"`
}

// AdSlots are the times of day an ad can show, in the market's time zone:
// [from, to) hours. "At meal times" is lunch and dinner.
var AdSlots = map[string][2]int{
	"breakfast": {6, 11},
	"lunch":     {12, 15},
	"snacks":    {15, 19},
	"dinner":    {19, 23},
}

// AdShowsAt reports whether an ad with these slots shows at hour h (0–23).
func AdShowsAt(slots []string, h int) bool {
	if len(slots) == 0 {
		return true
	}
	for _, s := range slots {
		if w, ok := AdSlots[s]; ok && h >= w[0] && h < w[1] {
			return true
		}
	}
	return false
}

// AdPack is a predefined quick-setup campaign pack.
type AdPack struct {
	ID           string  `json:"id"`
	Tier         string  `json:"tier"` // recommended | standard | turbo
	Description  string  `json:"description"`
	Clicks       int     `json:"clicks"`
	Price        int     `json:"price"`
	Cpc          float64 `json:"cpc"`
	DurationDays int     `json:"duration_days"`
}

// VendorOutlet is an outlet created from the Partner app registration flow.
// Nested structures are stored as JSONB.
type VendorOutlet struct {
	ID              string          `json:"id"`
	RestaurantID    string          `json:"restaurant_id"`
	OutletType      string          `json:"outlet_type"`
	Menu            string          `json:"menu"`
	Cuisines        []string        `json:"cuisines"`
	CostForTwo      int             `json:"cost_for_two"`
	AvgDeliveryTime string          `json:"avg_delivery_time"`
	Address         json.RawMessage `json:"address"`
	PackagingCharge json.RawMessage `json:"packaging_charge"`
	OperatingHours  json.RawMessage `json:"operating_hours"`
	IsActive        bool            `json:"is_active"`
	CreatedOn       time.Time       `json:"created_on,omitempty"`
}
