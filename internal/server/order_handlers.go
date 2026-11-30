package server

import (
	"dailzo/internal/api"
	"dailzo/models"
	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// GetOrders handles GET /orders
func (s *Server) GetOrders(c *fiber.Ctx, params api.GetOrdersParams) error {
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

	// Same rule as PATCH /vendor/orders/:id/status: the seller, its rider for
	// delivery steps, or an admin. This used to accept any signed-in account.
	userType, _ := c.Locals("user_type").(string)
	found, seller, rider, err := s.orderRepo.OrderActor(c.Context(), orderId, getUserIDFromContext(c))
	if err != nil {
		return response.InternalError(c, "Failed to update order status")
	}
	if !found {
		return response.NotFound(c, "Order not found")
	}
	if !repository.OrderStatusAllowed(seller, rider, userType, status) {
		return response.Forbidden(c, "You can't change this order's status")
	}

	err = s.orderRepo.UpdateOrderStatus(c.Context(), orderId, status)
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

	// Only the seller, a delivery fleet or an admin assigns a rider; this used
	// to accept any signed-in account.
	userType, _ := c.Locals("user_type").(string)
	if userType != "admin" && userType != "delivery_vendor" {
		found, seller, _, err := s.orderRepo.OrderActor(c.Context(), orderId, getUserIDFromContext(c))
		if err != nil {
			return response.InternalError(c, "Failed to assign delivery person")
		}
		if !found {
			return response.NotFound(c, "Order not found")
		}
		if !seller {
			return response.Forbidden(c, "You can't assign a rider to this order")
		}
	}

	// Verify delivery person exists
	_, err := s.deliveryRepo.GetProfileByID(c.Context(), *req.DeliveryPersonId)
	if err != nil {
		return response.BadRequest(c, "Delivery person not found")
	}

	err = s.orderRepo.AssignDeliveryPerson(c.Context(), orderId, *req.DeliveryPersonId)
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
