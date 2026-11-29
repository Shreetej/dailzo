package controllers

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
)

// owners: product id -> owning user id.
type fakeOwners map[string]string

func (f fakeOwners) ProductOwnedBy(_ context.Context, productID, userID string) (bool, bool, error) {
	owner, ok := f[productID]
	return ok, ok && owner == userID, nil
}

func TestSellerMayChange(t *testing.T) {
	owners := fakeOwners{"P1": "SELLER"}
	cases := []struct {
		user, userType, product string
		want                    int
	}{
		{"SELLER", "restaurant", "P1", 200},
		{"ADMIN", "admin", "P1", 200},
		{"CUST", "customer", "P1", 403},
		{"OTHER", "restaurant", "P1", 403},
		{"SELLER", "restaurant", "NOPE", 404},
	}
	for _, c := range cases {
		app := fiber.New()
		app.Get("/", func(ctx *fiber.Ctx) error {
			ctx.Locals("user_id", c.user)
			ctx.Locals("user_type", c.userType)
			if !sellerMayChange(ctx, owners, c.product) {
				return nil
			}
			return ctx.SendString("changed")
		})
		resp, err := app.Test(httptest.NewRequest("GET", "/", nil))
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != c.want {
			t.Errorf("%s (%s) on %s = %d, want %d", c.user, c.userType, c.product, resp.StatusCode, c.want)
		}
	}
}
