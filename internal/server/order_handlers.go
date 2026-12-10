package server

import (
	"errors"

	"dailzo/internal/api"
	"dailzo/models"
	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// GetOrders handles GET /orders. It lists every order on the platform, so
// it is admin only; customers, stores and riders have their own lists
// (/my-orders, /vendor/orders, /delivery/...).
func (s *Server) GetOrders(c *fiber.Ctx, params api.GetOrdersParams) error {
	if userType, _ := c.Locals("user_type").(string); userType != "admin" {
		return response.Forbidden(c, "Only Trdin admin can list all orders")
	}
	orders, err := s.orderRepo.GetOrdersWithFilters(c.Context(), params.Status, params.OutletId)
	if err != nil {
		return response.InternalError(c, "Failed to fetch orders")
	}

	if orders == nil {
		orders = []models.Order{}
	}

	return response.Success(c, orders)
}

// PatchOrdersOrderIdStatus handles PATCH /orders/{order_id}/status
func (s *Server) PatchOrdersOrderIdStatus(c *fiber.Ctx, orderId string) error {
	var req map[string]interface{}
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}

	status, ok := req["status"].(string)
	if !ok || status == "" {
		return response.BadRequest(c, "Status is required")
	}

	if !models.IsValidOrderStatus(status) {
		return response.BadRequest(c, "Invalid status value")
	}
	// Cancelling moves money and tells people, which a bare status change
	// doesn't: stores use PATCH /vendor/orders/{id}/status, Trdin the Live
	// orders cancel, customers POST /orders/{id}/cancel.
	if status == "cancelled" {
		return response.Error(c, fiber.StatusConflict, "USE_CANCEL", "cancel the order from its cancel action, not by setting its status")
	}

	// Same rules as PATCH /vendor/orders/:id/status (repository.
	// CheckStatusChange). Picking up and delivering need the pickup and
	// delivery codes, which only that route checks, so riders use it.
	userType, _ := c.Locals("user_type").(string)
	found, seller, rider, err := s.orderRepo.OrderActor(c.Context(), orderId, getUserIDFromContext(c))
	if err != nil {
		return response.InternalError(c, "Failed to update order status")
	}
	if !found {
		return response.NotFound(c, "Order not found")
	}
	steps, err := s.orderRepo.OrderSteps(c.Context(), orderId)
	if err != nil {
		return response.InternalError(c, "Failed to update order status")
	}
	if rider && !seller && userType != "admin" {
		return response.Forbidden(c, "Riders update orders from the rider app")
	}
	// Steps from pickup on need a rider, codes and the cash, which only the
	// vendor route checks: here a store could mark an order picked up with
	// no rider, and admin could deliver it without the cash.
	if r, ok := repository.StatusRank(status); ok && r > repository.ReadyRank {
		return response.Error(c, fiber.StatusConflict, "USE_VENDOR_ROUTE",
			"pickup and delivery are set through PATCH /vendor/orders/{id}/status")
	}
	if steps.WaitBlocks(status) {
		return response.Error(c, fiber.StatusConflict, "WAITING_FOR_CUSTOMER", repository.ErrWaitingForCustomer.Error())
	}
	switch err := repository.CheckStatusChange(steps.Status, status, seller, rider, userType); {
	case errors.Is(err, repository.ErrStatusNotYours):
		return response.Forbidden(c, err.Error())
	case err != nil:
		return response.Error(c, fiber.StatusConflict, "STATUS_OUT_OF_ORDER", err.Error())
	}

	err = s.orderRepo.UpdateOrderStatus(c.Context(), orderId, steps.Status, status)
	if errors.Is(err, repository.ErrStatusChanged) {
		return response.Error(c, fiber.StatusConflict, "STATUS_CHANGED", err.Error())
	}
	if err != nil {
		if err.Error() == "order not found" {
			return response.NotFound(c, "Order not found")
		}
		return response.InternalError(c, "Failed to update order status")
	}

	return response.Success(c, fiber.Map{
		"message": "Order status updated successfully",
		"status":  status,
	})
}

// PostOrdersOrderIdAssignDelivery handles POST /orders/{order_id}/assign-delivery
func (s *Server) PostOrdersOrderIdAssignDelivery(c *fiber.Ctx, orderId string) error {
	var req api.PostOrdersOrderIdAssignDeliveryJSONRequestBody
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}

	if req.DeliveryPersonId == nil || *req.DeliveryPersonId == "" {
		return response.BadRequest(c, "Delivery person ID is required")
	}

	// Only Trdin admin assigns a rider here. Riders take orders themselves,
	// stores ask Trdin for a rider and Trdin reassigns from live orders; this
	// route let any fleet put any rider on any order, even one in progress.
	if userType, _ := c.Locals("user_type").(string); userType != "admin" {
		return response.Forbidden(c, "Only Trdin admin can assign a rider here")
	}

	// The body names the rider's profile; orders keep the rider's user id.
	profile, err := s.deliveryRepo.GetProfileByID(c.Context(), *req.DeliveryPersonId)
	if err != nil {
		return response.BadRequest(c, "Delivery person not found")
	}

	err = s.orderRepo.AssignDeliveryPerson(c.Context(), orderId, profile.UserID)
	if errors.Is(err, repository.ErrStatusChanged) {
		return response.Error(c, fiber.StatusConflict, "NOT_READY_OR_TAKEN", "the order isn't ready, or a rider has it already")
	}
	if err != nil {
		if err.Error() == "order not found" {
			return response.NotFound(c, "Order not found")
		}
		return response.InternalError(c, "Failed to assign delivery person")
	}

	return response.Success(c, fiber.Map{
		"message":            "Delivery person assigned successfully",
		"delivery_person_id": *req.DeliveryPersonId,
	})
}
