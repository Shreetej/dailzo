package repository

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

// Two active categories whose names differ only by case, punctuation or a
// plural "s" (Burger / Burgers) show up as the same tile twice in the app,
// each holding part of the dishes.
func TestGetCategories_NoNearDuplicateNames(t *testing.T) {
	pool := testDB(t)
	repo := NewStorefrontRepository(pool)
	nonAlnum := regexp.MustCompile(`[^a-z0-9]`)
	norm := func(s string) string {
		s = nonAlnum.ReplaceAllString(strings.ToLower(s), "")
		return strings.TrimSuffix(s, "s")
	}
	for _, kind := range []string{"food", "grocery"} {
		cats, err := repo.GetCategories(context.Background(), kind)
		if err != nil {
			t.Fatalf("GetCategories(%s): %v", kind, err)
		}
		seen := map[string]string{}
		for _, c := range cats {
			// Sub-categories may repeat a name under different parents.
			if c["parent_id"] != nil && c["parent_id"] != "" {
				continue
			}
			name, _ := c["name"].(string)
			if prev, ok := seen[norm(name)]; ok {
				t.Errorf("%s categories %q and %q are the same category", kind, prev, name)
			}
			seen[norm(name)] = name
		}
	}
}
