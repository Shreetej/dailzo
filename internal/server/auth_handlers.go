package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net/mail"
	"os"
	"strings"
	"sync"

	"dailzo/internal/api"
	"dailzo/models"
	"dailzo/pkg/response"
	"dailzo/repository"
	"dailzo/utils"

	"github.com/gofiber/fiber/v2"
	"golang.org/x/crypto/bcrypt"
)

// PostAuthLogin handles POST /auth/login
func (s *Server) PostAuthLogin(c *fiber.Ctx) error {
	var req api.PostAuthLoginJSONRequestBody
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}

	if req.Email == nil || req.Password == nil {
		return response.BadRequest(c, "Email and password are required")
	}

	// Every try is counted before the password is checked, under a lock:
	// checking first and counting after let many guesses sent at once all
	// get past the limit. The right password clears the count.
	email := strings.TrimSpace(*req.Email)
	if ok, resp := s.underLimit(c, repository.ThrottleLogin, email, true); !ok {
		return resp
	}

	// An unknown email is checked against a stand-in password, so it takes
	// as long to refuse as a wrong password and can't be told apart by time.
	hash := dummyPasswordHash()
	user, err := s.userRepo.GetUserByEmailForLogin(c.Context(), email)
	known := err == nil && user != nil && user.Password != ""
	if known {
		hash = []byte(user.Password)
	}
	if wrong := bcrypt.CompareHashAndPassword(hash, []byte(*req.Password)) != nil; wrong || !known {
		return response.Unauthorized(c, "Invalid email or password")
	}
	if cerr := s.throttle.Clear(c.Context(), repository.ThrottleLogin, email); cerr != nil {
		log.Printf("login: %v", cerr)
	}

	// Generate JWT token
	token, err := utils.GenerateJWT(user.ID, user.UserType)
	if err != nil {
		return response.InternalError(c, "Failed to generate token")
	}

	return response.Success(c, fiber.Map{
		"token": token,
		"user": fiber.Map{
			"id":         user.ID,
			"email":      user.Email,
			"first_name": user.FirstName,
			"mobile_no":  user.MobileNo,
		},
	})
}

// publicSignupRoles are the only user_type values a client may self-assign at
// signup. "admin" and "owner" are privileged roles and must be granted by an
// existing admin, never chosen by the caller of a public endpoint.
var publicSignupRoles = map[string]bool{
	"customer":         true,
	"restaurant":       true,
	"grocery":          true,
	"delivery_partner": true,
	"delivery_vendor":  true,
}

func isPublicSignupRole(userType string) bool {
	return publicSignupRoles[userType]
}

// PostAuthSignup handles POST /auth/signup
func (s *Server) PostAuthSignup(c *fiber.Ctx) error {
	var req api.PostAuthSignupJSONRequestBody
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}

	if req.Email == nil || req.Password == nil {
		return response.BadRequest(c, "Email and password are required")
	}

	userType := "customer"
	if req.UserType != nil {
		if !isPublicSignupRole(*req.UserType) {
			return response.BadRequest(c, "Invalid user_type")
		}
		userType = *req.UserType
	}
	// Partners confirm their email with a code first (/auth/signup/start).
	if userType != "customer" {
		return response.Error(c, fiber.StatusGone, "USE_EMAIL_CODE", "Update the Trdin Partner app to sign up")
	}

	// Create user
	user := models.User{
		Email:    *req.Email,
		Password: *req.Password,
		UserType: userType,
	}

	id, err := s.userRepo.CreateUser(c.Context(), user)
	if err != nil {
		if errors.Is(err, repository.ErrEmailTaken) {
			return response.Conflict(c, "An account with this email already exists")
		}
		return response.InternalError(c, "Failed to create user")
	}

	// Generate JWT token
	token, err := utils.GenerateJWT(id, userType)
	if err != nil {
		return response.InternalError(c, "Failed to generate token")
	}

	return response.Created(c, fiber.Map{
		"id":    id,
		"token": token,
	})
}

