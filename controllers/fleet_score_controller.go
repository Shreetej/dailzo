package controllers

import (
	"errors"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// FleetScoreController serves a fleet's Best riders, each rider's scorecard,
// and the complaints on its riders' deliveries.
type FleetScoreController struct {
	scores *repository.FleetScoreRepository
	cases  *repository.ComplaintCaseRepository
}

func NewFleetScoreController(scores *repository.FleetScoreRepository, cases *repository.ComplaintCaseRepository) *FleetScoreController {
	return &FleetScoreController{scores: scores, cases: cases}
}

func period(ctx *fiber.Ctx) string {
	switch p := ctx.Query("period"); p {
	case "month", "all":
		return p
	}
	return "week"
}

// BestRiders handles GET /delivery-vendor/best-riders?period=week|month|all.
func (c *FleetScoreController) BestRiders(ctx *fiber.Ctx) error {
	uid, _ := ctx.Locals("user_id").(string)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	list, err := c.scores.FleetScores(ctx.Context(), uid, period(ctx))
	if err != nil {
		return response.InternalError(ctx, "could not rank riders")
	}
	return response.Success(ctx, list)
}

// RiderScore handles GET /delivery-vendor/riders/:id/score?period=.
func (c *FleetScoreController) RiderScore(ctx *fiber.Ctx) error {
	uid, _ := ctx.Locals("user_id").(string)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	s, err := c.scores.RiderScorecard(ctx.Context(), uid, ctx.Params("id"), period(ctx))
	if errors.Is(err, repository.ErrRiderNotInFleet) {
		return response.NotFound(ctx, err.Error())
	}
	if err != nil {
		return response.InternalError(ctx, "could not load the rider")
	}
	return response.Success(ctx, s)
}

// Cases handles GET /delivery-vendor/cases?stage= — complaints on deliveries
// by the fleet's riders, in the shape every complaint screen uses.
func (c *FleetScoreController) Cases(ctx *fiber.Ctx) error {
	uid, _ := ctx.Locals("user_id").(string)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	list, err := c.cases.FleetCases(ctx.Context(), uid, ctx.Query("stage"))
	if err != nil {
		return response.InternalError(ctx, "could not load complaints")
	}
	return response.Success(ctx, list)
}
