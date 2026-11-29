package middleware

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"dailzo/utils"

	"github.com/gofiber/fiber/v2"
)

// A protected handler must never run for a caller without a valid token.
// Before this was fixed, the middleware wrote the 401 but still let the
// request through, so e.g. GET /admin/billing-config returned its data to
// anyone (with status 401).
func protectedApp(ran *bool) *fiber.App {
	app := fiber.New()
	app.Get("/secret", JWTMiddleware(), func(c *fiber.Ctx) error {
		*ran = true
		return c.SendString("SECRET " + c.Locals("user_id").(string))
	})
	app.Get("/optional", OptionalJWTMiddleware(), func(c *fiber.Ctx) error {
		uid, _ := c.Locals("user_id").(string)
		return c.SendString("hello " + uid)
	})
	return app
}

func get(t *testing.T, app *fiber.App, path, token string) (int, string) {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestJWTMiddleware_StopsCallersWithoutValidToken(t *testing.T) {
	for name, token := range map[string]string{
		"no token":      "",
		"garbage token": "not-a-jwt",
		"wrong secret":  "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJVMSJ9.c2lnbmF0dXJl",
	} {
		ran := false
		code, body := get(t, protectedApp(&ran), "/secret", token)
		if ran || strings.Contains(body, "SECRET") {
			t.Errorf("%s: handler ran (body %q)", name, body)
		}
		if code != fiber.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", name, code)
		}
		if !strings.Contains(body, `"UNAUTHORIZED"`) {
			t.Errorf("%s: body %q, want the standard error shape", name, body)
		}
	}
}

func TestJWTMiddleware_LetsValidTokenThrough(t *testing.T) {
	token, err := utils.GenerateJWT("U1", "customer")
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	code, body := get(t, protectedApp(&ran), "/secret", token)
	if !ran || code != 200 || body != "SECRET U1" {
		t.Fatalf("valid token: ran=%v %d %q", ran, code, body)
	}
}

func TestOptionalJWTMiddleware_AnonymousOrSignedIn(t *testing.T) {
	token, _ := utils.GenerateJWT("U1", "customer")
	ran := false
	app := protectedApp(&ran)
	for token, want := range map[string]string{"": "hello ", "junk": "hello ", token: "hello U1"} {
		if code, body := get(t, app, "/optional", token); code != 200 || body != want {
			t.Errorf("optional with %q = %d %q, want 200 %q", token, code, body, want)
		}
	}
}

// main.go's v1Auth calls AuthenticateRequest directly so it can add checks
// before the handler; it must learn that the request was refused.
func TestAuthenticateRequest_ReportsRefusal(t *testing.T) {
	app := fiber.New()
	ran := false
	app.Get("/x", func(c *fiber.Ctx) error {
		if !AuthenticateRequest(c) {
			return nil
		}
		ran = true
		return c.SendString("SECRET")
	})
	if code, body := get(t, app, "/x", ""); ran || code != 401 || strings.Contains(body, "SECRET") {
		t.Fatalf("no token: ran=%v %d %q", ran, code, body)
	}
}
