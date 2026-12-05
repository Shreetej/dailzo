package server

import (
	"context"
	"errors"
	"log"
	"net/mail"
	"strings"
	"unicode"

	"dailzo/models"
	"dailzo/pkg/market"
	"dailzo/pkg/response"
	"dailzo/repository"
	"dailzo/utils"

	"github.com/gofiber/fiber/v2"
	"golang.org/x/crypto/bcrypt"
)

// SignupCodes makes partner accounts only after the email's owner types the
// code sent to it (canvas p14). A new email and one that already has an
// account get the same answers; the owner of an existing account is emailed
// that someone tried, instead of a code.
type SignupCodes struct {
	users    *repository.UserRepository
	signups  *repository.PendingSignupRepository
	throttle *repository.AuthThrottle
	// The emails, swappable in tests. They're sent after answering, so how
	// long sending takes doesn't tell the two cases apart either.
	sendCode   func(email, code string) error
	sendExists func(email string) error
	send       func(func() error)
}

func NewSignupCodes(users *repository.UserRepository, signups *repository.PendingSignupRepository, throttle *repository.AuthThrottle) *SignupCodes {
	return &SignupCodes{users: users, signups: signups, throttle: throttle,
		sendCode: utils.SendSignupCodeEmail, sendExists: utils.SendSignupExistsEmail,
		send: func(f func() error) {
			go func() {
				if err := f(); err != nil {
					log.Printf("sign-up email: %v", err)
				}
			}()
		}}
}

// partnerSignupRoles are the accounts made with an emailed code. Customers
// still sign up in the customer app as before.
var partnerSignupRoles = map[string]bool{"restaurant": true, "grocery": true, "delivery_partner": true, "delivery_vendor": true}

type signupProblem struct {
	field string
	msg   market.Text
}

func passwordOK(pw string) bool {
	if len(pw) < 8 || len(pw) > 72 {
		return false
	}
	var letter, digit bool
	for _, r := range pw {
		letter = letter || unicode.IsLetter(r)
		digit = digit || unicode.IsDigit(r)
	}
	return letter && digit
}

func lang(c *fiber.Ctx) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.Get("Accept-Language"))), "ar") {
		return "ar"
	}
	return "en"
}

func refuse(c *fiber.Ctx, problems []signupProblem) error {
	details := make([]response.ErrorDetail, 0, len(problems))
	for _, p := range problems {
		details = append(details, response.ErrorDetail{Field: p.field, Message: p.msg.In(lang(c))})
	}
	return response.ErrorWithDetails(c, fiber.StatusBadRequest, "CHECK_ANSWERS", "Check the highlighted answers", details)
}

func (h *SignupCodes) mail(p *repository.PendingSignup, code string) {
	email := p.Email
	if p.HasAccount {
		h.send(func() error { return h.sendExists(email) })
		return
	}
	h.send(func() error { return h.sendCode(email, code) })
}

func codeSent(c *fiber.Ctx, id, email string) error {
	return response.Success(c, fiber.Map{"signup_id": id, "email": email,
		"code_life_secs": int(repository.SignupCodeLife.Seconds())})
}

// Start handles POST /auth/signup/start {full_name, email, mobile, password,
// user_type}: checks the answers and emails a code.
func (h *SignupCodes) Start(c *fiber.Ctx) error {
	var in struct {
		FullName string `json:"full_name"`
		Email    string `json:"email"`
		Mobile   string `json:"mobile"`
		Password string `json:"password"`
		UserType string `json:"user_type"`
	}
	if err := c.BodyParser(&in); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}
	if !partnerSignupRoles[in.UserType] {
		return response.BadRequest(c, "Pick what you're joining as")
	}
	var problems []signupProblem
	name, p := market.Check("name", in.FullName)
	if p != nil {
		problems = append(problems, signupProblem{"full_name", *p})
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email || len(email) > 254 || !strings.Contains(email[strings.LastIndex(email, "@")+1:], ".") {
		problems = append(problems, signupProblem{"email", market.Text{En: "Enter a valid email address.", Ar: "أدخل بريدًا إلكترونيًا صحيحًا."}})
	}
	c2 := market.Live()
	mobile, p := market.Check(c2.Mobile.Format, in.Mobile)
	if p != nil {
		problems = append(problems, signupProblem{"mobile", *p})
	}
	if !passwordOK(in.Password) {
		problems = append(problems, signupProblem{"password", market.Text{
			En: "At least 8 characters, with a letter and a number.", Ar: "8 خانات على الأقل، تتضمن حرفًا ورقمًا."}})
	}
	if len(problems) > 0 {
		return refuse(c, problems)
	}
	// Counted by the email typed, before looking it up.
	if ok, resp := checkLimit(c, h.throttle, repository.ThrottleSendCode, "signup:"+email, true); !ok {
		return resp
	}
	has, err := h.signups.EmailHasAccount(c.Context(), email)
	if err != nil {
		log.Printf("sign-up start: %v", err)
		return response.InternalError(c, "Something went wrong, please try again")
	}
	// Hashed either way, so both cases take as long.
	hash, err := bcrypt.GenerateFromPassword([]byte(in.Password), 12)
	if err != nil {
		log.Printf("sign-up start: %v", err)
		return response.InternalError(c, "Something went wrong, please try again")
	}
	ps := repository.PendingSignup{Email: email, UserType: in.UserType, FullName: name, Mobile: mobile,
		Password: string(hash), HasAccount: has}
	id, code, err := h.signups.Start(c.Context(), ps)
	if err != nil {
		log.Printf("sign-up start: %v", err)
		return response.InternalError(c, "Something went wrong, please try again")
	}
	h.mail(&ps, code)
	return codeSent(c, id, email)
}

