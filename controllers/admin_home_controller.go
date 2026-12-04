package controllers

import (
	"errors"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// AdminHomeController serves admin's Home and the page for one partner.
type AdminHomeController struct {
	repo *repository.AdminHomeRepository
}

func NewAdminHomeController(repo *repository.AdminHomeRepository) *AdminHomeController {
	return &AdminHomeController{repo: repo}
}

// Today handles GET /admin/today.
func (c *AdminHomeController) Today(ctx *fiber.Ctx) error {
	t, err := c.repo.Today(ctx.Context())
	if err != nil {
		return response.InternalError(ctx, "could not load today")
	}
	return response.Success(ctx, t)
}

// Partner handles GET /admin/partners/:id/summary.
func (c *AdminHomeController) Partner(ctx *fiber.Ctx) error {
	p, err := c.repo.Partner(ctx.Context(), ctx.Params("id"))
	if errors.Is(err, repository.ErrBusinessNotFound) {
		return response.NotFound(ctx, "partner not found")
	}
	if err != nil {
		return response.InternalError(ctx, "could not load the partner")
	}
	return response.Success(ctx, p)
}
