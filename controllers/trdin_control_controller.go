package controllers

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// TrdinControlController: Trdin's final say. Admin watches live orders and
// steps in (give to a rider, offer again, take off a rider, cancel and
// refund), sets the order rules, and acts on partners (warn, suspend, stop
// orders, hold payouts, remove from fleet) and decides appeals. Partners see
// Trdin's notices, acknowledge warnings and appeal. Fleets take an order off
// their rider and suspend or reinstate riders within Trdin's decisions;
// stores ask Trdin for a rider. Errors carry a code the app turns into its
// own words.
type TrdinControlController struct {
	orders  *repository.OrderControlRepository
	actions *repository.PartnerActionsRepository
}

func NewTrdinControlController(orders *repository.OrderControlRepository, actions *repository.PartnerActionsRepository) *TrdinControlController {
	return &TrdinControlController{orders: orders, actions: actions}
}

func controlError(ctx *fiber.Ctx, err error) error {
	codes := []struct {
		err    error
		status int
		code   string
	}{
		{repository.ErrOrderNotFound, fiber.StatusNotFound, "ORDER_NOT_FOUND"},
		{repository.ErrOrderClosed, fiber.StatusConflict, "ORDER_CLOSED"},
		{repository.ErrOrderHasRider, fiber.StatusConflict, "ORDER_HAS_RIDER"},
		{repository.ErrOrderNoRider, fiber.StatusConflict, "ORDER_NO_RIDER"},
		{repository.ErrOrderNotReady, fiber.StatusConflict, "ORDER_NOT_READY"},
		{repository.ErrRiderNotAvailable, fiber.StatusConflict, "RIDER_NOT_AVAILABLE"},
		{repository.ErrBadCancel, fiber.StatusBadRequest, "CANCEL_INVALID"},
		{repository.ErrNotYourOrder, fiber.StatusForbidden, "NOT_YOUR_ORDER"},
		{repository.ErrNotYourRider, fiber.StatusForbidden, "NOT_YOUR_RIDER"},
		{repository.ErrBadRules, fiber.StatusBadRequest, "RULES_INVALID"},
		{repository.ErrBadOrderFilter, fiber.StatusBadRequest, "FILTER_INVALID"},
		{repository.ErrPartnerNotFound, fiber.StatusNotFound, "PARTNER_NOT_FOUND"},
		{repository.ErrBadAction, fiber.StatusBadRequest, "ACTION_INVALID"},
		{repository.ErrActionLive, fiber.StatusConflict, "ACTION_LIVE"},
		{repository.ErrActionNotFound, fiber.StatusNotFound, "ACTION_NOT_FOUND"},
		{repository.ErrActionClosed, fiber.StatusConflict, "ACTION_CLOSED"},
		{repository.ErrAlreadyAppealed, fiber.StatusConflict, "ALREADY_APPEALED"},
		{repository.ErrNotAppealable, fiber.StatusConflict, "NOT_APPEALABLE"},
		{repository.ErrNoAppeal, fiber.StatusConflict, "NO_APPEAL"},
		{repository.ErrTrdinDecision, fiber.StatusForbidden, "TRDIN_DECISION"},
		{repository.ErrOverruledByTrdin, fiber.StatusForbidden, "OVERRULED_BY_TRDIN"},
		{repository.ErrRiderHoldsOrder, fiber.StatusConflict, "RIDER_HOLDS_ORDER"},
	}
	for _, c := range codes {
		if errors.Is(err, c.err) {
			return response.Error(ctx, c.status, c.code, err.Error())
		}
	}
	return response.InternalError(ctx, "could not complete this")
}

// ---------------------------------------------------------------- live orders

// Live handles GET /admin/live-orders.
func (c *TrdinControlController) Live(ctx *fiber.Ctx) error {
	now, err := c.orders.WallNow(ctx.Context())
	if err != nil {
		return controlError(ctx, err)
	}
	v, err := c.orders.Live(ctx.Context(), now)
	if err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, v)
}

// Order handles GET /admin/live-orders/:id.
func (c *TrdinControlController) Order(ctx *fiber.Ctx) error {
	now, err := c.orders.WallNow(ctx.Context())
	if err != nil {
		return controlError(ctx, err)
	}
	v, err := c.orders.Order(ctx.Context(), ctx.Params("id"), now)
	if err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, v)
}