// Resend handles POST /auth/signup/resend {signup_id}.
func (h *SignupCodes) Resend(c *fiber.Ctx) error {
	var in struct {
		SignupID string `json:"signup_id"`
	}
	if err := c.BodyParser(&in); err != nil || in.SignupID == "" {
		return response.BadRequest(c, "Invalid request body")
	}
	p, code, err := h.signups.Resend(c.Context(), in.SignupID)
	if errors.Is(err, repository.ErrSignupGone) {
		return response.Error(c, fiber.StatusGone, "START_AGAIN", "This sign-up has run out. Start again.")
	}
	if err != nil {
		log.Printf("sign-up resend: %v", err)
		return response.InternalError(c, "Something went wrong, please try again")
	}
	if ok, resp := checkLimit(c, h.throttle, repository.ThrottleSendCode, "signup:"+p.Email, true); !ok {
		return resp
	}
	h.mail(p, code)
	return codeSent(c, in.SignupID, p.Email)
}

// Confirm handles POST /auth/signup/confirm {signup_id, code}: the right
// code makes the account and signs it in.
func (h *SignupCodes) Confirm(c *fiber.Ctx) error {
	var in struct {
		SignupID string `json:"signup_id"`
		Code     string `json:"code"`
	}
	if err := c.BodyParser(&in); err != nil || in.SignupID == "" {
		return response.BadRequest(c, "Invalid request body")
	}
	if ok, resp := checkLimit(c, h.throttle, repository.ThrottleCheckCode, "signup:"+in.SignupID, true); !ok {
		return resp
	}
	p, err := h.signups.Confirm(c.Context(), in.SignupID, in.Code)
	switch {
	case errors.Is(err, repository.ErrSignupWrongCode):
		return response.Error(c, fiber.StatusBadRequest, "WRONG_CODE", "That code isn't right. Check the email and try again.")
	case errors.Is(err, repository.ErrSignupTooMany):
		return response.TooManyRequests(c, tooManyTries)
	case errors.Is(err, repository.ErrSignupGone):
		return response.Error(c, fiber.StatusGone, "START_AGAIN", "This code has run out. Ask for a new one.")
	case err != nil:
		log.Printf("sign-up confirm: %v", err)
		return response.InternalError(c, "Something went wrong, please try again")
	}
	first, last := p.FullName, ""
	if i := strings.LastIndex(p.FullName, " "); i > 0 {
		first, last = p.FullName[:i], p.FullName[i+1:]
	}
	mobile := p.Mobile
	user := models.User{Email: p.Email, UserType: p.UserType, FirstName: &first, LastName: &last, MobileNo: mobile}
	id, err := h.users.CreateUserHashed(c.Context(), user, p.Password)
	if errors.Is(err, repository.ErrEmailTaken) {
		// Someone made an account with this email after the code was sent.
		return response.Error(c, fiber.StatusConflict, "SIGN_IN_INSTEAD", "This email already has an account. Sign in instead.")
	}
	if err != nil {
		log.Printf("sign-up confirm: %v", err)
		return response.InternalError(c, "Something went wrong, please try again")
	}
	if err := h.throttle.Clear(context.WithoutCancel(c.Context()), repository.ThrottleCheckCode, "signup:"+in.SignupID); err != nil {
		log.Printf("sign-up confirm: %v", err)
	}
	token, err := utils.GenerateJWT(id, p.UserType)
	if err != nil {
		return response.InternalError(c, "Failed to generate token")
	}
	return response.Created(c, fiber.Map{
		"token": token,
		"user":  fiber.Map{"id": id, "email": p.Email, "first_name": first, "mobile_no": mobile, "user_type": p.UserType},
	})
}
