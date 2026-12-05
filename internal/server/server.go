package server

import (
	"dailzo/internal/api"
	ws "dailzo/internal/websocket"
	"dailzo/pkg/response"
	"dailzo/pkg/storage"
	"dailzo/repository"
	"strings"

	"github.com/gofiber/fiber/v2"
)

// Server implements the api.ServerInterface
type Server struct {
	userRepo           *repository.UserRepository
	orderRepo          *repository.OrderRepository
	productRepo        *repository.FoodProductRepository
	deliveryRepo       *repository.DeliveryRepository
	deliveryVendorRepo *repository.DeliveryVendorRepository
	groceryRepo        *repository.GroceryRepository
	adminRepo          *repository.AdminRepository
	otpRepo            *repository.OTPRepository
	throttle           *repository.AuthThrottle
	hub                *ws.Hub
	store              *storage.Store // nil when object storage isn't configured
}

// NewServer creates a new server instance
func NewServer(
	userRepo *repository.UserRepository,
	orderRepo *repository.OrderRepository,
	productRepo *repository.FoodProductRepository,
	deliveryRepo *repository.DeliveryRepository,
	deliveryVendorRepo *repository.DeliveryVendorRepository,
	groceryRepo *repository.GroceryRepository,
	adminRepo *repository.AdminRepository,
	otpRepo *repository.OTPRepository,
	throttle *repository.AuthThrottle,
	hub *ws.Hub,
	store *storage.Store,
) api.ServerInterface {
	return &Server{
		userRepo:           userRepo,
		orderRepo:          orderRepo,
		productRepo:        productRepo,
		deliveryRepo:       deliveryRepo,
		deliveryVendorRepo: deliveryVendorRepo,
		groceryRepo:        groceryRepo,
		adminRepo:          adminRepo,
		otpRepo:            otpRepo,
		throttle:           throttle,
		hub:                hub,
		store:              store,
	}
}

// getUserIDFromContext extracts user ID from fiber context
// partnerOnly answers 403 unless the caller is the given kind of partner
// and reports whether the handler may go on. Partner screens look up the
// caller's own store or delivery profile; another account type has none,
// which used to surface as a 500.
func partnerOnly(c *fiber.Ctx, userType string) bool {
	if t, _ := c.Locals("user_type").(string); t == userType {
		return true
	}
	_ = response.Forbidden(c, "This is only for "+strings.ReplaceAll(userType, "_", " ")+" accounts")
	return false
}

func getUserIDFromContext(c *fiber.Ctx) string {
	userID, ok := c.Locals("user_id").(string)
	if !ok {
		return ""
	}
	return userID
}
