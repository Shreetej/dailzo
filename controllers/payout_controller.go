package controllers

import (
	"errors"
	"log"
	"time"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// PayoutController: the weekly statements (admin pays them; partners see
// their own), Trdin's trip rate per fleet, how each fleet pays its riders,
// and riders handing in the cash they collected.
type PayoutController struct{ repo *repository.PayoutRepository }

func NewPayoutController(repo *repository.PayoutRepository) *PayoutController {
	return &PayoutController{repo: repo}
}

func payoutError(ctx *fiber.Ctx, err error) error {
	codes := []struct {
		err    error
		status int
		code   string
	}{
		{repository.ErrPayoutNotFound, fiber.StatusNotFound, "PAYOUT_NOT_FOUND"},
		{repository.ErrPayoutHeld, fiber.StatusConflict, "PAYOUT_HELD"},
		{repository.ErrPayoutNotDue, fiber.StatusConflict, "PAYOUT_NOT_DUE"},
		{repository.ErrBankReference, fiber.StatusBadRequest, "BANK_REFERENCE"},
		{repository.ErrTripRate, fiber.StatusBadRequest, "TRIP_RATE"},
		{repository.ErrRiderPayout, fiber.StatusBadRequest, "RIDER_PAYOUT"},
		{repository.ErrWeekNotOver, fiber.StatusBadRequest, "WEEK_NOT_OVER"},
		{repository.ErrFleetNotFound, fiber.StatusNotFound, "FLEET_NOT_FOUND"},
		{repository.ErrRiderNotFound, fiber.StatusNotFound, "RIDER_NOT_FOUND"},
	}
	for _, c := range codes {
		if errors.Is(err, c.err) {
			return response.Error(ctx, c.status, c.code, err.Error())
		}
	}
	log.Printf("payouts: %v", err)
	return response.InternalError(ctx, "could not complete this")
}

// AdminWeek handles GET /admin/payouts?week=YYYY-MM-DD&list=to_pay|paid|owed|nothing:
// that week's statements (the latest made by default) and the total to pay.
func (c *PayoutController) AdminWeek(ctx *fiber.Ctx) error {
	var week time.Time
	if w := ctx.Query("week"); w != "" {
		t, err := time.Parse("2006-01-02", w)
		if err != nil {
			return response.Error(ctx, fiber.StatusBadRequest, "WEEK", "week is a date, YYYY-MM-DD")
		}
		week = t
	}
	start, list, err := c.repo.AdminWeek(ctx.Context(), week, ctx.Query("list"))
	if err != nil {
		return payoutError(ctx, err)
	}
	toPay, held := 0.0, 0
	for _, s := range list {
		if s.Status == repository.PayoutToPay {
			if s.Held {
				held++
			} else {
				toPay += s.Net
			}
		}
	}
	return response.Success(ctx, fiber.Map{"week_start": start.Format("2006-01-02"), "items": list,
		"to_pay": toPay, "on_hold": held})
}

// One handles GET /admin/payouts/:id and GET /partner/payouts/:id: the
// statement and the orders it counts.
func (c *PayoutController) One(ctx *fiber.Ctx) error {
	userType, _ := ctx.Locals("user_type").(string)
	s, orders, err := c.repo.One(ctx.Context(), userID(ctx), userType == "admin", ctx.Params("id"))
	if err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"statement": s, "orders": orders})
}

// MarkPaid handles POST /admin/payouts/:id/paid {reference}.
func (c *PayoutController) MarkPaid(ctx *fiber.Ctx) error {
	var in struct {
		Reference string `json:"reference"`
	}
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "BANK_REFERENCE", "invalid input")
	}
	if err := c.repo.MarkPaid(ctx.Context(), userID(ctx), ctx.Params("id"), in.Reference); err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"id": ctx.Params("id"), "status": repository.PayoutPaid})
}

// MakeWeek handles POST /admin/payouts/make {week}: make a finished week's
// statements now if they weren't made (they are made every Monday).
func (c *PayoutController) MakeWeek(ctx *fiber.Ctx) error {
	var in struct {
		Week string `json:"week"`
	}
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "WEEK", "invalid input")
	}
	t, err := time.Parse("2006-01-02", in.Week)
	if err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "WEEK", "week is a date, YYYY-MM-DD")
	}
	if err := c.repo.MakeWeek(ctx.Context(), t); err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"week": in.Week})
}

