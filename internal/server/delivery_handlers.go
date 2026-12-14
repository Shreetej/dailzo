package server

import (
	"errors"
	"log"
	"strconv"
	"time"

	"dailzo/internal/api"
	ws "dailzo/internal/websocket"
	"dailzo/models"
	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// PostDeliveryOnboarding handles POST /delivery/onboarding
func (s *Server) PostDeliveryOnboarding(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	var req map[string]interface{}
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}

	profile := &models.DeliveryProfileCreate{
		UserID: userID,
	}

	// Extract fields from request
	if name, ok := req["name"].(string); ok {
		profile.Name = name
	}
	if phone, ok := req["phone"].(string); ok {
		profile.Phone = phone
	}
	if city, ok := req["city"].(string); ok {
		profile.City = city
	}
	if vehicleType, ok := req["vehicle_type"].(string); ok {
		profile.VehicleType = vehicleType
	}
	if vehicleNumber, ok := req["vehicle_number"].(string); ok {
		profile.VehicleNumber = vehicleNumber
	}
	if licenseNumber, ok := req["license_number"].(string); ok {
		profile.LicenseNumber = licenseNumber
	}

	// Validate required fields
	if profile.Name == "" || profile.Phone == "" {
		return response.BadRequest(c, "Name and phone are required")
	}

	id, err := s.deliveryRepo.CreateProfile(c.Context(), profile)
	if errors.Is(err, repository.ErrProfileExists) {
		return response.Error(c, fiber.StatusConflict, "PROFILE_EXISTS", err.Error())
	}
	if err != nil {
		return response.InternalError(c, "Failed to create delivery profile")
	}

	return response.Created(c, fiber.Map{
		"id":      id,
		"message": "Delivery profile created successfully",
	})
}

// GetDeliveryProfile handles GET /delivery/profile
func (s *Server) GetDeliveryProfile(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	profile, err := s.deliveryRepo.GetProfileByUserID(c.Context(), userID)
	if err != nil {
		// Only a genuinely absent row is a 404. Reporting every error as
		// "not found" hid a broken query (a selected column that didn't
		// exist) behind a plausible-looking message for as long as it took
		// someone to check the table by hand.
		if errors.Is(err, repository.ErrDeliveryProfileNotFound) {
			return response.NotFound(c, "Delivery profile not found")
		}
		return response.InternalError(c, "Failed to fetch delivery profile")
	}

	return response.Success(c, profile)
}

// GetDeliveryKpis handles GET /delivery/kpis
func (s *Server) GetDeliveryKpis(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	kpis, err := s.deliveryRepo.GetDailyKpis(c.Context(), userID, time.Now())
	if err != nil {
		return response.InternalError(c, "Failed to fetch KPIs")
	}

	return response.Success(c, kpis)
}

// GetDeliveryAvailable handles GET /delivery/available — the real job queue:
// ready orders with no partner assigned yet. Replaces the vendor app's
// earlier side door of reusing the unscoped /vendor/orders list.
//
// The app sends where the rider is now (?lat=&lng=), so only pickups near
// them are offered; a request from another city was offered before.
func (s *Server) GetDeliveryAvailable(c *fiber.Ctx) error {
	var lat, lng *float64
	if la, ln, ok := riderPosition(c.Query("lat"), c.Query("lng")); ok {
		lat, lng = &la, &ln
	}
	tasks, err := s.deliveryRepo.GetAvailableOrdersNear(c.Context(), getUserIDFromContext(c), lat, lng)
	if err != nil {
		return response.InternalError(c, "Failed to fetch available orders")
	}
	if tasks == nil {
		tasks = []models.DeliveryTask{}
	}
	return response.Success(c, tasks)
}

// PostDeliveryAvailableClaim handles POST /delivery/available/:orderId/claim.
// The caller must have completed delivery onboarding (have a DeliveryProfile);
// the claim itself is an atomic conditional update, so two partners racing
// for the same order can't both win it. Registered manually in main.go (not
// through the OpenAPI codegen), so this takes the plain fiber.Handler shape
// and reads the path param itself rather than via a generated wrapper.
// PostDeliveryAvailableSkip records that the rider passed on a request; the
// fleet's "accepted" share counts these.
func (s *Server) PostDeliveryAvailableSkip(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	if err := s.deliveryRepo.LogRequest(c.Context(), userID, c.Params("orderId"), "skipped"); err != nil {
		return response.InternalError(c, "Failed to skip the request")
	}
	return response.Success(c, fiber.Map{"message": "Skipped"})
}

