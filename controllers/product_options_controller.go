package controllers

import (
	"errors"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// ProductOptionsController lets a partner see and edit the customer choices
// on their own dishes (Portion, Spice level, Add-ons ...). Customers read the
// same choices through GET /catalog/products/:id/options.
type ProductOptionsController struct {
	options  *repository.StorefrontRepository
	products *repository.FoodProductRepository
}

func NewProductOptionsController(options *repository.StorefrontRepository, products *repository.FoodProductRepository) *ProductOptionsController {
	return &ProductOptionsController{options: options, products: products}
}

// canEdit answers for the caller: nil when they sell the product (or are an
// admin), else the response already written.
func (c *ProductOptionsController) canEdit(ctx *fiber.Ctx, productID string) (bool, error) {
	if userType, _ := ctx.Locals("user_type").(string); userType == "admin" {
		return true, nil
	}
	uid := userID(ctx)
	if uid == "" {
		return false, response.Unauthorized(ctx, "authentication required")
	}
	found, owned, err := c.products.ProductOwnedBy(ctx.Context(), productID, uid)
	if err != nil {
		return false, response.InternalError(ctx, "could not check the dish")
	}
	if !found {
		return false, response.NotFound(ctx, "dish not found")
	}
	if !owned {
		return false, response.Forbidden(ctx, "you can only change your own dishes")
	}
	return true, nil
}

// GET /vendor/product-options — every choice group on the caller's own
// dishes, with the dish's id and name (the Menu's Add-ons tab).
func (c *ProductOptionsController) OwnOptions(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	groups, err := c.options.OwnerOptionGroups(ctx.Context(), uid)
	if err != nil {
		return response.InternalError(ctx, "could not load the choices")
	}
	return response.Success(ctx, groups)
}

// GET /vendor/products/:id/options — the dish's choice groups, switched-off
// ones included.
func (c *ProductOptionsController) GetOptions(ctx *fiber.Ctx) error {
	id := ctx.Params("id")
	if ok, err := c.canEdit(ctx, id); !ok {
		return err
	}
	groups, err := c.options.VendorProductOptionGroups(ctx.Context(), id)
	if err != nil {
		return response.InternalError(ctx, "could not load the choices")
	}
	return response.Success(ctx, groups)
}

// PUT /vendor/products/:id/options  { groups: [...] } — saves the dish's
// full set of choice groups (see SaveProductOptionGroups), then returns it.
func (c *ProductOptionsController) SaveOptions(ctx *fiber.Ctx) error {
	id := ctx.Params("id")
	if ok, err := c.canEdit(ctx, id); !ok {
		return err
	}
	var body struct {
		Groups []repository.OptionGroupInput `json:"groups"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if err := c.options.SaveProductOptionGroups(ctx.Context(), id, body.Groups); err != nil {
		if errors.Is(err, repository.ErrInvalidOptions) {
			return response.BadRequest(ctx, err.Error())
		}
		return response.InternalError(ctx, "could not save the choices")
	}
	groups, err := c.options.VendorProductOptionGroups(ctx.Context(), id)
	if err != nil {
		return response.InternalError(ctx, "could not load the choices")
	}
	return response.Success(ctx, groups)
}
