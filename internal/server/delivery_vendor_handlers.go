package server

import (
	"encoding/json"
	"log"
	"time"

	"dailzo/models"
	"dailzo/pkg/response"

	"github.com/gofiber/fiber/v2"
)

// GetDeliveryVendorMine handles GET /delivery-vendor/mine — resolves the
// caller's own fleet/agency profile (mirrors GetMyRestaurant/GetGroceryProfile).
func (s *Server) GetDeliveryVendorMine(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	profile, err := s.deliveryVendorRepo.GetProfileByUserID(c.Context(), userID)
	if err != nil {
		return response.NotFound(c, "Delivery vendor profile not found")
	}

	return response.Success(c, profile)
}

// GetDeliveryVendorRiders handles GET /delivery-vendor/riders — riders
// awaiting THIS vendor's own approval (ownership-scoped by the caller's
// user_id, not a path/query parameter, so one fleet can't list another's).
func (s *Server) GetDeliveryVendorRiders(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	riders, err := s.deliveryVendorRepo.GetPendingRiders(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to fetch riders")
	}
	// These are the riders the fleet is about to approve or reject, so give
	// it a way to actually look at their KYC documents.
	for i := range riders {
		s.attachKYCDocumentURLs(c, &riders[i])
	}

	return response.Success(c, riders)
}

// kycURLTTL bounds how long a reviewer's document link stays usable.
const kycURLTTL = 15 * time.Minute

// attachKYCDocumentURLs fills KYCDocumentURLs with signed URLs for the
// rider's stored documents. Best-effort: a document that can't be signed is
// left out (and logged) rather than failing the whole rider list.
func (s *Server) attachKYCDocumentURLs(c *fiber.Ctx, p *models.DeliveryProfile) {
	if s.store == nil || p.KYCDocuments == nil {
		return
	}
	var docs map[string]string
	if err := json.Unmarshal([]byte(*p.KYCDocuments), &docs); err != nil || len(docs) == 0 {
		return
	}
	p.KYCDocumentURLs = make(map[string]string, len(docs))
	for name, key := range docs {
		url, err := s.store.PresignedURL(c.Context(), key, kycURLTTL)
		if err != nil {
			log.Printf("kyc documents for rider %s: %v", p.ID, err)
			continue
		}
		p.KYCDocumentURLs[name] = url
	}
}

// PostDeliveryVendorRidersApprove handles POST /delivery-vendor/riders/:id/approve
func (s *Server) PostDeliveryVendorRidersApprove(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	riderID := c.Params("id")

	if err := s.deliveryVendorRepo.ApproveRider(c.Context(), userID, riderID); err != nil {
		return response.BadRequest(c, err.Error())
	}

	return response.Success(c, fiber.Map{"message": "Rider approved"})
}

// PostDeliveryVendorRidersReject handles POST /delivery-vendor/riders/:id/reject
func (s *Server) PostDeliveryVendorRidersReject(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	riderID := c.Params("id")

	if err := s.deliveryVendorRepo.RejectRider(c.Context(), userID, riderID); err != nil {
		return response.BadRequest(c, err.Error())
	}

	return response.Success(c, fiber.Map{"message": "Rider rejected"})
}

// GetDeliveryVendorRidersActive handles GET /delivery-vendor/riders/active
func (s *Server) GetDeliveryVendorRidersActive(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	riders, err := s.deliveryVendorRepo.GetActiveRiders(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to fetch riders")
	}

	return response.Success(c, riders)
}

// GetDeliveryVendorRidersSuspended handles GET /delivery-vendor/riders/suspended
func (s *Server) GetDeliveryVendorRidersSuspended(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	riders, err := s.deliveryVendorRepo.GetSuspendedRiders(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to fetch riders")
	}

	return response.Success(c, riders)
}

// PostDeliveryVendorRidersSuspend handles POST /delivery-vendor/riders/:id/suspend
func (s *Server) PostDeliveryVendorRidersSuspend(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	riderID := c.Params("id")

	var body struct {
		Reason string `json:"reason"`
	}
	_ = c.BodyParser(&body)

	if err := s.deliveryVendorRepo.SuspendRider(c.Context(), userID, riderID, body.Reason); err != nil {
		return response.BadRequest(c, err.Error())
	}

	return response.Success(c, fiber.Map{"message": "Rider suspended"})
}