// PostDeliveryArrivedStore handles POST /delivery/orders/:orderId/arrived:
// the order's rider says they have reached the store. It goes on the order's
// trail, so the store, the customer and Trdin can see how long the rider
// waited for the order.
func (s *Server) PostDeliveryArrivedStore(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	var req struct {
		Lat *float64 `json:"lat"`
		Lng *float64 `json:"lng"`
	}
	if len(c.Body()) > 0 {
		if err := c.BodyParser(&req); err != nil {
			return response.BadRequest(c, "Invalid request body")
		}
	}
	orderID := c.Params("orderId")
	at, err := s.deliveryRepo.RecordStoreArrival(c.Context(), userID, orderID, req.Lat, req.Lng)
	switch {
	case errors.Is(err, repository.ErrArrivalNotYours):
		return response.Forbidden(c, err.Error())
	case errors.Is(err, repository.ErrArrivalTooLate):
		return response.Error(c, fiber.StatusConflict, "ALREADY_PICKED_UP", err.Error())
	case err != nil:
		log.Printf("store arrival %s: %v", orderID, err)
		return response.InternalError(c, "Could not record that you reached the store")
	}
	return response.Success(c, fiber.Map{"arrived_at": at})
}

// GetDeliveryTrips handles GET /delivery/trips — the rider's own finished
// trips, newest first.
func (s *Server) GetDeliveryTrips(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	trips, err := s.deliveryRepo.RiderTrips(c.Context(), userID, c.QueryInt("limit", 100))
	if err != nil {
		return response.InternalError(c, "Failed to fetch trips")
	}
	return response.Success(c, trips)
}

func (s *Server) PostDeliveryAvailableClaim(c *fiber.Ctx) error {
	orderId := c.Params("orderId")
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	// Confirms onboarding is complete; orders.delivery_person_id itself is a
	// users(id) FK (see AssignDeliveryPerson / GetActiveTask), not the
	// delivery_profiles row id, so ClaimOrder takes userID, not profile.ID.
	profile, err := s.deliveryRepo.GetProfileByUserID(c.Context(), userID)
	if err != nil {
		return response.BadRequest(c, "Complete delivery onboarding before accepting jobs")
	}
	// is_active is the real approval gate (set by the rider's fleet, or by
	// platform admin for a direct-to-platform rider) — distinct from
	// is_online, which only means "currently on shift".
	if !profile.IsActive {
		return response.Forbidden(c, "Your delivery registration is still pending approval")
	}
	if blocked, err := repository.RiderFleetSuspended(c.Context(), s.deliveryRepo.DB(), userID); err != nil {
		return response.InternalError(c, "Failed to claim order")
	} else if blocked {
		return response.Error(c, fiber.StatusForbidden, "FLEET_SUSPENDED", "Your fleet is suspended by Trdin")
	}

	claimed, err := s.deliveryRepo.ClaimOrder(c.Context(), orderId, userID)
	switch {
	case errors.Is(err, repository.ErrRiderOffline):
		return response.Error(c, fiber.StatusConflict, "RIDER_OFFLINE", err.Error())
	case errors.Is(err, repository.ErrNotOnShift):
		return response.Error(c, fiber.StatusConflict, "NOT_ON_SHIFT", err.Error())
	case errors.Is(err, repository.ErrRiderFull):
		return response.Error(c, fiber.StatusConflict, "RIDER_FULL", err.Error())
	case err != nil:
		return response.InternalError(c, "Failed to claim order")
	}
	// Not claimed: another rider took it, or it was cancelled or isn't ready
	// any more. It used to say "claimed by another partner" every time.
	if !claimed {
		return response.Error(c, fiber.StatusConflict, "ORDER_TAKEN", "this order isn't available to take any more")
	}

	return response.Success(c, fiber.Map{
		"message":  "Order claimed",
		"order_id": orderId,
	})
}

