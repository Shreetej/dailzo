package assist

import (
	"reflect"
	"testing"
)

var myOrders = []OrderRef{
	{ID: "ORDR179606909569956400018", Names: []string{"The Biryani House", "Hyderabadi Biryani"}},
	{ID: "ORDR179606909569956400019", Names: []string{"Burger Point", "BBQ Burger"}},
	{ID: "ORDR179606909569956400020", Names: []string{"Burger Point", "Veg Burger", "Coca-Cola Soft Drink - Refreshing ,300 ml"}},
	{ID: "ORDR179606909569956400021", Names: []string{"Trdin Mart", "Arborio Rice"}},
}

func TestMatchOrders(t *testing.T) {
	for text, want := range map[string][]string{
		"my biryani was cold":                  {"ORDR179606909569956400018"},
		"the hyderabadi biriyani never came":   {"ORDR179606909569956400018"}, // typo
		"refund for the bbq burger":            {"ORDR179606909569956400019"},
		"problem with my burger point order":   {"ORDR179606909569956400019", "ORDR179606909569956400020"},
		"order #400021 is missing an item":     {"ORDR179606909569956400021"},
		"the arborio rice was the wrong brand": {"ORDR179606909569956400021"},
		"I want a refund":                      {},
		"where is my soft drink":               {}, // too common to point at one order
	} {
		if got := MatchOrders(text, myOrders); !reflect.DeepEqual(got, want) {
			t.Errorf("MatchOrders(%q) = %v, want %v", text, got, want)
		}
	}
}