// Orders handles GET /admin/orders?q=&filter=all|live|delivered|cancelled|refunds&before=&limit=
// — every order on Trdin, newest first, found by number, phone, customer or
// store. before is next_before from the previous page.
func (c *TrdinControlController) Orders(ctx *fiber.Ctx) error {
	now, err := c.orders.WallNow(ctx.Context())
	if err != nil {
		return controlError(ctx, err)
	}
	in := repository.AdminOrderSearch{Query: ctx.Query("q"), Filter: ctx.Query("filter")}
	if v := ctx.Query("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return response.BadRequest(ctx, "limit must be a positive number")
		}
		in.Limit = n
	}
	if v := ctx.Query("before"); v != "" {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			return response.BadRequest(ctx, "before must be a time like 2026-12-11T10:02:00Z")
		}
		in.Before = &t
	}
	v, err := c.orders.SearchOrders(ctx.Context(), in, now)
	if err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, v)
}

// OnlineRiders handles GET /admin/live-orders/:id/riders.
func (c *TrdinControlController) OnlineRiders(ctx *fiber.Ctx) error {
	v, err := c.orders.OnlineRiders(ctx.Context(), ctx.Params("id"))
	if err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, v)
}

// afterStep answers an admin step on an order with the order as it is now.
func (c *TrdinControlController) afterStep(ctx *fiber.Ctx, err error) error {
	if err != nil {
		return controlError(ctx, err)
	}
	return c.Order(ctx)
}

// Assign handles POST /admin/live-orders/:id/assign {rider_id}.
func (c *TrdinControlController) Assign(ctx *fiber.Ctx) error {
	var in struct {
		RiderID string `json:"rider_id"`
	}
	if err := ctx.BodyParser(&in); err != nil || strings.TrimSpace(in.RiderID) == "" {
		return response.Error(ctx, fiber.StatusBadRequest, "RIDER_REQUIRED", "pick a rider")
	}
	return c.afterStep(ctx, c.orders.Assign(ctx.Context(), userID(ctx), ctx.Params("id"), in.RiderID))
}

// Reoffer handles POST /admin/live-orders/:id/reoffer.
func (c *TrdinControlController) Reoffer(ctx *fiber.Ctx) error {
	return c.afterStep(ctx, c.orders.Reoffer(ctx.Context(), userID(ctx), ctx.Params("id")))
}

// Release handles POST /admin/live-orders/:id/release.
func (c *TrdinControlController) Release(ctx *fiber.Ctx) error {
	return c.afterStep(ctx, c.orders.Release(ctx.Context(), userID(ctx), ctx.Params("id")))
}

// Cancel handles POST /admin/live-orders/:id/cancel.
func (c *TrdinControlController) Cancel(ctx *fiber.Ctx) error {
	var in repository.CancelInput
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "CANCEL_INVALID", "invalid input")
	}
	return c.afterStep(ctx, c.orders.Cancel(ctx.Context(), userID(ctx), ctx.Params("id"), in))
}

// Rules handles GET /admin/order-rules.
func (c *TrdinControlController) Rules(ctx *fiber.Ctx) error {
	v, err := c.orders.Rules(ctx.Context())
	if err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, v)
}

// SaveRules handles PUT /admin/order-rules.
func (c *TrdinControlController) SaveRules(ctx *fiber.Ctx) error {
	var in repository.OrderRules
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "RULES_INVALID", "invalid input")
	}
	v, err := c.orders.SaveRules(ctx.Context(), userID(ctx), in)
	if err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, v)
}

// AskForRider handles POST /vendor/orders/:id/ask-rider (the store).
func (c *TrdinControlController) AskForRider(ctx *fiber.Ctx) error {
	if err := c.orders.AskForRider(ctx.Context(), userID(ctx), ctx.Params("id")); err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"asked": true})
}

// FleetRelease handles POST /delivery-vendor/riders/:id/release-order: the
// fleet takes the order off its rider so another rider can take it.
func (c *TrdinControlController) FleetRelease(ctx *fiber.Ctx) error {
	id, err := c.orders.FleetRelease(ctx.Context(), userID(ctx), ctx.Params("id"))
	if err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"order_id": id})
}

