package controllers

import (
	"errors"
	"log"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// RefundDeskController: support decides customers' refund requests, the
// customer takes an approved refund as Trdin credit or a bank transfer,
// admin sends bank transfers; and the customer's Trdin credit.
type RefundDeskController struct{ repo *repository.RefundDesk }

func NewRefundDeskController(repo *repository.RefundDesk) *RefundDeskController {
	return &RefundDeskController{repo: repo}
}

func refundError(ctx *fiber.Ctx, err error) error {
	var iban *repository.IBANError
	if errors.As(err, &iban) {
		return response.ErrorWithDetails(ctx, fiber.StatusBadRequest, "IBAN_INVALID", iban.En,
			[]response.ErrorDetail{{Field: "ar", Message: iban.Ar}})
	}
	codes := []struct {
		err    error
		status int
		code   string
	}{
		{repository.ErrRefundNotFound, fiber.StatusNotFound, "REFUND_NOT_FOUND"},
		{repository.ErrRefundDecided, fiber.StatusConflict, "REFUND_DECIDED"},
		{repository.ErrRefundNotChosen, fiber.StatusConflict, "REFUND_WRONG_STEP"},
		{repository.ErrRefundTooMuch, fiber.StatusBadRequest, "REFUND_TOO_MUCH"},
		{repository.ErrRefundPayer, fiber.StatusBadRequest, "REFUND_PAYER"},
		{repository.ErrRefundMethod, fiber.StatusBadRequest, "REFUND_METHOD"},
		{repository.ErrAccountName, fiber.StatusBadRequest, "ACCOUNT_NAME"},
		{repository.ErrBankReference, fiber.StatusBadRequest, "BANK_REFERENCE"},
		{repository.ErrRefundGateway, fiber.StatusConflict, "REFUND_TO_CARD"},
		{repository.ErrOverLimit, fiber.StatusForbidden, "OVER_LIMIT"},
		{repository.ErrBadRefund, fiber.StatusBadRequest, "REFUND_INVALID"},
		{repository.ErrInvalidStaff, fiber.StatusBadRequest, "REFUND_INVALID"},
	}
	for _, c := range codes {
		if errors.Is(err, c.err) {
			return response.Error(ctx, c.status, c.code, err.Error())
		}
	}
	log.Printf("refunds: %v", err)
	return response.InternalError(ctx, "could not complete this")
}

// Queue handles GET /desk/refunds?list=to_decide|to_send|done: the list, how
// many each tab holds, and the caller's refund limit (negative: none).
func (c *RefundDeskController) Queue(ctx *fiber.Ctx) error {
	role, _ := ctx.Locals("desk_role").(string)
	limit, _ := ctx.Locals("desk_limit").(float64)
	list, err := c.repo.Queue(ctx.Context(), ctx.Query("list", "to_decide"), role == repository.DeskAdmin)
	if err != nil {
		return refundError(ctx, err)
	}
	counts, err := c.repo.Counts(ctx.Context())
	if err != nil {
		return refundError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"items": list, "counts": counts, "limit": limit})
}

// Decide handles POST /desk/refunds/:id/decide {approve, payer, amount, note}.
func (c *RefundDeskController) Decide(ctx *fiber.Ctx) error {
	var in repository.RefundDecision
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "REFUND_INVALID", "invalid input")
	}
	limit, ok := ctx.Locals("desk_limit").(float64)
	if !ok {
		return response.Forbidden(ctx, "Trdin team only")
	}
	if err := c.repo.Decide(ctx.Context(), userID(ctx), limit, ctx.Params("id"), in); err != nil {
		return refundError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"id": ctx.Params("id")})
}

// MarkSent handles POST /admin/refunds/:id/sent {reference}.
func (c *RefundDeskController) MarkSent(ctx *fiber.Ctx) error {
	var in struct {
		Reference string `json:"reference"`
	}
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "BANK_REFERENCE", "invalid input")
	}
	if err := c.repo.MarkSent(ctx.Context(), userID(ctx), ctx.Params("id"), in.Reference); err != nil {
		return refundError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"id": ctx.Params("id"), "status": repository.RefundSent})
}

// Choose handles POST /refunds/:id/method {method, account_name, iban}: the
// customer takes an approved refund as credit or by bank. Final.
func (c *RefundDeskController) Choose(ctx *fiber.Ctx) error {
	var in repository.RefundChoice
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "REFUND_METHOD", "invalid input")
	}
	v, err := c.repo.Choose(ctx.Context(), userID(ctx), ctx.Params("id"), in)
	if err != nil {
		return refundError(ctx, err)
	}
	return response.Success(ctx, v)
}

// Mine handles GET /my-refunds.
func (c *RefundDeskController) Mine(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	list, err := c.repo.Mine(ctx.Context(), uid)
	if err != nil {
		return refundError(ctx, err)
	}
	return response.Success(ctx, list)
}

// Credit handles GET /my-credit: the customer's Trdin credit.
func (c *RefundDeskController) Credit(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	v, err := c.repo.Credit(ctx.Context(), uid)
	if err != nil {
		return refundError(ctx, err)
	}
	return response.Success(ctx, v)
}
