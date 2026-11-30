package repository

import "testing"

// A new order waits for the restaurant: the customer sees "placed" until the
// vendor confirms it (status "preparing"). Orders used to start as
// "preparing", so customers saw their food being made before the restaurant
// had even seen the order.
func TestOrderDeliveryStatus(t *testing.T) {
	if initialDeliveryStatus != "placed" {
		t.Fatalf("new orders start as %q, want placed", initialDeliveryStatus)
	}
	cases := map[string]string{
		"preparing":        "preparing", // vendor confirmed
		"confirmed":        "preparing",
		"accepted":         "preparing",
		"ready":            "ready",
		"picked_up":        "out_for_delivery",
		"in_transit":       "out_for_delivery",
		"out_for_delivery": "out_for_delivery",
		"delivered":        "delivered",
		"cancelled":        "cancelled", // vendor rejected / out of stock
		"rejected":         "cancelled",
		"pending":          "", // no change
		"something_else":   "",
	}
	for status, want := range cases {
		if got := deliveryStatusFor(status); got != want {
			t.Errorf("deliveryStatusFor(%q) = %q, want %q", status, got, want)
		}
	}
}
