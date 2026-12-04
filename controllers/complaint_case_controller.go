package controllers

import (
	"errors"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// ComplaintCaseController serves complaints to the partner who sold the
// order: the list, one complaint, and the two ways to answer it (refund, or
// ask Trdin).
type ComplaintCaseController struct {
	cases  *repository.ComplaintCaseRepository
	vendor *repository.VendorSupportRepository
}

func NewComplaintCaseController(cases *repository.ComplaintCaseRepository, vendor *repository.VendorSupportRepository) *ComplaintCaseController {
	return &ComplaintCaseController{cases: cases, vendor: vendor}
}

func (c *ComplaintCaseController) scope(ctx *fiber.Ctx) (repository.VendorScope, string, error) {
	uid, _ := ctx.Locals("user_id").(string)
	if uid == "" {
		return repository.VendorScope{}, "", errors.New("authentication required")
	}
	s, err := c.vendor.GetVendorScope(ctx.Context(), uid)
	return s, uid, err
}

func caseError(ctx *fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, repository.ErrCaseNotFound):
		return response.NotFound(ctx, "complaint not found")
	case errors.Is(err, repository.ErrCaseClosed), errors.Is(err, repository.ErrBadRefund):
		return response.BadRequest(ctx, err.Error())
	}
	return response.InternalError(ctx, "could not update the complaint")
}

// PartnerCases handles GET /vendor/complaints?stage=open|with_trdin|resolved.
func (c *ComplaintCaseController) PartnerCases(ctx *fiber.Ctx) error {
	s, _, err := c.scope(ctx)
	if err != nil {
		return response.Unauthorized(ctx, "authentication required")
	}
	list, err := c.cases.PartnerCases(ctx.Context(), s, ctx.Query("stage"))
	if err != nil {
		return response.InternalError(ctx, "could not load complaints")
	}
	return response.Success(ctx, list)
}

// PartnerCase handles GET /vendor/complaints/:id.
func (c *ComplaintCaseController) PartnerCase(ctx *fiber.Ctx) error {
	s, _, err := c.scope(ctx)
	if err != nil {
		return response.Unauthorized(ctx, "authentication required")
	}
	cc, err := c.cases.PartnerCase(ctx.Context(), s, ctx.Params("id"))
	if err != nil {
		return caseError(ctx, err)
	}
	return response.Success(ctx, cc)
}

// PartnerRefund handles POST /vendor/complaints/:id/refund {amount, reply}.
func (c *ComplaintCaseController) PartnerRefund(ctx *fiber.Ctx) error {
	s, uid, err := c.scope(ctx)
	if err != nil {
		return response.Unauthorized(ctx, "authentication required")
	}
	var body struct {
		Amount float64 `json:"amount"`
		Reply  string  `json:"reply"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if err := c.cases.PartnerRefund(ctx.Context(), s, ctx.Params("id"), uid, body.Amount, body.Reply); err != nil {
		return caseError(ctx, err)
	}
	return response.SuccessWithMessage(ctx, "refunded", nil)
}

// PartnerAskTrdin handles POST /vendor/complaints/:id/ask-trdin {reply}.
func (c *ComplaintCaseController) PartnerAskTrdin(ctx *fiber.Ctx) error {
	s, uid, err := c.scope(ctx)
	if err != nil {
		return response.Unauthorized(ctx, "authentication required")
	}
	var body struct {
		Reply string `json:"reply"`
	}
	_ = ctx.BodyParser(&body)
	if err := c.cases.PartnerAskTrdin(ctx.Context(), s, ctx.Params("id"), uid, body.Reply); err != nil {
		return caseError(ctx, err)
	}
	return response.SuccessWithMessage(ctx, "sent to Trdin", nil)
}
