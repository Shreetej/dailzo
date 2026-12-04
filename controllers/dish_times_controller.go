package controllers

import (
	"errors"

	"dailzo/models"
	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// PUT /vendor/products/times  { ids: [...], times: {slots, days} | null }
// Limits when customers can order the dishes (one dish, or a whole
// category); null lifts the limit. Every dish must be the caller's (admins
// may change any).
func (c *ProductOptionsController) SaveTimes(ctx *fiber.Ctx) error {
	var body struct {
		IDs   []string          `json:"ids"`
		Times *models.DishTimes `json:"times"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if len(body.IDs) == 0 || len(body.IDs) > repository.MaxReorderProducts {
		return response.BadRequest(ctx, "send the dishes to change")
	}
	for _, id := range body.IDs {
		if ok, err := c.canEdit(ctx, id); !ok {
			return err
		}
	}
	if err := c.products.SetDishTimes(ctx.Context(), body.IDs, body.Times); err != nil {
		if errors.Is(err, models.ErrInvalidDishTimes) {
			return response.BadRequest(ctx, err.Error())
		}
		return response.InternalError(ctx, "could not save the times")
	}
	return response.Success(ctx, fiber.Map{"saved": len(body.IDs)})
}