// PostAuthSendOtp handles POST /auth/send-otp. otps.user_id is a real users.id
// FK, not the raw email/mobile string, so the OTP is always tied to one
// resolvable account: mobile is find-or-create (phone-first login/signup is a
// single flow), email requires an existing account.
func (s *Server) PostAuthSendOtp(c *fiber.Ctx) error {
	var req api.PostAuthSendOtpJSONRequestBody
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}

	var userID, target, otpType string
	switch {
	case req.Mobile != nil && strings.TrimSpace(*req.Mobile) != "":
		target, otpType = strings.TrimSpace(*req.Mobile), "mobile"
	case req.Email != nil && strings.TrimSpace(*req.Email) != "":
		target, otpType = strings.TrimSpace(*req.Email), "email"
	default:
		return response.BadRequest(c, "Email or mobile is required")
	}
	// Counted by what was typed, before looking it up, so an unknown email
	// reaches the limit exactly when a real one does.
	if ok, resp := s.underLimit(c, repository.ThrottleSendCode, otpType+":"+target, true); !ok {
		return resp
	}

	switch otpType {
	case "mobile":
		user, err := s.userRepo.GetUserByMobile(c.Context(), target)
		if err != nil {
			id, cErr := s.userRepo.CreateUser(c.Context(), models.User{
				MobileNo: target,
				UserType: "customer",
			})
			if cErr != nil {
				return response.InternalError(c, "Failed to create account")
			}
			userID = id
		} else {
			userID = user.ID
		}
	default:
		user, err := s.userRepo.GetUserByEmailForLogin(c.Context(), target)
		if err != nil {
			// Answer exactly as for a real account, with a stand-in id no
			// code will ever verify, so this can't be used to find out which
			// emails have accounts (forgot-password already works this way).
			return response.Success(c, fiber.Map{
				"message": "OTP sent successfully",
				"target":  target,
				"type":    "email",
				"user_id": decoyUserID(target),
			})
		}
		userID = user.ID
	}

	sent := fiber.Map{
		"message": "OTP sent successfully",
		"target":  target,
		"type":    otpType,
		"user_id": userID,
	}
	otp, err := s.otpRepo.CreateOTP(c.Context(), userID, otpType)
	if errors.Is(err, repository.ErrOTPRateLimited) {
		// The account's own limit, reached through another way of asking:
		// answering 429 here would show the account exists, so no new code
		// goes out and the answer is the usual one.
		log.Printf("send-otp: %s %s: %v", otpType, userID, err)
		return response.Success(c, sent)
	}
	if err != nil {
		return response.InternalError(c, "Failed to create OTP")
	}

	// Best-effort delivery: email sends for real over SMTP when configured;
	// SMS has no carrier wired in yet (utils.SendOTPSMS logs to the server
	// console instead) — plug in a real provider there once one is chosen.
	// Either way, the OTP is already saved above, so a delivery failure here
	// shouldn't fail the request; it's still verifiable by whoever can see it.
	//
	// It is sent after the reply, so a real account doesn't answer more
	// slowly than an unknown email, which would give away that it exists.
	go func(target, code, kind string) {
		send := utils.SendOTPSMS
		if kind == "email" {
			send = utils.SendOTPEmail
		}
		if err := send(target, code); err != nil {
			log.Printf("send %s sign-in code: %v", kind, err)
		}
	}(target, otp.OTPCode, otpType)

	return response.Success(c, sent)
}

// PostAuthVerifyOtp handles POST /auth/verify-otp
func (s *Server) PostAuthVerifyOtp(c *fiber.Ctx) error {
	var req api.PostAuthVerifyOtpJSONRequestBody
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}

	if req.UserId == nil || req.Otp == nil {
		return response.BadRequest(c, "User ID and OTP are required")
	}

	// Guesses are counted by the id asked about, which also covers the
	// stand-in ids unknown emails get, so they lock exactly like real ones.
	if ok, resp := s.underLimit(c, repository.ThrottleCheckCode, "otp:"+*req.UserId, true); !ok {
		return resp
	}
	valid, err := s.otpRepo.VerifyOTP(c.Context(), *req.UserId, *req.Otp)
	if err != nil {
		if errors.Is(err, repository.ErrOTPLocked) {
			return response.TooManyRequests(c, tooManyTries)
		}
		return response.BadRequest(c, "Invalid or expired OTP")
	}
	if !valid {
		return response.BadRequest(c, "Invalid or expired OTP")
	}

	user, err := s.userRepo.GetUserByID(c.Context(), *req.UserId)
	if err != nil {
		return response.NotFound(c, "User not found")
	}

	// Generate token
	token, err := utils.GenerateJWT(user.ID, user.UserType)
	if err != nil {
		return response.InternalError(c, "Failed to generate token")
	}

	return response.Success(c, fiber.Map{
		"message": "OTP verified successfully",
		"token":   token,
		"user_id": *req.UserId,
	})
}

// minPasswordLength matches the openapi new_password minLength.
const minPasswordLength = 8

// forgotPasswordSentMessage is returned whether or not the email has an
// account, so this endpoint can't be used to enumerate registered emails.
const forgotPasswordSentMessage = "If an account exists for this email, a reset code has been sent"