// PostDeliveryLocation handles POST /delivery/location — a periodic ping from
// the delivery partner's app while an order is out for delivery. Persists the
// position (deliveryRepo.UpdateLocation existed but had no caller anywhere)
// and pushes it live to whoever is connected to
// GET /ws/delivery/track/:orderId for that order (hub.BroadcastLocation also
// existed but was never called — a customer connecting got one handshake
// message and then silence forever).
func (s *Server) PostDeliveryLocation(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	var req struct {
		OrderID string  `json:"order_id"`
		Lat     float64 `json:"lat"`
		Lng     float64 `json:"lng"`
		Status  string  `json:"status"`
		ETAMins int     `json:"eta_mins"`
	}
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}
	if req.OrderID == "" {
		return response.BadRequest(c, "order_id is required")
	}
	// Only the order's own rider sends where it is; anyone else could show
	// a customer a fake position.
	if found, _, _, rider, err := s.orderRepo.OrderParts(c.Context(), req.OrderID, userID); err != nil {
		return response.InternalError(c, "Failed to update location")
	} else if !found {
		return response.NotFound(c, "Order not found")
	} else if !rider {
		return response.Forbidden(c, "This isn't your delivery")
	}

	if err := s.deliveryRepo.UpdateLocation(c.Context(), userID, req.Lat, req.Lng); err != nil {
		return response.InternalError(c, "Failed to update location")
	}

	if s.hub != nil {
		// Every customer whose order the rider carries sees them move, not
		// only the order open on the rider's screen.
		orders := []string{req.OrderID}
		if tasks, err := s.deliveryRepo.GetActiveTasks(c.Context(), userID); err != nil {
			log.Printf("location: rider's orders: %v", err)
		} else {
			for _, t := range tasks {
				if t.OrderID != req.OrderID {
					orders = append(orders, t.OrderID)
				}
			}
		}
		for _, id := range orders {
			s.hub.BroadcastLocation(&ws.LocationUpdate{
				OrderID:   id,
				Lat:       req.Lat,
				Lng:       req.Lng,
				Status:    req.Status,
				ETAMins:   req.ETAMins,
				Timestamp: time.Now().UTC().Format(time.RFC3339),
			})
		}
	}

	return response.Success(c, fiber.Map{"message": "Location updated"})
}

// GetDeliveryActiveTask handles GET /delivery/active-task
func (s *Server) GetDeliveryActiveTask(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	if !partnerOnly(c, "delivery_partner") {
		return nil
	}

	task, err := s.deliveryRepo.GetActiveTask(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to fetch active task")
	}

	if task == nil {
		return response.Success(c, fiber.Map{
			"message": "No active task",
			"task":    nil,
		})
	}

	return response.Success(c, task)
}

// GetDeliveryActiveTasks handles GET /delivery/active-tasks: every order the
// rider carries (they may carry up to repository.MaxRiderOrders).
func (s *Server) GetDeliveryActiveTasks(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	tasks, err := s.deliveryRepo.GetActiveTasks(c.Context(), userID)
	if err != nil {
		log.Printf("active tasks %s: %v", userID, err)
		return response.InternalError(c, "Failed to fetch your deliveries")
	}
	return response.Success(c, tasks)
}

// GetDeliveryTraceOrderId handles GET /delivery/trace/{orderId}
func (s *Server) GetDeliveryTraceOrderId(c *fiber.Ctx, orderId string) error {
	// The trace has the rider's positions: the order's customer, store,
	// rider and admin only.
	if userType, _ := c.Locals("user_type").(string); userType != "admin" {
		found, customer, seller, rider, err := s.orderRepo.OrderParts(c.Context(), orderId, getUserIDFromContext(c))
		if err != nil {
			log.Printf("trace %s: order access: %v", orderId, err)
			return response.InternalError(c, "Failed to fetch trace events")
		}
		if !found || !(customer || seller || rider) {
			return response.NotFound(c, "Order not found")
		}
	}
	events, err := s.deliveryRepo.GetTraceEvents(c.Context(), orderId)
	if err != nil {
		log.Printf("trace %s: %v", orderId, err)
		return response.InternalError(c, "Failed to fetch trace events")
	}

	return response.Success(c, events)
}

// GetDeliverySlaKpis handles GET /delivery/sla-kpis
func (s *Server) GetDeliverySlaKpis(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	kpis, err := s.deliveryRepo.GetSlaKpis(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to fetch SLA KPIs")
	}

	return response.Success(c, kpis)
}

// GetDeliveryEarningsInsights handles GET /delivery/earnings-insights
func (s *Server) GetDeliveryEarningsInsights(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	insights, err := s.deliveryRepo.GetEarningsInsights(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to fetch earnings insights")
	}

	return response.Success(c, insights)
}

// GetDeliveryRecommendations handles GET /delivery/recommendations
func (s *Server) GetDeliveryRecommendations(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	recommendations, err := s.deliveryRepo.GetRecommendations(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to fetch recommendations")
	}

	if recommendations == nil {
		recommendations = []models.DeliveryRecommendation{}
	}

	return response.Success(c, recommendations)
}

