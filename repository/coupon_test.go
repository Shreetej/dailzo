package repository

import (
	"testing"

	"dailzo/models"
)

func ptr(v int) *int { return &v }

func TestCouponAmount(t *testing.T) {
	flat := models.DiscountCampaign{Type: "flatOff", FlatAmount: ptr(20), MinOrderValue: 100}
	pct := models.DiscountCampaign{Type: "percentage", Percent: ptr(15), CappingAmount: ptr(40), MinOrderValue: 50}

	tests := []struct {
		name     string
		d        models.DiscountCampaign
		subtotal float64
		want     float64
		ok       bool
	}{
		{"flat below minimum", flat, 99.99, 0, false},
		{"flat at minimum", flat, 100, 20, true},
		{"percent", pct, 100, 15, true},
		{"percent capped", pct, 1000, 40, true},
		{"empty cart", pct, 0, 0, false},
		{"never above subtotal", models.DiscountCampaign{Type: "flatOff", FlatAmount: ptr(500)}, 120, 120, true},
		{"percent with no percent", models.DiscountCampaign{Type: "percentage"}, 100, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := couponAmount(tt.d, tt.subtotal)
			if got != tt.want || ok != tt.ok {
				t.Fatalf("couponAmount = (%v, %v), want (%v, %v)", got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestBestCoupon(t *testing.T) {
	small := models.DiscountCampaign{Code: "SAVE", Type: "flatOff", FlatAmount: ptr(5)}
	big := models.DiscountCampaign{Code: "SAVE", Type: "flatOff", FlatAmount: ptr(10), MinOrderValue: 200}

	if got := bestCoupon("SAVE", nil, 100); got.Rejected != CouponRejectedInvalid {
		t.Fatalf("no campaigns: got %+v, want invalid", got)
	}
	if got := bestCoupon("SAVE", []models.DiscountCampaign{big}, 100); got.Rejected != CouponRejectedMinOrder {
		t.Fatalf("below minimum: got %+v, want min_order", got)
	}
	if got := bestCoupon("save", []models.DiscountCampaign{small, big}, 100); got.Amount != 5 || got.Rejected != "" {
		t.Fatalf("only small qualifies: got %+v", got)
	}
	if got := bestCoupon("SAVE", []models.DiscountCampaign{small, big}, 300); got.Amount != 10 {
		t.Fatalf("larger discount wins: got %+v", got)
	}
}
