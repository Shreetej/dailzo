package controllers

import (
	"errors"
	"log"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// DeliveryAreaController lets Trdin set how far stores deliver.
type DeliveryAreaController struct {
	repo *repository.DeliveryAreaRepository
}

func NewDeliveryAreaController(repo *repository.DeliveryAreaRepository) *DeliveryAreaController {
	return &DeliveryAreaController{repo: repo}
}

// GET /admin/delivery-areas — each country's default distance and every
// store's, stores without a map pin first.
func (c *DeliveryAreaController) Get(ctx *fiber.Ctx) error {
	areas, err := c.repo.Get(ctx.Context())
	if err != nil {
		log.Printf("delivery areas: %v", err)
		return response.InternalError(ctx, "could not read delivery areas")
	}
	return response.Success(ctx, areas)
}

// PUT /admin/delivery-areas/countries/:region  { radius_km, hide_unpinned_stores }
func (c *DeliveryAreaController) SetCountry(ctx *fiber.Ctx) error {
	var body struct {
		RadiusKm     *float64 `json:"radius_km"`
		HideUnpinned bool     `json:"hide_unpinned_stores"`
	}
	if err := ctx.BodyParser(&body); err != nil || body.RadiusKm == nil {
		return response.BadRequest(ctx, "radius_km is required")
	}
	return c.answer(ctx, c.repo.SetCountry(ctx.Context(), ctx.Params("region"), *body.RadiusKm, body.HideUnpinned, userID(ctx)))
}

// PUT /admin/delivery-areas/stores/:id  { radius_km } — null puts the store
// back on its country's distance.
func (c *DeliveryAreaController) SetStore(ctx *fiber.Ctx) error {
	var body struct {
		RadiusKm *float64 `json:"radius_km"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	return c.answer(ctx, c.repo.SetStore(ctx.Context(), ctx.Params("id"), body.RadiusKm))
}

// POST /admin/delivery-areas/stores/:id/ask-pin — tells a store with no map
// pin to add one.
func (c *DeliveryAreaController) AskForPin(ctx *fiber.Ctx) error {
	err := c.repo.AskForPin(ctx.Context(), ctx.Params("id"))
	if errors.Is(err, repository.ErrStoreHasPin) {
		return response.Error(ctx, fiber.StatusConflict, "HAS_PIN", err.Error())
	}
	if err != nil {
		return c.answer(ctx, err)
	}
	return response.SuccessWithMessage(ctx, "asked", nil)
}

func (c *DeliveryAreaController) answer(ctx *fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, repository.ErrBadRadius):
		return response.Error(ctx, fiber.StatusBadRequest, "BAD_RADIUS", err.Error())
	case errors.Is(err, repository.ErrAreaNotFound):
		return response.NotFound(ctx, err.Error())
	case err != nil:
		log.Printf("delivery area: %v", err)
		return response.InternalError(ctx, "could not save the delivery area")
	}
	return response.SuccessWithMessage(ctx, "saved", nil)
}
