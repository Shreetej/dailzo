package repository

import "testing"

// A partner sees only their own lines of a mixed order, plus how many lines
// belonged to other stores.
func TestRestrictItemsToScopeCountsOtherStores(t *testing.T) {
	scope := VendorScope{BusinessIDs: []string{"RST_mine"}}
	order := map[string]any{"items": []any{
		map[string]any{"name": "Burger", "restaurant_id": "RST_mine"},
		map[string]any{"name": "Atta", "outlet_id": "GROC_other"},
		map[string]any{"name": "Rice", "outlet_id": "GROC_other"},
	}}
	restrictItemsToScope(order, scope)

	items := order["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["name"] != "Burger" {
		t.Fatalf("items = %v, want only the burger", items)
	}
	if got := order["other_store_items"]; got != 2 {
		t.Errorf("other_store_items = %v, want 2", got)
	}

	// An order that is all the partner's own has none.
	own := map[string]any{"items": []any{map[string]any{"name": "Burger", "restaurant_id": "RST_mine"}}}
	restrictItemsToScope(own, scope)
	if got := own["other_store_items"]; got != 0 {
		t.Errorf("other_store_items = %v, want 0", got)
	}
}
