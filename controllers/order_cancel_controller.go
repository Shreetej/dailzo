package controllers

import (
	"errors"
	"fmt"
	"log"
	"strings"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// OrderCancelController: a customer cancels an order before the store
// accepts it, or afterwards asks Trdin to, which lands in the support chat
// for an agent to decide; support staff then cancel within their refund
// limit.
type OrderCancelController struct {
	orders *repository.OrderControlRepository
	chats  *repository.SupportRepository
	store  *repository.StorefrontRepository
}

func NewOrderCancelController(orders *repository.OrderControlRepository, chats *repository.SupportRepository,
	store *repository.StorefrontRepository) *OrderCancelController {
	return &OrderCancelController{orders: orders, chats: chats, store: store}
}

func cancelError(ctx *fiber.Ctx, err error) error {
	codes := []struct {
		err    error
		status int
		code   string
	}{
		{repository.ErrBadCancelReason, fiber.StatusBadRequest, "CANCEL_REASON"},
		{repository.ErrStoreAccepted, fiber.StatusConflict, "STORE_ACCEPTED"},
		{repository.ErrNotAcceptedYet, fiber.StatusConflict, "NOT_ACCEPTED_YET"},
		{repository.ErrPickedUp, fiber.StatusConflict, "PICKED_UP"},
		{repository.ErrOverLimit, fiber.StatusForbidden, "OVER_LIMIT"},
		{repository.ErrStockTooLate, fiber.StatusConflict, "STOCK_TOO_LATE"},
		{repository.ErrStockAskOpen, fiber.StatusConflict, "STOCK_ASK_OPEN"},
		{repository.ErrStockNotOnIt, fiber.StatusBadRequest, "STOCK_NOT_ON_ORDER"},
		{repository.ErrNoStockAsk, fiber.StatusConflict, "NO_STOCK_ASK"},
		{repository.ErrNothingLeft, fiber.StatusConflict, "NOTHING_LEFT"},
		{repository.ErrBadStockAnswer, fiber.StatusBadRequest, "STOCK_ANSWER"},
	}
	for _, c := range codes {
		if errors.Is(err, c.err) {
			return response.Error(ctx, c.status, c.code, err.Error())
		}
	}
	return controlError(ctx, err)
}

// Cancel handles POST /orders/:id/cancel {reason}: the customer's own
// cancel, free until the store accepts.
func (c *OrderCancelController) Cancel(ctx *fiber.Ctx) error {
	var in struct {
		Reason string `json:"reason"`
	}
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "CANCEL_REASON", "invalid input")
	}
	if err := c.orders.CustomerCancel(ctx.Context(), userID(ctx), ctx.Params("id"), in.Reason); err != nil {
		return cancelError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"id": ctx.Params("id"), "status": "cancelled"})
}

