package server

import (
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
)

// These screens belong to one kind of partner. Another account type used to
// get a 500 (its user has no grocery store / delivery profile); it must get
// a 403 before any database work.
func TestPartnerOnlyScreensRefuseOtherAccounts(t *testing.T) {
	s := &Server{} // no repositories: a refused call never reaches them
	routes := map[string]struct {
		owner string
		h     fiber.Handler
	}{
		"/grocery/kpis":           {"grocery", s.GetGroceryKpis},
		"/grocery/expiry-alerts":  {"grocery", s.GetGroceryExpiryAlerts},
		"/grocery/stock-alerts":   {"grocery", s.GetGroceryStockAlerts},
		"/grocery/payout-summary": {"grocery", s.GetGroceryPayoutSummary},
		"/delivery/active-task":   {"delivery_partner", s.GetDeliveryActiveTask},
	}
	for path, r := range routes {
		h := r.h
		for _, role := range []string{"restaurant", "customer", "grocery", "delivery_partner", "delivery_vendor", "admin", ""} {
			if role == r.owner {
				continue
			}
			app := fiber.New()
			app.Get(path, func(c *fiber.Ctx) error {
				c.Locals("user_id", "U1")
				if role != "" {
					c.Locals("user_type", role)
				}
				return c.Next()
			}, h)
			resp, err := app.Test(httptest.NewRequest("GET", path, nil))
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != fiber.StatusForbidden {
				t.Errorf("%s as %q = %d, want 403", path, role, resp.StatusCode)
			}
		}
	}
}
