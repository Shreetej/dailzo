package controllers

import (
	"errors"
	"log"

	"dailzo/pkg/response"
	"dailzo/repository"
	"dailzo/utils"

	"github.com/gofiber/fiber/v2"
)

// OnboardingController is admin's Onboarding page: partners who haven't
// finished joining, and Trdin's calls and email reminders to them. Every
// route is under /admin, so only Trdin admin reaches it.
type OnboardingController struct {
	repo *repository.OnboardingRepository
	// send is how reminders are emailed; tests swap it.
	send func(to, subject, body string) error
}

func NewOnboardingController(repo *repository.OnboardingRepository) *OnboardingController {
	return &OnboardingController{repo: repo, send: utils.SendEmail}
}

// Board → GET /admin/onboarding
func (c *OnboardingController) Board(ctx *fiber.Ctx) error {
	b, err := c.repo.Board(ctx.Context())
	if err != nil {
		log.Printf("onboarding board: %v", err)
		return response.InternalError(ctx, "Could not load onboarding")
	}
	return response.Success(ctx, b)
}

// onboardingError answers the errors that are the request's fault; ok is
// false for any other error.
func onboardingError(ctx *fiber.Ctx, err error) (ok bool, resp error) {
	switch {
	case errors.Is(err, repository.ErrOnbNotPartner):
		return true, response.NotFound(ctx, err.Error())
	case errors.Is(err, repository.ErrOnbRemindedRecently):
		return true, response.Error(ctx, fiber.StatusTooManyRequests, "REMINDED_RECENTLY", err.Error())
	case errors.Is(err, repository.ErrOnbIsTakenOff):
		return true, response.Error(ctx, fiber.StatusConflict, "TAKEN_OFF", err.Error())
	case errors.Is(err, repository.ErrOnbBadInput),
		errors.Is(err, repository.ErrOnbNoEmail),
		errors.Is(err, repository.ErrOnbNoPhone):
		return true, response.BadRequest(ctx, err.Error())
	}
	return false, nil
}

// Remind → POST /admin/onboarding/:userId/remind {subject, message}
func (c *OnboardingController) Remind(ctx *fiber.Ctx) error {
	var body struct {
		Subject string `json:"subject"`
		Message string `json:"message"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "Invalid request body")
	}
	err := c.repo.Remind(ctx.Context(), userID(ctx), ctx.Params("userId"), body.Subject, body.Message, c.send)
	if err == nil {
		return response.SuccessWithMessage(ctx, "Reminder sent", nil)
	}
	if ok, resp := onboardingError(ctx, err); ok {
		return resp
	}
	log.Printf("onboarding reminder to %s: %v", ctx.Params("userId"), err)
	return response.Error(ctx, fiber.StatusBadGateway, "EMAIL_NOT_SENT", "The email couldn't be sent. Try again later.")
}

// Call → POST /admin/onboarding/:userId/call {outcome, note}
func (c *OnboardingController) Call(ctx *fiber.Ctx) error {
	var body struct {
		Outcome string `json:"outcome"`
		Note    string `json:"note"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "Invalid request body")
	}
	err := c.repo.RecordCall(ctx.Context(), userID(ctx), ctx.Params("userId"), body.Outcome, body.Note)
	if err == nil {
		return response.SuccessWithMessage(ctx, "Call saved", nil)
	}
	if ok, resp := onboardingError(ctx, err); ok {
		return resp
	}
	log.Printf("onboarding call with %s: %v", ctx.Params("userId"), err)
	return response.InternalError(ctx, "Could not save the call")
}

// TakeOff → POST /admin/onboarding/:userId/take-off {reason, note}: the
// partner doesn't want to continue (or can't be reached, or signed up by
// mistake), so they leave the follow-up list and get no more reminders.
func (c *OnboardingController) TakeOff(ctx *fiber.Ctx) error {
	var body struct {
		Reason string `json:"reason"`
		Note   string `json:"note"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "Invalid request body")
	}
	err := c.repo.TakeOff(ctx.Context(), userID(ctx), ctx.Params("userId"), body.Reason, body.Note)
	if err == nil {
		return response.SuccessWithMessage(ctx, "Taken off the list", nil)
	}
	if ok, resp := onboardingError(ctx, err); ok {
		return resp
	}
	log.Printf("onboarding take off %s: %v", ctx.Params("userId"), err)
	return response.InternalError(ctx, "Could not take them off the list")
}

// PutBack → POST /admin/onboarding/:userId/put-back
func (c *OnboardingController) PutBack(ctx *fiber.Ctx) error {
	err := c.repo.PutBack(ctx.Context(), userID(ctx), ctx.Params("userId"))
	if err == nil {
		return response.SuccessWithMessage(ctx, "Back on the list", nil)
	}
	if ok, resp := onboardingError(ctx, err); ok {
		return resp
	}
	log.Printf("onboarding put back %s: %v", ctx.Params("userId"), err)
	return response.InternalError(ctx, "Could not put them back on the list")
}
