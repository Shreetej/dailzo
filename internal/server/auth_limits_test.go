package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"dailzo/config"
	"dailzo/db"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
	"golang.org/x/crypto/bcrypt"
)

// A real account and an email with no account must get the same answers,
// attempt for attempt, from every sign-in route, so none of them can be
// used to find out which emails have accounts.
func TestSignInLimitsDontRevealAccounts(t *testing.T) {
	if db.DB == nil {
		db.ConnectDatabase(config.LoadConfig())
	}
	if db.DB == nil {
		t.Skip("no reachable database")
	}
	if os.Getenv("JWT_SECRET") == "" {
		t.Setenv("JWT_SECRET", "sign-in-limits-test-secret")
	}
	ctx := context.Background()
	throttle := repository.NewAuthThrottle(db.DB, os.Getenv("JWT_SECRET"))
	s := &Server{
		userRepo: repository.NewUserRepository(db.DB),
		otpRepo:  repository.NewOTPRepository(db.DB),
		throttle: throttle,
	}
	app := fiber.New()
	app.Post("/login", s.PostAuthLogin)
	app.Post("/send-otp", s.PostAuthSendOtp)
	app.Post("/verify-otp", s.PostAuthVerifyOtp)
	app.Post("/forgot", s.PostAuthForgotPassword)
	app.Post("/reset", s.PostAuthResetPassword)

	real := repository.GetIdToRecord("TESTUSR")
	realEmail := strings.ToLower(real) + "@test.local"
	unknownEmail := "nobody-" + strings.ToLower(real) + "@test.local"
	hash, err := bcrypt.GenerateFromPassword([]byte("Right-Password-1"), 12)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DB.Exec(ctx, `INSERT INTO users (id, username, email, password, user_type, created_on, last_updated_on)
		VALUES ($1, $1, $2, $3, 'customer', localtimestamp, localtimestamp)`, real, realEmail, string(hash)); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	var decoy string
	t.Cleanup(func() {
		for _, k := range []struct {
			rule repository.ThrottleRule
			key  string
		}{
			{repository.ThrottleLogin, realEmail}, {repository.ThrottleLogin, unknownEmail},
			{repository.ThrottleSendCode, "email:" + realEmail}, {repository.ThrottleSendCode, "email:" + unknownEmail},
			{repository.ThrottleSendCode, "reset:" + realEmail}, {repository.ThrottleSendCode, "reset:" + unknownEmail},
			{repository.ThrottleCheckCode, "otp:" + real}, {repository.ThrottleCheckCode, "otp:" + decoy},
			{repository.ThrottleCheckCode, "reset:" + realEmail}, {repository.ThrottleCheckCode, "reset:" + unknownEmail},
		} {
			if err := throttle.Clear(ctx, k.rule, k.key); err != nil {
				t.Errorf("cleanup throttle: %v", err)
			}
		}
		if _, err := db.DB.Exec(ctx, `DELETE FROM otps WHERE user_id = $1`, real); err != nil {
			t.Errorf("cleanup otps: %v", err)
		}
		if _, err := db.DB.Exec(ctx, `DELETE FROM users WHERE id = $1`, real); err != nil {
			t.Errorf("cleanup user: %v", err)
		}
	})

	post := func(path, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res, err := app.Test(req, 30_000)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s: %s", path, raw)
		}
		return res.StatusCode, out
	}
	// same sends body to path for both emails, n times, and checks that both
	// get the same status each time; it returns the last one.
	same := func(name, path string, body func(email string) string, n int) int {
		t.Helper()
		var last int
		for i := 1; i <= n; i++ {
			a, _ := post(path, body(realEmail))
			b, _ := post(path, body(unknownEmail))
			if a != b {
				t.Fatalf("%s, try %d: real account %d, unknown email %d", name, i, a, b)
			}
			last = a
		}
		return last
	}
	expect := func(name string, got, want int) {
		t.Helper()
		if got != want {
			t.Errorf("%s: got %d, want %d", name, got, want)
		}
	}

	// Wrong passwords: 10 refused, then both locked.
	login := func(pw string) func(string) string {
		return func(e string) string { return fmt.Sprintf(`{"email":%q,"password":%q}`, e, pw) }
	}
	expect("10 wrong passwords", same("login", "/login", login("wrong"), 10), 401)
	expect("11th password", same("login", "/login", login("wrong"), 1), 429)
	if code, _ := post("/login", login("Right-Password-1")(realEmail)); code != 429 {
		t.Errorf("right password while locked: %d, want 429", code)
	}
	if err := throttle.Clear(ctx, repository.ThrottleLogin, realEmail); err != nil {
		t.Fatal(err)
	}
	if code, _ := post("/login", login("Right-Password-1")(realEmail)); code != 200 {
		t.Errorf("right password: %d, want 200", code)
	}

	// Sign-in codes: 5 sent, then both limited.
	sendOTP := func(e string) string { return fmt.Sprintf(`{"email":%q}`, e) }
	expect("5 codes", same("send-otp", "/send-otp", sendOTP, 5), 200)
	expect("6th code", same("send-otp", "/send-otp", sendOTP, 1), 429)

	// Guessing the code: real id and stand-in id lock at the same try.
	decoy = decoyUserID(unknownEmail)
	for i := 1; i <= 6; i++ {
		a, _ := post("/verify-otp", fmt.Sprintf(`{"user_id":%q,"otp":"000000"}`, real))
		b, _ := post("/verify-otp", fmt.Sprintf(`{"user_id":%q,"otp":"000000"}`, decoy))
		if a != b {
			t.Fatalf("verify try %d: real %d, unknown %d", i, a, b)
		}
		want := 400
		if i == 6 {
			want = 429
		}
		expect(fmt.Sprintf("verify try %d", i), a, want)
	}

	// Password reset codes: 5 asked for, then both limited.
	forgot := func(e string) string { return fmt.Sprintf(`{"email":%q}`, e) }
	expect("5 reset emails", same("forgot", "/forgot", forgot, 5), 200)
	expect("6th reset email", same("forgot", "/forgot", forgot, 1), 429)

	// Guessing the reset code.
	reset := func(e string) string {
		return fmt.Sprintf(`{"email":%q,"otp":"000000","new_password":"Another-Pass-1"}`, e)
	}
	expect("5 reset guesses", same("reset", "/reset", reset, 5), 400)
	expect("6th reset guess", same("reset", "/reset", reset, 1), 429)

	// The account's own code limit, reached another way, still answers as
	// usual and sends nothing new.
	if err := throttle.Clear(ctx, repository.ThrottleSendCode, "email:"+realEmail); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := db.DB.QueryRow(ctx, `SELECT count(*) FROM otps WHERE user_id = $1`, real).Scan(&before); err != nil {
		t.Fatal(err)
	}
	code, body := post("/send-otp", sendOTP(realEmail))
	var after int
	if err := db.DB.QueryRow(ctx, `SELECT count(*) FROM otps WHERE user_id = $1`, real).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if code != 200 || body["success"] == false || after != before {
		t.Errorf("account limit: %d %v, codes %d → %d", code, body, before, after)
	}
}