// PostDeliveryRecommendationsAck handles POST /delivery/recommendations/ack
func (s *Server) PostDeliveryRecommendationsAck(c *fiber.Ctx) error {
	var req api.PostDeliveryRecommendationsAckJSONRequestBody
	if err := c.BodyParser(&req); err != nil {
		return response.BadRequest(c, "Invalid request body")
	}

	if req.Id == nil || *req.Id == "" {
		return response.BadRequest(c, "Recommendation ID is required")
	}

	err := s.deliveryRepo.AckRecommendation(c.Context(), getUserIDFromContext(c), *req.Id)
	if err != nil {
		return response.InternalError(c, "Failed to acknowledge recommendation")
	}

	return response.Success(c, fiber.Map{
		"message": "Recommendation acknowledged",
	})
}

// GetDeliveryEarningsWeekly handles GET /delivery/earnings/weekly
func (s *Server) GetDeliveryEarningsWeekly(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	earnings, err := s.deliveryRepo.GetWeeklyEarnings(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to fetch weekly earnings")
	}

	return response.Success(c, earnings)
}

// GetDeliveryShifts handles GET /delivery/shifts
func (s *Server) GetDeliveryShifts(c *fiber.Ctx) error {
	shifts, err := s.deliveryRepo.GetShifts(c.Context())
	if err != nil {
		return response.InternalError(c, "Failed to fetch shifts")
	}

	if shifts == nil {
		shifts = []models.DeliveryShift{}
	}

	return response.Success(c, shifts)
}

// GetDeliveryVehicle handles GET /delivery/vehicle. The Partner app's delivery
// profile screen has always called this; it had no server-side route until
// now and failed with a 404 on every open.
func (s *Server) GetDeliveryVehicle(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	vehicle, err := s.deliveryRepo.GetVehicle(c.Context(), userID)
	if err != nil {
		if errors.Is(err, repository.ErrDeliveryProfileNotFound) {
			return response.NotFound(c, "Delivery profile not found")
		}
		return response.InternalError(c, "Failed to fetch delivery profile")
	}

	return response.Success(c, vehicle)
}

// GetDeliveryDocuments handles GET /delivery/documents — the rider KYC
// checklist, mirroring GET /grocery/documents.
func (s *Server) GetDeliveryDocuments(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	documents, err := s.deliveryRepo.GetDocuments(c.Context(), userID, lang(c))
	if err != nil {
		if errors.Is(err, repository.ErrDeliveryProfileNotFound) {
			return response.NotFound(c, "Delivery profile not found")
		}
		return response.InternalError(c, "Failed to fetch delivery profile")
	}

	return response.Success(c, documents)
}

// GetDeliveryLimits handles GET /delivery/limits: whether the rider can take
// another order (online, on shift when their fleet needs it, carrying fewer
// than the most allowed).
func (s *Server) GetDeliveryLimits(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	l, err := s.deliveryRepo.Limits(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to read your limits")
	}
	return response.Success(c, l)
}

// PostDeliveryAskHandover handles POST /delivery/ask-handover: the rider asks
// their fleet to give their open orders to another rider.
func (s *Server) PostDeliveryAskHandover(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	n, err := s.deliveryRepo.AskHandover(c.Context(), userID)
	switch {
	case errors.Is(err, repository.ErrNoFleetToAsk):
		return response.Error(c, fiber.StatusConflict, "NO_FLEET", err.Error())
	case errors.Is(err, repository.ErrNothingToHand):
		return response.Error(c, fiber.StatusConflict, "NOTHING_TO_HAND", err.Error())
	case err != nil:
		return response.InternalError(c, "Could not reach your fleet")
	}
	return response.Success(c, fiber.Map{"orders": n})
}

// riderPosition reads a latitude and longitude the app sent; ok is false
// unless both are numbers on the map.
func riderPosition(latQ, lngQ string) (lat, lng float64, ok bool) {
	la, err := strconv.ParseFloat(latQ, 64)
	if err != nil {
		return 0, 0, false
	}
	ln, err := strconv.ParseFloat(lngQ, 64)
	if err != nil {
		return 0, 0, false
	}
	if la < -90 || la > 90 || ln < -180 || ln > 180 || (la == 0 && ln == 0) {
		return 0, 0, false
	}
	return la, ln, true
}