// Mine handles GET /partner/payouts: the caller's own statements.
func (c *PayoutController) Mine(ctx *fiber.Ctx) error {
	list, err := c.repo.Mine(ctx.Context(), userID(ctx))
	if err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, list)
}

// FleetPay handles GET /admin/fleets/:id/pay.
func (c *PayoutController) FleetPay(ctx *fiber.Ctx) error {
	p, err := c.repo.FleetPayByID(ctx.Context(), ctx.Params("id"))
	if err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, p)
}

// SetTripRate handles PUT /admin/fleets/:id/trip-rate {rate}; a null rate
// goes back to Trdin's default.
func (c *PayoutController) SetTripRate(ctx *fiber.Ctx) error {
	var in struct {
		Rate *float64 `json:"rate"`
	}
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "TRIP_RATE", "invalid input")
	}
	p, err := c.repo.SetTripRate(ctx.Context(), ctx.Params("id"), in.Rate)
	if err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, p)
}

// SetRequireShift handles PUT /admin/fleets/:id/shift-rule {require_shift}.
func (c *PayoutController) SetRequireShift(ctx *fiber.Ctx) error {
	var in struct {
		RequireShift *bool `json:"require_shift"`
	}
	if err := ctx.BodyParser(&in); err != nil || in.RequireShift == nil {
		return response.Error(ctx, fiber.StatusBadRequest, "SHIFT_RULE", "say whether riders must be on shift")
	}
	p, err := c.repo.SetRequireShift(ctx.Context(), ctx.Params("id"), *in.RequireShift)
	if err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, p)
}

// CashHeld handles GET /admin/fleets/:id/cash-held: per rider, the cash
// they collected and haven't handed in.
func (c *PayoutController) CashHeld(ctx *fiber.Ctx) error {
	list, err := c.repo.CashHeld(ctx.Context(), ctx.Params("id"))
	if err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, list)
}

// MyCashHeld handles GET /delivery-vendor/cash-held: the caller's riders
// and the cash each still holds.
func (c *PayoutController) MyCashHeld(ctx *fiber.Ctx) error {
	p, err := c.repo.FleetPayOf(ctx.Context(), userID(ctx))
	if err != nil {
		return payoutError(ctx, err)
	}
	list, err := c.repo.CashHeld(ctx.Context(), p.FleetID)
	if err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, list)
}

// MyFleetPay handles GET /delivery-vendor/rider-payout.
func (c *PayoutController) MyFleetPay(ctx *fiber.Ctx) error {
	p, err := c.repo.FleetPayOf(ctx.Context(), userID(ctx))
	if err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, p)
}

// SetRiderPayout handles PUT /delivery-vendor/rider-payout {mode, rider_trip_rate}.
func (c *PayoutController) SetRiderPayout(ctx *fiber.Ctx) error {
	var in struct {
		Mode          string  `json:"mode"`
		RiderTripRate float64 `json:"rider_trip_rate"`
	}
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "RIDER_PAYOUT", "invalid input")
	}
	p, err := c.repo.SetRiderPayout(ctx.Context(), userID(ctx), in.Mode, in.RiderTripRate)
	if err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, p)
}

// MyRiderPay handles GET /delivery/rider-payout: how the rider's fleet pays
// them, and their week so far.
func (c *PayoutController) MyRiderPay(ctx *fiber.Ctx) error {
	monday, err := c.repo.ThisMonday(ctx.Context())
	if err != nil {
		return payoutError(ctx, err)
	}
	p, err := c.repo.RiderPayOf(ctx.Context(), userID(ctx), monday)
	if err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, p)
}

// CashHandedIn handles POST /admin/riders/:id/cash-handed-in (rider profile id).
func (c *PayoutController) CashHandedIn(ctx *fiber.Ctx) error {
	total, err := c.repo.CashHandedIn(ctx.Context(), ctx.Params("id"))
	if err != nil {
		return payoutError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"handed_in": total})
}
