package repository

import (
	"context"
	"testing"
)

// A partner's discount and ad lists hold only their own restaurant's
// campaigns, and only the owner can stop an ad.
func TestMarketingScopedToPartner(t *testing.T) {
	pool := testDB(t)
	repo := NewMarketingRepository(pool)
	ctx := context.Background()

	owner, other := GetIdToRecord("PFTUSR"), GetIdToRecord("PFTUSR")
	mine, theirs := GetIdToRecord("PFTRST"), GetIdToRecord("PFTRST")
	for _, u := range []string{owner, other} {
		if _, err := pool.Exec(ctx, `INSERT INTO users (id, username) VALUES ($1, $1)`, u); err != nil {
			t.Fatalf("seed user: %v", err)
		}
	}
	for r, u := range map[string]string{mine: owner, theirs: other} {
		if _, err := pool.Exec(ctx, `INSERT INTO restaurants (id, name, address, created_by, is_active) VALUES ($1, 'Test kitchen', 'Test street', $2, true)`, r, u); err != nil {
			t.Fatalf("seed restaurant: %v", err)
		}
	}
	myDisc, theirDisc := GetIdToRecord("PFTDSC"), GetIdToRecord("PFTDSC")
	for d, r := range map[string]string{myDisc: mine, theirDisc: theirs} {
		if _, err := pool.Exec(ctx, `INSERT INTO discount_campaigns (id, restaurant_id, code, type, segment, start_date) VALUES ($1, $2, 'TEST', 'percentage', 'all', '2026-12-01')`, d, r); err != nil {
			t.Fatalf("seed discount: %v", err)
		}
	}
	theirAd := GetIdToRecord("PFTAD")
	if _, err := pool.Exec(ctx, `INSERT INTO ad_campaigns (id, restaurant_id, kind, name, start_date) VALUES ($1, $2, 'listing', 'Test ad', '2026-12-01')`, theirAd, theirs); err != nil {
		t.Fatalf("seed ad: %v", err)
	}
	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM ad_campaigns WHERE id = $1`, theirAd)
		_, _ = pool.Exec(bg, `DELETE FROM discount_campaigns WHERE id = ANY($1)`, []string{myDisc, theirDisc})
		_, _ = pool.Exec(bg, `DELETE FROM restaurants WHERE id = ANY($1)`, []string{mine, theirs})
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id = ANY($1)`, []string{owner, other})
	})

	discounts, err := repo.GetDiscounts(ctx, owner)
	if err != nil {
		t.Fatalf("my discounts: %v", err)
	}
	if len(discounts) != 1 || discounts[0].ID != myDisc {
		t.Fatalf("my discounts = %d rows, want only %s", len(discounts), myDisc)
	}
	all, err := repo.GetDiscounts(ctx, "")
	if err != nil || len(all) < 2 {
		t.Fatalf("all discounts: %d %v, want both", len(all), err)
	}

	if rid, err := repo.OwnedRestaurantID(ctx, owner); err != nil || rid != mine {
		t.Fatalf("owned restaurant = %q %v, want %s", rid, err, mine)
	}
	if found, owned, err := repo.AdCampaignOwnedBy(ctx, theirAd, owner); err != nil || !found || owned {
		t.Fatalf("their ad for me: found=%v owned=%v %v, want found and not owned", found, owned, err)
	}
	if found, owned, _ := repo.AdCampaignOwnedBy(ctx, theirAd, other); !found || !owned {
		t.Fatal("their ad should be theirs")
	}
	if ads, err := repo.GetAdCampaigns(ctx, owner); err != nil || len(ads) != 0 {
		t.Fatalf("my ads = %d %v, want none", len(ads), err)
	}
}