// AskCancel handles POST /orders/:id/ask-cancel {reason, note}: after the
// store accepts, the request goes into the customer's support chat (the
// customer's own words, then Trdin's reply) and on to the support team.
func (c *OrderCancelController) AskCancel(ctx *fiber.Ctx) error {
	var in struct {
		Reason string `json:"reason"`
		Note   string `json:"note"`
	}
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "CANCEL_REASON", "invalid input")
	}
	uid, orderID := userID(ctx), ctx.Params("id")
	ask, err := c.orders.AskToCancel(ctx.Context(), uid, orderID, in.Reason, in.Note)
	if err != nil {
		return cancelError(ctx, err)
	}
	conv, err := c.chats.OpenConversation(ctx.Context(), uid)
	if err != nil {
		log.Printf("ask to cancel %s: open chat: %v", orderID, err)
		return response.InternalError(ctx, "Your request is saved, but the chat could not be opened")
	}
	if ask.Already {
		return response.Success(ctx, fiber.Map{"conversation_id": conv.ID, "already": true})
	}
	if err := c.chats.SetOrder(ctx.Context(), conv.ID, orderID); err != nil {
		log.Printf("ask to cancel %s: tie chat to order: %v", orderID, err)
	}
	lang := languageOf(ctx.Get(fiber.HeaderAcceptLanguage))
	body := fmt.Sprintf(botText(lang, "cancel_ask_msg"), ask.OrderNo, botText(lang, "r_"+in.Reason))
	if note := strings.TrimSpace(in.Note); note != "" {
		body += "\n" + note
	}
	meta := map[string]any{"kind": "cancel_request", "order_id": orderID, "reason": in.Reason}
	if _, err := c.chats.AddMessage(ctx.Context(), repository.SupportMessage{ConversationID: conv.ID, Sender: "customer",
		SenderID: uid, Body: body, Meta: meta}); err != nil {
		log.Printf("ask to cancel %s: customer message: %v", orderID, err)
		return response.InternalError(ctx, "Your request is saved, but the chat could not be updated")
	}
	if _, err := c.chats.AddMessage(ctx.Context(), repository.SupportMessage{ConversationID: conv.ID, Sender: "bot",
		Body: fmt.Sprintf(botText(lang, "cancel_asked"), ask.OrderNo), Meta: map[string]any{"order_id": orderID}}); err != nil {
		log.Printf("ask to cancel %s: reply: %v", orderID, err)
	}
	if err := c.chats.HandOff(ctx.Context(), conv.ID); err != nil {
		log.Printf("ask to cancel %s: hand off: %v", orderID, err)
		return response.InternalError(ctx, "Your request is saved, but the support team could not be reached")
	}
	return response.Success(ctx, fiber.Map{"conversation_id": conv.ID, "already": false})
}

// DeskCancel handles POST /desk/orders/:id/cancel (agents, supervisors,
// admin): Trdin's Cancel and refund, with a refund at most the caller's
// desk limit.
func (c *OrderCancelController) DeskCancel(ctx *fiber.Ctx) error {
	var in repository.CancelInput
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "CANCEL_INVALID", "invalid input")
	}
	limit, ok := ctx.Locals("desk_limit").(float64)
	if !ok {
		return response.Forbidden(ctx, "Trdin team only")
	}
	if err := c.orders.DeskCancel(ctx.Context(), userID(ctx), limit, ctx.Params("id"), in); err != nil {
		return cancelError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"id": ctx.Params("id"), "status": "cancelled"})
}

// OutOfStock handles POST /orders/:order_id/out-of-stock {product_ids}: the
// store selling the order ran out of these items. The customer is asked to
// go on without them or cancel; the answer shows the bill they'd pay.
func (c *OrderCancelController) OutOfStock(ctx *fiber.Ctx) error {
	var in struct {
		ProductIDs []string `json:"product_ids"`
	}
	if err := ctx.BodyParser(&in); err != nil || len(in.ProductIDs) == 0 {
		return response.Error(ctx, fiber.StatusBadRequest, "STOCK_NOT_ON_ORDER", "pick the items that ran out")
	}
	uid, orderID := userID(ctx), ctx.Params("order_id")
	found, seller, _, err := c.store.OrderActor(ctx.Context(), orderID, uid)
	if err != nil {
		log.Printf("item ran out %s: %v", orderID, err)
		return response.InternalError(ctx, "could not check the order")
	}
	if !found {
		return response.NotFound(ctx, "order not found")
	}
	if !seller {
		return response.Forbidden(ctx, "only the store selling this order can say an item ran out")
	}
	ask, err := c.orders.AskOutOfStock(ctx.Context(), uid, orderID, in.ProductIDs)
	if err != nil {
		return cancelError(ctx, err)
	}
	return response.Success(ctx, ask)
}

// AnswerOutOfStock handles POST /orders/:id/out-of-stock/answer {answer}:
// the customer goes on without the items (go_on) or cancels free (cancel).
func (c *OrderCancelController) AnswerOutOfStock(ctx *fiber.Ctx) error {
	var in struct {
		Answer string `json:"answer"`
	}
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "STOCK_ANSWER", "invalid input")
	}
	if err := c.orders.AnswerOutOfStock(ctx.Context(), userID(ctx), ctx.Params("id"), in.Answer); err != nil {
		return cancelError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"id": ctx.Params("id"), "answer": in.Answer})
}