// PostAuthForgotPassword handles POST /auth/forgot-password: emails a
// single-use, 5-minute code redeemable only at /auth/reset-password.
func (s *Server) PostAuthForgotPassword(c *fiber.Ctx) error {
	var req api.PostAuthForgotPasswordJSONRequestBody
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}
	email := strings.TrimSpace(req.Email)
	if _, err := mail.ParseAddress(email); err != nil {
		return response.BadRequest(c, "A valid email is required")
	}

	if ok, resp := s.underLimit(c, repository.ThrottleSendCode, "reset:"+email, true); !ok {
		return resp
	}

	user, err := s.userRepo.GetUserByEmailForLogin(c.Context(), email)
	if err != nil {
		return response.Success(c, fiber.Map{"message": forgotPasswordSentMessage})
	}

	otp, err := s.otpRepo.CreateOTP(c.Context(), user.ID, repository.OTPTypePasswordReset)
	if errors.Is(err, repository.ErrOTPRateLimited) {
		// As in send-otp: a 429 only real accounts get would give them away.
		log.Printf("forgot-password: %s: %v", user.ID, err)
		return response.Success(c, fiber.Map{"message": forgotPasswordSentMessage})
	}
	if err != nil {
		return response.InternalError(c, "Failed to create reset code")
	}

	// Sent after the reply, and a failure is only logged: an answer that
	// waited on the mail server, or reported it down, would differ from an
	// unknown email's and show that the account exists. The person can ask
	// again if no email comes.
	go func(userID, code string) {
		if err := utils.SendPasswordResetEmail(email, code); err != nil {
			log.Printf("forgot-password: send reset email for user %s: %v", userID, err)
		}
	}(user.ID, otp.OTPCode)

	return response.Success(c, fiber.Map{"message": forgotPasswordSentMessage})
}

// PostAuthResetPassword handles POST /auth/reset-password.
func (s *Server) PostAuthResetPassword(c *fiber.Ctx) error {
	var req api.PostAuthResetPasswordJSONRequestBody
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}
	email := strings.TrimSpace(req.Email)
	code := strings.TrimSpace(req.Otp)
	if email == "" || code == "" {
		return response.BadRequest(c, "Email and reset code are required")
	}
	if len(req.NewPassword) < minPasswordLength {
		return response.BadRequest(c, "Password must be at least 8 characters")
	}

	// Guesses are counted by the email typed, so an unknown email locks
	// exactly like a real one.
	if ok, resp := s.underLimit(c, repository.ThrottleCheckCode, "reset:"+email, true); !ok {
		return resp
	}
	// Same message as a wrong code, so an unknown email isn't distinguishable.
	user, err := s.userRepo.GetUserByEmailForLogin(c.Context(), email)
	if err != nil {
		return response.BadRequest(c, "Invalid or expired reset code")
	}

	valid, err := s.otpRepo.VerifyPasswordResetOTP(c.Context(), user.ID, code)
	if err != nil {
		if errors.Is(err, repository.ErrOTPLocked) {
			return response.TooManyRequests(c, tooManyTries)
		}
		return response.BadRequest(c, "Invalid or expired reset code")
	}
	if !valid {
		return response.BadRequest(c, "Invalid or expired reset code")
	}

	if err := s.userRepo.UpdatePassword(c.Context(), user.ID, req.NewPassword); err != nil {
		return response.InternalError(c, "Failed to update password")
	}

	return response.Success(c, fiber.Map{"message": "Password updated. You can now sign in."})
}

// GetAuthMe handles GET /auth/me
func (s *Server) GetAuthMe(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	user, err := s.userRepo.GetUserByID(c.Context(), userID)
	if err != nil {
		return response.NotFound(c, "User not found")
	}

	return response.Success(c, fiber.Map{
		"id":                     user.ID,
		"email":                  user.Email,
		"first_name":             user.FirstName,
		"last_name":              user.LastName,
		"user_type":              user.UserType,
		"mobile_no":              user.MobileNo,
		"address":                user.AddressID,
		"date_of_birth":          user.DateOfBirth,
		"gender":                 user.Gender,
		"registration_completed": user.Email != "" && user.MobileNo != "",
		"favourite_restaurants":  utils.SplitCSV(user.FavouriteRestaurants),
		"favourite_foods":        utils.SplitCSV(user.FavouriteFoods),
	})
}

// PatchAuthProfile handles PATCH /auth/profile
func (s *Server) PatchAuthProfile(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	var updates map[string]interface{}
	if err := c.BodyParser(&updates); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}

	// Get current user
	user, err := s.userRepo.GetUserByID(c.Context(), userID)
	if err != nil {
		return response.NotFound(c, "User not found")
	}

	// Apply updates
	if firstName, ok := updates["first_name"].(string); ok {
		user.FirstName = &firstName
	}
	if lastName, ok := updates["last_name"].(string); ok {
		user.LastName = &lastName
	}
	if mobileNo, ok := updates["mobile_no"].(string); ok {
		user.MobileNo = mobileNo
	}
	if dob, ok := updates["date_of_birth"].(string); ok {
		user.DateOfBirth = &dob
	}
	// Gender is stored as a plain bool on this model (no non-binary option
	// exists in the schema yet) — "male" -> true, anything else -> false.
	if genderStr, ok := updates["gender"].(string); ok {
		g := genderStr == "male"
		user.Gender = &g
	}

	// Update the editable profile fields only — never routes through
	// UpdateUser, which would re-hash (and corrupt) the existing password.
	err = s.userRepo.UpdateProfileFields(c.Context(), *user)
	if err != nil {
		return response.InternalError(c, "Failed to update profile")
	}

	return response.Success(c, fiber.Map{
		"message": "Profile updated successfully",
	})
}

