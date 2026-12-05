package controllers

import (
	"context"
	"errors"
	"time"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// ShiftController: Trdin admin sets rider shifts, riders book them and fleet
// owners see who booked. Errors carry a code the app turns into its own words.
type ShiftController struct {
	repo *repository.ShiftRepository
}

func NewShiftController(repo *repository.ShiftRepository) *ShiftController {
	return &ShiftController{repo: repo}
}

func shiftError(ctx *fiber.Ctx, err error) error {
	codes := []struct {
		err    error
		status int
		code   string
	}{
		{repository.ErrShiftInvalid, fiber.StatusBadRequest, "SHIFT_INVALID"},
		{repository.ErrShiftNotFound, fiber.StatusNotFound, "SHIFT_NOT_FOUND"},
		{repository.ErrShiftFull, fiber.StatusConflict, "SHIFT_FULL"},
		{repository.ErrShiftOverlap, fiber.StatusConflict, "SHIFT_OVERLAP"},
		{repository.ErrShiftStarted, fiber.StatusConflict, "SHIFT_STARTED"},
		{repository.ErrShiftTooFar, fiber.StatusBadRequest, "SHIFT_TOO_FAR"},
		{repository.ErrShiftNotBookable, fiber.StatusConflict, "SHIFT_NOT_BOOKABLE"},
		{repository.ErrNotBooked, fiber.StatusNotFound, "SHIFT_NOT_BOOKED"},
		{repository.ErrRiderNotActive, fiber.StatusForbidden, "RIDER_NOT_ACTIVE"},
		{repository.ErrFleetNotFound, fiber.StatusNotFound, "FLEET_NOT_FOUND"},
		{repository.ErrFleetUsesCommon, fiber.StatusConflict, "FLEET_USES_COMMON"},
		{repository.ErrDeliveryProfileNotFound, fiber.StatusNotFound, "NO_RIDER_PROFILE"},
	}
	for _, c := range codes {
		if errors.Is(err, c.err) {
			return response.Error(ctx, c.status, c.code, err.Error())
		}
	}
	return response.InternalError(ctx, "could not update shifts")
}

// Overview handles GET /admin/shifts.
func (c *ShiftController) Overview(ctx *fiber.Ctx) error {
	v, err := c.repo.Overview(ctx.Context())
	if err != nil {
		return shiftError(ctx, err)
	}
	return response.Success(ctx, v)
}

// Fleet handles GET /admin/shifts/fleets/:id.
func (c *ShiftController) Fleet(ctx *fiber.Ctx) error {
	v, err := c.repo.FleetForAdmin(ctx.Context(), ctx.Params("id"))
	if err != nil {
		return shiftError(ctx, err)
	}
	return response.Success(ctx, v)
}

// Create handles POST /admin/shifts. With fleet_id, the shift is that
// fleet's own.
func (c *ShiftController) Create(ctx *fiber.Ctx) error {
	var in struct {
		repository.ShiftInput
		FleetID string `json:"fleet_id"`
	}
	if err := ctx.BodyParser(&in); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	s, err := c.repo.CreateShift(ctx.Context(), userID(ctx), in.FleetID, in.ShiftInput)
	if err != nil {
		return shiftError(ctx, err)
	}
	return response.Success(ctx, s)
}

// Update handles PUT /admin/shifts/:id.
func (c *ShiftController) Update(ctx *fiber.Ctx) error {
	var in repository.ShiftInput
	if err := ctx.BodyParser(&in); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	now, err := c.repo.WallNow(ctx.Context())
	if err != nil {
		return shiftError(ctx, err)
	}
	s, err := c.repo.UpdateShift(ctx.Context(), ctx.Params("id"), in, now)
	if err != nil {
		return shiftError(ctx, err)
	}
	return response.Success(ctx, s)
}

// Delete handles DELETE /admin/shifts/:id.
func (c *ShiftController) Delete(ctx *fiber.Ctx) error {
	now, err := c.repo.WallNow(ctx.Context())
	if err != nil {
		return shiftError(ctx, err)
	}
	if err := c.repo.DeleteShift(ctx.Context(), ctx.Params("id"), now); err != nil {
		return shiftError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"deleted": true})
}

// FleetMode handles PUT /admin/shifts/fleets/:id {"own_shifts": bool}.
func (c *ShiftController) FleetMode(ctx *fiber.Ctx) error {
	var in struct {
		OwnShifts *bool `json:"own_shifts"`
	}
	if err := ctx.BodyParser(&in); err != nil || in.OwnShifts == nil {
		return response.BadRequest(ctx, "own_shifts is required")
	}
	now, err := c.repo.WallNow(ctx.Context())
	if err != nil {
		return shiftError(ctx, err)
	}
	if err := c.repo.SetFleetMode(ctx.Context(), userID(ctx), ctx.Params("id"), *in.OwnShifts, now); err != nil {
		return shiftError(ctx, err)
	}
	v, err := c.repo.FleetForAdmin(ctx.Context(), ctx.Params("id"))
	if err != nil {
		return shiftError(ctx, err)
	}
	return response.Success(ctx, v)
}

// RiderWeek handles GET /delivery/shift-week.
func (c *ShiftController) RiderWeek(ctx *fiber.Ctx) error {
	now, err := c.repo.WallNow(ctx.Context())
	if err != nil {
		return shiftError(ctx, err)
	}
	v, err := c.repo.RiderWeek(ctx.Context(), userID(ctx), now)
	if err != nil {
		return shiftError(ctx, err)
	}
	return response.Success(ctx, v)
}

type shiftDateInput struct {
	Date string `json:"date"`
}

// Book handles POST /delivery/shift-week/:shiftId/book {"date": "YYYY-MM-DD"}.
func (c *ShiftController) Book(ctx *fiber.Ctx) error {
	return c.riderChange(ctx, c.repo.Book)
}

// Cancel handles POST /delivery/shift-week/:shiftId/cancel {"date": ...}.
func (c *ShiftController) Cancel(ctx *fiber.Ctx) error {
	return c.riderChange(ctx, c.repo.CancelBooking)
}

func (c *ShiftController) riderChange(ctx *fiber.Ctx, do func(ctx context.Context, rider, shift, date string, now time.Time) error) error {
	var in shiftDateInput
	if err := ctx.BodyParser(&in); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	now, err := c.repo.WallNow(ctx.Context())
	if err != nil {
		return shiftError(ctx, err)
	}
	if err := do(ctx.Context(), userID(ctx), ctx.Params("shiftId"), in.Date, now); err != nil {
		return shiftError(ctx, err)
	}
	v, err := c.repo.RiderWeek(ctx.Context(), userID(ctx), now)
	if err != nil {
		return shiftError(ctx, err)
	}
	return response.Success(ctx, v)
}

// FleetWeek handles GET /delivery-vendor/shift-week.
func (c *ShiftController) FleetWeek(ctx *fiber.Ctx) error {
	now, err := c.repo.WallNow(ctx.Context())
	if err != nil {
		return shiftError(ctx, err)
	}
	v, err := c.repo.FleetWeek(ctx.Context(), userID(ctx), now)
	if err != nil {
		return shiftError(ctx, err)
	}
	return response.Success(ctx, v)
}
