package controllers

import (
	"log"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// AdminReportsController serves admin's Reports.
type AdminReportsController struct {
	repo *repository.AdminReportsRepository
}

func NewAdminReportsController(repo *repository.AdminReportsRepository) *AdminReportsController {
	return &AdminReportsController{repo: repo}
}

// Report handles GET /admin/reports?period=today|7d|30d|month (default 30d).
func (c *AdminReportsController) Report(ctx *fiber.Ctx) error {
	period := ctx.Query("period", "30d")
	if !repository.ReportPeriods[period] {
		return response.BadRequest(ctx, "period must be today, 7d, 30d or month")
	}
	r, err := c.repo.Report(ctx.Context(), period)
	if err != nil {
		log.Printf("admin reports: %v", err)
		return response.InternalError(ctx, "could not load the reports")
	}
	return response.Success(ctx, r)
}
