package controllers

import (
	"context"
	"log"

	"github.com/gofiber/fiber/v2"
)

type productOwners interface {
	ProductOwnedBy(ctx context.Context, productID, userID string) (found, owned bool, err error)
}

// sellerMayChange reports whether the caller may change or delete productID:
// an admin, or the user who owns the restaurant or grocery store selling it.
// When not, it has already written the 404/403 and the handler must stop.
// Product and variant writes used to accept any signed-in account, so a
// customer could change a product's price or picture.
func sellerMayChange(ctx *fiber.Ctx, owners productOwners, productID string) bool {
	if userType, _ := ctx.Locals("user_type").(string); userType == "admin" {
		return true
	}
	userID, _ := ctx.Locals("user_id").(string)
	found, owned, err := owners.ProductOwnedBy(ctx.Context(), productID, userID)
	switch {
	case err != nil:
		log.Printf("product owner check: %v", err)
		_ = ctx.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "could not check who sells this product"})
	case !found:
		_ = ctx.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "Food product not found"})
	case !owned:
		_ = ctx.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "you can only change your own products"})
	default:
		return true
	}
	return false
}
