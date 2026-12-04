package controllers

import (
	"errors"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// PUT /vendor/products/order  { ids: [...] } — the partner's dragged order
// for one category's dishes. Every dish must be theirs (admins may reorder
// any).
func (c *ProductOptionsController) SaveOrder(ctx *fiber.Ctx) error {
	var body struct {
		IDs []string `json:"ids"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if len(body.IDs) == 0 || len(body.IDs) > repository.MaxReorderProducts {
		return response.BadRequest(ctx, "send the dishes in their new order")
	}
	for _, id := range body.IDs {
		if ok, err := c.canEdit(ctx, id); !ok {
			return err
		}
	}
	if err := c.products.SetProductOrder(ctx.Context(), body.IDs); err != nil {
		if errors.Is(err, repository.ErrInvalidProductOrder) {
			return response.BadRequest(ctx, err.Error())
		}
		return response.InternalError(ctx, "could not save the order")
	}
	return response.Success(ctx, fiber.Map{"saved": len(body.IDs)})
}