// PatchAuthFCMToken handles PATCH /auth/fcm-token — the app calls this after
// obtaining a Firebase device token so server-initiated push (order status
// changes, etc) has somewhere to send to. Previously nothing on the backend
// ever recorded this; the client only logged it locally.
func (s *Server) PatchAuthFCMToken(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	var body struct {
		Token string `json:"token"`
	}
	if err := c.BodyParser(&body); err != nil || body.Token == "" {
		return response.BadRequest(c, "token is required")
	}

	if err := s.userRepo.SetFCMToken(c.Context(), userID, body.Token); err != nil {
		return response.InternalError(c, "could not save device token")
	}

	return response.Success(c, fiber.Map{"message": "Device token saved"})
}

// PostAuthLogout handles POST /auth/logout.
//
// Authentication is stateless JWT with no server-side session or revocation
// list, so the actual logout is the client discarding its token — which
// AuthRepositoryImpl.logout already does. This endpoint exists because the app
// calls it first and treats a transport error as a failed logout, which left
// users unable to sign out against a server that answered 404. It confirms the
// call and stays a single place to hook token revocation onto later.
func (s *Server) PostAuthLogout(c *fiber.Ctx) error {
	// The phone stops getting this account's pushes.
	if userID := getUserIDFromContext(c); userID != "" {
		if err := s.userRepo.ClearFCMToken(c.Context(), userID); err != nil {
			log.Printf("logout: %v", err)
		}
	}
	return response.SuccessWithMessage(c, "logged out", nil)
}

// decoyUserID is a stable stand-in id for an email with no account: the
// same email always gets the same one. It has the shape of a real user id
// (see repository.GetIdToRecord: "USR", a creation time in nanoseconds and
// a sequence number), so it can't be told from one.
func decoyUserID(email string) string {
	mac := hmac.New(sha256.New, []byte(os.Getenv("JWT_SECRET")))
	mac.Write([]byte(strings.ToLower(strings.TrimSpace(email))))
	sum := mac.Sum(nil)
	// A creation time during 2026, before this was written.
	const from, span = int64(1767225600) * 1e9, int64(28857600) * 1e9
	nanos := from + int64(binary.BigEndian.Uint64(sum[:8])%uint64(span))
	seq := 1 + binary.BigEndian.Uint16(sum[8:10])%40
	return fmt.Sprintf("USR%d%d", nanos, seq)
}

// tooManyTries is the one answer every sign-in limit gives, whichever limit
// it was and whether or not the account exists.
const tooManyTries = "Too many tries. Please wait a few minutes and try again."

// underLimit checks key against rule, counting this attempt when count is
// set (a wrong password is counted only once it's known to be wrong), and
// reports whether the handler may go on; when not, resp is the reply sent.
func (s *Server) underLimit(c *fiber.Ctx, rule repository.ThrottleRule, key string, count bool) (ok bool, resp error) {
	return checkLimit(c, s.throttle, rule, key, count)
}

func checkLimit(c *fiber.Ctx, throttle *repository.AuthThrottle, rule repository.ThrottleRule, key string, count bool) (ok bool, resp error) {
	var err error
	if count {
		ok, err = throttle.Take(c.Context(), rule, key)
	} else {
		var blocked bool
		blocked, err = throttle.Blocked(c.Context(), rule, key)
		ok = !blocked
	}
	if err != nil {
		log.Printf("sign-in limit %s: %v", rule.Action, err)
		return false, response.InternalError(c, "Something went wrong, please try again")
	}
	if !ok {
		return false, response.TooManyRequests(c, tooManyTries)
	}
	return true, nil
}

// dummyPasswordHash is a hash of a random password at the cost real ones
// use, made once, for checking passwords typed for unknown emails.
var dummyPasswordHash = sync.OnceValue(func() []byte {
	pw := make([]byte, 32)
	if _, err := rand.Read(pw); err != nil {
		panic(fmt.Errorf("login: crypto/rand unavailable: %w", err))
	}
	h, err := bcrypt.GenerateFromPassword(pw, 12)
	if err != nil {
		panic(fmt.Errorf("login: stand-in password hash: %w", err))
	}
	return h
})