// ---------------------------------------------------------------- partners

// Act handles POST /admin/partner-control/:type/:id.
func (c *TrdinControlController) Act(ctx *fiber.Ctx) error {
	var in repository.ActInput
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "ACTION_INVALID", "invalid input")
	}
	v, err := c.actions.Act(ctx.Context(), userID(ctx), ctx.Params("type"), ctx.Params("id"), in)
	if err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, v)
}

// History handles GET /admin/partner-control/:type/:id: the partner and
// their history.
func (c *TrdinControlController) History(ctx *fiber.Ctx) error {
	v, err := c.actions.Control(ctx.Context(), ctx.Params("type"), ctx.Params("id"))
	if err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, v)
}

// Partners handles GET /admin/partner-control: every store, fleet and
// rider with what Trdin has in force.
func (c *TrdinControlController) Partners(ctx *fiber.Ctx) error {
	v, err := c.actions.Partners(ctx.Context())
	if err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, v)
}

// Lift handles POST /admin/partner-actions/:id/lift.
func (c *TrdinControlController) Lift(ctx *fiber.Ctx) error {
	if err := c.actions.Lift(ctx.Context(), userID(ctx), ctx.Params("id")); err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"lifted": true})
}

// Appeals handles GET /admin/appeals.
func (c *TrdinControlController) Appeals(ctx *fiber.Ctx) error {
	v, err := c.actions.Appeals(ctx.Context())
	if err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, v)
}

// Decide handles POST /admin/appeals/:id/decide {reinstate}.
func (c *TrdinControlController) Decide(ctx *fiber.Ctx) error {
	var in struct {
		Reinstate *bool `json:"reinstate"`
	}
	if err := ctx.BodyParser(&in); err != nil || in.Reinstate == nil {
		return response.Error(ctx, fiber.StatusBadRequest, "ACTION_INVALID", "choose keep or reinstate")
	}
	if err := c.actions.DecideAppeal(ctx.Context(), userID(ctx), ctx.Params("id"), *in.Reinstate); err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"decided": true})
}

// Notices handles GET /partner/notices: what Trdin (or the rider's fleet)
// has in force on the signed-in partner.
func (c *TrdinControlController) Notices(ctx *fiber.Ctx) error {
	v, err := c.actions.Notices(ctx.Context(), userID(ctx))
	if err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, v)
}

// Acknowledge handles POST /partner/notices/:id/acknowledge.
func (c *TrdinControlController) Acknowledge(ctx *fiber.Ctx) error {
	if err := c.actions.Acknowledge(ctx.Context(), userID(ctx), ctx.Params("id")); err != nil {
		return controlError(ctx, err)
	}
	return c.Notices(ctx)
}

// Appeal handles POST /partner/notices/:id/appeal {text}.
func (c *TrdinControlController) Appeal(ctx *fiber.Ctx) error {
	var in struct {
		Text string `json:"text"`
	}
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "ACTION_INVALID", "invalid input")
	}
	if err := c.actions.Appeal(ctx.Context(), userID(ctx), ctx.Params("id"), in.Text); err != nil {
		return controlError(ctx, err)
	}
	return c.Notices(ctx)
}

// FleetSuspend handles POST /delivery-vendor/riders/:id/suspend {reason}.
func (c *TrdinControlController) FleetSuspend(ctx *fiber.Ctx) error {
	var in struct {
		Reason string `json:"reason"`
	}
	if err := ctx.BodyParser(&in); err != nil {
		return response.Error(ctx, fiber.StatusBadRequest, "ACTION_INVALID", "give a reason")
	}
	if err := c.actions.FleetSuspendRider(ctx.Context(), userID(ctx), ctx.Params("id"), in.Reason); err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"message": "Rider suspended"})
}

// FleetReinstate handles POST /delivery-vendor/riders/:id/reinstate.
func (c *TrdinControlController) FleetReinstate(ctx *fiber.Ctx) error {
	if err := c.actions.FleetReinstateRider(ctx.Context(), userID(ctx), ctx.Params("id")); err != nil {
		return controlError(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"message": "Rider reinstated"})
}
