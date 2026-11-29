package controllers

import (
	"dailzo/config"
	"dailzo/models"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

type ProductVariantController struct {
	repo     *repository.ProductVariantRepository
	products productOwners // who sells each product, for write checks
}

func NewProductVariantController(repo *repository.ProductVariantRepository, products productOwners) *ProductVariantController {
	return &ProductVariantController{repo: repo, products: products}
}

// mayChangeVariant checks the seller of the product an existing variant
// belongs to (read from the database, not the request body).
func (c *ProductVariantController) mayChangeVariant(ctx *fiber.Ctx, variantID string) bool {
	v, err := c.repo.GetProductVariantByID(ctx.Context(), variantID)
	if err != nil {
		_ = ctx.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "Product variant not found"})
		return false
	}
	return sellerMayChange(ctx, c.products, v.ProductID)
}

func (c *ProductVariantController) CreateProductVariant(ctx *fiber.Ctx) error {
	var productVariant models.ProductVariant
	if err := ctx.BodyParser(&productVariant); err != nil {
		return ctx.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid input"})
	}
	if !sellerMayChange(ctx, c.products, productVariant.ProductID) {
		return nil
	}
	id, err := c.repo.CreateProductVariant(ctx.Context(), productVariant)
	if err != nil {
		return ctx.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "could not create variant"})
	}

	// Log user creation
	log := config.SetupLogger()
	log.Info().Msgf("variant created with ID: %s", id)

	return ctx.Status(fiber.StatusCreated).JSON(fiber.Map{"id": id})
}
func (c *ProductVariantController) GetProductVariantById(ctx *fiber.Ctx) error {
	variantID := ctx.Params("id")
	productVariant, err := c.repo.GetProductVariantByID(ctx.Context(), variantID)
	if err != nil {
		return ctx.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "Product variant not found"})
	}
	return ctx.JSON(productVariant)
}

func (c *ProductVariantController) GetProductVariants(ctx *fiber.Ctx) error {
	productVariants, err := c.repo.GetProductVariants(ctx.Context())
	if err != nil {
		return ctx.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Could not retrieve product variants"})
	}
	return ctx.JSON(productVariants)
}

func (c *ProductVariantController) UpdateProductVariant(ctx *fiber.Ctx) error {
	var productVariant models.ProductVariant
	if err := ctx.BodyParser(&productVariant); err != nil {
		return ctx.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "Invalid input"})
	}

	if !c.mayChangeVariant(ctx, productVariant.ID) {
		return nil
	}
	if err := c.repo.UpdateProductVariant(ctx.Context(), productVariant); err != nil {
		return ctx.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to update product variant"})
	}

	return ctx.Status(fiber.StatusOK).JSON(fiber.Map{"message": "Product variant updated successfully"})
}

func (c *ProductVariantController) DeleteProductVariant(ctx *fiber.Ctx) error {
	variantID := ctx.Params("id")
	if !c.mayChangeVariant(ctx, variantID) {
		return nil
	}
	if err := c.repo.DeleteProductVariant(ctx.Context(), variantID); err != nil {
		return ctx.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "Failed to delete product variant"})
	}

	return ctx.Status(fiber.StatusOK).JSON(fiber.Map{"message": "Product variant deleted successfully"})
}