// PostDeliveryVendorRidersReinstate handles POST /delivery-vendor/riders/:id/reinstate
func (s *Server) PostDeliveryVendorRidersReinstate(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	riderID := c.Params("id")

	if err := s.deliveryVendorRepo.ReinstateRider(c.Context(), userID, riderID); err != nil {
		return response.BadRequest(c, err.Error())
	}

	return response.Success(c, fiber.Map{"message": "Rider reinstated"})
}

// GetDeliveryVendorComplaints handles GET /delivery-vendor/complaints — every
// complaint on an order THIS vendor's own riders delivered.
func (s *Server) GetDeliveryVendorComplaints(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	complaints, err := s.deliveryVendorRepo.GetComplaints(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to fetch complaints")
	}

	return response.Success(c, complaints)
}

// PostDeliveryVendorComplaintsResolve handles
// POST /delivery-vendor/complaints/:id/resolve
func (s *Server) PostDeliveryVendorComplaintsResolve(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	complaintID := c.Params("id")

	var body struct {
		Notes string `json:"notes"`
	}
	_ = c.BodyParser(&body)

	if err := s.deliveryVendorRepo.ResolveComplaint(c.Context(), userID, complaintID, body.Notes); err != nil {
		return response.BadRequest(c, err.Error())
	}

	return response.Success(c, fiber.Map{"message": "Complaint resolved"})
}

// PostDeliveryVendorComplaintsEscalate handles
// POST /delivery-vendor/complaints/:id/escalate
func (s *Server) PostDeliveryVendorComplaintsEscalate(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	complaintID := c.Params("id")

	var body struct {
		Notes string `json:"notes"`
	}
	_ = c.BodyParser(&body)

	if err := s.deliveryVendorRepo.EscalateComplaint(c.Context(), userID, complaintID, body.Notes); err != nil {
		return response.BadRequest(c, err.Error())
	}

	return response.Success(c, fiber.Map{"message": "Complaint escalated to admin"})
}

// PostDeliveryVendorComplaintsUpdate handles
// POST /delivery-vendor/complaints/:id/update — logs an investigation
// update without closing the complaint.
func (s *Server) PostDeliveryVendorComplaintsUpdate(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}
	complaintID := c.Params("id")

	var body struct {
		Note string `json:"note"`
	}
	if err := c.BodyParser(&body); err != nil || body.Note == "" {
		return response.BadRequest(c, "note is required")
	}

	if err := s.deliveryVendorRepo.UpdateComplaintNotes(c.Context(), userID, complaintID, body.Note); err != nil {
		return response.BadRequest(c, err.Error())
	}

	return response.Success(c, fiber.Map{"message": "Update logged"})
}

// GetDeliveryVendorKpis handles GET /delivery-vendor/kpis — the fleet
// dashboard summary. The fleet previously had no dashboard at all: its only
// screen was the rider review queue.
func (s *Server) GetDeliveryVendorKpis(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	kpis, err := s.deliveryVendorRepo.GetFleetKpis(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to fetch fleet KPIs")
	}

	return response.Success(c, kpis)
}

// GetDeliveryVendorPayoutSummary handles GET /delivery-vendor/payout-summary.
func (s *Server) GetDeliveryVendorPayoutSummary(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	summary, err := s.deliveryVendorRepo.GetFleetPayoutSummary(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to fetch payout summary")
	}

	return response.Success(c, summary)
}

// GetDeliveryVendorRiderEarnings handles GET /delivery-vendor/earnings — the
// per-rider breakdown behind the fleet payout total.
func (s *Server) GetDeliveryVendorRiderEarnings(c *fiber.Ctx) error {
	userID := getUserIDFromContext(c)
	if userID == "" {
		return response.Unauthorized(c, "")
	}

	earnings, err := s.deliveryVendorRepo.GetFleetRiderEarnings(c.Context(), userID)
	if err != nil {
		return response.InternalError(c, "Failed to fetch rider earnings")
	}

	return response.Success(c, earnings)
}
