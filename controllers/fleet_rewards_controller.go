package controllers

import (
	"errors"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// FleetRewardsController lets a fleet owner set rewards for their riders and
// shows riders what their fleet offers.
type FleetRewardsController struct {
	repo *repository.FleetRewardsRepository
}

func NewFleetRewardsController(repo *repository.FleetRewardsRepository) *FleetRewardsController {
	return &FleetRewardsController{repo: repo}
}

// Get handles GET /delivery-vendor/rewards: the settings and this week.
func (c *FleetRewardsController) Get(ctx *fiber.Ctx) error {
	uid, _ := ctx.Locals("user_id").(string)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	fr, wk, err := c.repo.Week(ctx.Context(), uid)
	if errors.Is(err, repository.ErrNoFleet) {
		return response.NotFound(ctx, "no fleet")
	}
	if err != nil {
		return response.InternalError(ctx, "could not load rewards")
	}
	return response.Success(ctx, fiber.Map{"settings": fr, "week": wk})
}

// Save handles PUT /delivery-vendor/rewards.
func (c *FleetRewardsController) Save(ctx *fiber.Ctx) error {
	uid, _ := ctx.Locals("user_id").(string)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	var in repository.FleetRewards
	if err := ctx.BodyParser(&in); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	fr, err := c.repo.Save(ctx.Context(), uid, in)
	switch {
	case errors.Is(err, repository.ErrInvalidRewards):
		return response.BadRequest(ctx, err.Error())
	case errors.Is(err, repository.ErrNoFleet):
		return response.NotFound(ctx, "no fleet")
	case err != nil:
		return response.InternalError(ctx, "could not save rewards")
	}
	return response.Success(ctx, fr)
}

// ForRider handles GET /delivery/rewards: the rider's fleet rewards and their
// own progress. A rider without a fleet gets rewards switched off.
func (c *FleetRewardsController) ForRider(ctx *fiber.Ctx) error {
	uid, _ := ctx.Locals("user_id").(string)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	rr, err := c.repo.ForRider(ctx.Context(), uid)
	if errors.Is(err, repository.ErrNoFleet) {
		return response.Success(ctx, fiber.Map{"enabled": false, "no_fleet": true})
	}
	if err != nil {
		return response.InternalError(ctx, "could not load rewards")
	}
	return response.Success(ctx, rr)
}
