package repository

import (
	"context"
	"dailzo/config"
	"dailzo/db"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

// testDB connects using the same config the running server uses (DB_HOST /
// DB_PORT / etc, same as `go run main.go`). There's no separate test
// database in this project yet, so these run as integration tests against
// whatever Postgres the app itself points at — skipped automatically if it
// isn't reachable, so `go test ./...` still passes in an environment with no
// DB configured (e.g. a fresh checkout with nothing running yet).
func testDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	// One pool for the whole package: connecting again for every test left
	// the earlier pools open and ran Postgres out of connections.
	if db.DB != nil {
		return db.DB
	}
	cfg := config.LoadConfig()
	db.ConnectDatabase(cfg)
	if db.DB == nil {
		t.Skip("no reachable database — skipping repository integration test")
	}
	return db.DB
}

// seedTestUser inserts a throwaway user row so otps.user_id's FK is satisfied,
// and returns its id.
func seedTestUser(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	id := GetIdToRecord("TESTUSR")
	_, err := pool.Exec(context.Background(),
		`INSERT INTO users (id, username, email, password, user_type, created_on, last_updated_on)
		 VALUES ($1, $2, $3, 'x', 'customer', $4, $4)`,
		id, id, id+"@test.local", time.Now())
	if err != nil {
		t.Fatalf("seed test user: %v", err)
	}
	t.Cleanup(func() {
		pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, id)
	})
	return id
}

func TestGenerateOTP_IsSixDigits(t *testing.T) {
	r := NewOTPRepository(nil)
	for i := 0; i < 20; i++ {
		code := r.GenerateOTP()
		if len(code) != 6 {
			t.Fatalf("GenerateOTP() = %q, want a 6-digit string", code)
		}
		for _, c := range code {
			if c < '0' || c > '9' {
				t.Fatalf("GenerateOTP() = %q, contains a non-digit", code)
			}
		}
	}
}

func TestCreateOTP_RateLimitsAfterMax(t *testing.T) {
	pool := testDB(t)
	r := NewOTPRepository(pool)
	userID := seedTestUser(t, pool)
	ctx := context.Background()

	for i := 0; i < otpSendMax; i++ {
		if _, err := r.CreateOTP(ctx, userID, "mobile"); err != nil {
			t.Fatalf("CreateOTP #%d: unexpected error: %v", i+1, err)
		}
	}

	_, err := r.CreateOTP(ctx, userID, "mobile")
	if !errors.Is(err, ErrOTPRateLimited) {
		t.Fatalf("CreateOTP after %d sends: got err=%v, want ErrOTPRateLimited", otpSendMax, err)
	}
}

func TestVerifyOTP_LocksAfterMaxAttempts(t *testing.T) {
	pool := testDB(t)
	r := NewOTPRepository(pool)
	userID := seedTestUser(t, pool)
	ctx := context.Background()

	if _, err := r.CreateOTP(ctx, userID, "mobile"); err != nil {
		t.Fatalf("CreateOTP: unexpected error: %v", err)
	}

	for i := 0; i < otpVerifyAttempt; i++ {
		valid, err := r.VerifyOTP(ctx, userID, "000000") // deliberately wrong
		if err != nil {
			t.Fatalf("VerifyOTP attempt %d: unexpected error: %v", i+1, err)
		}
		if valid {
			t.Fatalf("VerifyOTP attempt %d: matched a code that was never issued", i+1)
		}
	}

	_, err := r.VerifyOTP(ctx, userID, "000000")
	if !errors.Is(err, ErrOTPLocked) {
		t.Fatalf("VerifyOTP after %d wrong attempts: got err=%v, want ErrOTPLocked", otpVerifyAttempt, err)
	}
}

func TestVerifyOTP_AcceptsCorrectCode(t *testing.T) {
	pool := testDB(t)
	r := NewOTPRepository(pool)
	userID := seedTestUser(t, pool)
	ctx := context.Background()

	otp, err := r.CreateOTP(ctx, userID, "mobile")
	if err != nil {
		t.Fatalf("CreateOTP: unexpected error: %v", err)
	}

	valid, err := r.VerifyOTP(ctx, userID, otp.OTPCode)
	if err != nil {
		t.Fatalf("VerifyOTP: unexpected error: %v", err)
	}
	if !valid {
		t.Fatal("VerifyOTP: correct code was rejected")
	}

	// A used OTP must not verify again.
	valid, err = r.VerifyOTP(ctx, userID, otp.OTPCode)
	if err == nil && valid {
		t.Fatal("VerifyOTP: an already-used OTP verified a second time")
	}
}

func TestPasswordResetOTP_IsolatedFromLoginOTP(t *testing.T) {
	pool := testDB(t)
	r := NewOTPRepository(pool)
	userID := seedTestUser(t, pool)
	ctx := context.Background()

	reset, err := r.CreateOTP(ctx, userID, OTPTypePasswordReset)
	if err != nil {
		t.Fatalf("CreateOTP(reset): %v", err)
	}
	// A reset code must not log anyone in via /auth/verify-otp.
	if ok, _ := r.VerifyOTP(ctx, userID, reset.OTPCode); ok {
		t.Fatal("VerifyOTP accepted a password-reset code")
	}

	login, err := r.CreateOTP(ctx, userID, "email")
	if err != nil {
		t.Fatalf("CreateOTP(login): %v", err)
	}
	// ...and a login code must not reset a password.
	if ok, _ := r.VerifyPasswordResetOTP(ctx, userID, login.OTPCode); ok {
		t.Fatal("VerifyPasswordResetOTP accepted a login code")
	}

	ok, err := r.VerifyPasswordResetOTP(ctx, userID, reset.OTPCode)
	if err != nil || !ok {
		t.Fatalf("VerifyPasswordResetOTP(reset code) = %v, %v; want true, nil", ok, err)
	}
	// Single use.
	if ok, _ := r.VerifyPasswordResetOTP(ctx, userID, reset.OTPCode); ok {
		t.Fatal("password-reset code was accepted twice")
	}
}

func TestUpdatePassword_StoresBcryptOfNewPassword(t *testing.T) {
	pool := testDB(t)
	users := NewUserRepository(pool)
	userID := seedTestUser(t, pool)
	ctx := context.Background()

	if err := users.UpdatePassword(ctx, userID, "n3w-Passw0rd"); err != nil {
		t.Fatalf("UpdatePassword: %v", err)
	}
	var hash string
	if err := pool.QueryRow(ctx, `SELECT password FROM users WHERE id = $1`, userID).Scan(&hash); err != nil {
		t.Fatalf("read back password: %v", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("n3w-Passw0rd")); err != nil {
		t.Fatalf("stored hash doesn't match new password: %v", err)
	}
}
