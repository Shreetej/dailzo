package controllers

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"dailzo/models"
	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

type MarketingController struct {
	repo    *repository.MarketingRepository
	regRepo *repository.RegistrationRepository
}

func NewMarketingController(repo *repository.MarketingRepository, regRepo *repository.RegistrationRepository) *MarketingController {
	return &MarketingController{repo: repo, regRepo: regRepo}
}

// GET /marketing/discounts
func (c *MarketingController) GetDiscounts(ctx *fiber.Ctx) error {
	discounts, err := c.repo.GetDiscounts(ctx.Context(), "")
	if err != nil {
		return response.InternalError(ctx, "could not fetch discounts")
	}
	// The public list is what customers may use: live codes only, without
	// how often each was used or how much it gave away (a store's business,
	// shown only to it under /vendor/marketing). A discount that runs only
	// at some hours is left out outside them; checkout refuses it then too.
	out := discounts[:0]
	for _, d := range discounts {
		if d.Status != "active" || !d.AvailableNow {
			continue
		}
		d.Uses, d.Given = 0, 0
		out = append(out, d)
	}
	return response.Success(ctx, out)
}

// GET /vendor/marketing/discounts — the partner's own campaigns. The Partner
// app listed every restaurant's (21 copies of SAVE15) from the public list.
func (c *MarketingController) GetMyDiscounts(ctx *fiber.Ctx) error {
	owner, ok := c.partnerScope(ctx)
	if !ok {
		return response.Unauthorized(ctx, "authentication required")
	}
	discounts, err := c.repo.GetDiscounts(ctx.Context(), owner)
	if err != nil {
		return response.InternalError(ctx, "could not fetch discounts")
	}
	return response.Success(ctx, discounts)
}

// GET /vendor/marketing/ads — the partner's own ad campaigns.
func (c *MarketingController) GetMyAdCampaigns(ctx *fiber.Ctx) error {
	owner, ok := c.partnerScope(ctx)
	if !ok {
		return response.Unauthorized(ctx, "authentication required")
	}
	ads, err := c.repo.GetAdCampaigns(ctx.Context(), owner)
	if err != nil {
		return response.InternalError(ctx, "could not fetch ad campaigns")
	}
	return response.Success(ctx, ads)
}

// partnerScope is the owner to filter by: the caller, or "" (everything)
// for an admin. ok is false when nobody is signed in.
func (c *MarketingController) partnerScope(ctx *fiber.Ctx) (string, bool) {
	if t, _ := ctx.Locals("user_type").(string); t == "admin" {
		return "", true
	}
	uid := userID(ctx)
	return uid, uid != ""
}

// ownRestaurant sets the campaign's restaurant to the caller's own: a
// partner could name any restaurant before. Admins keep what they sent.
// Returns false after writing the response when the caller has none.
func (c *MarketingController) ownRestaurant(ctx *fiber.Ctx, restaurantID *string) (bool, error) {
	if t, _ := ctx.Locals("user_type").(string); t == "admin" {
		return true, nil
	}
	uid := userID(ctx)
	if uid == "" {
		return false, response.Unauthorized(ctx, "authentication required")
	}
	rid, err := c.repo.OwnedRestaurantID(ctx.Context(), uid)
	if err != nil {
		return false, response.InternalError(ctx, "could not check your restaurant")
	}
	if rid == "" {
		return false, response.Forbidden(ctx, "only a store partner can create campaigns")
	}
	*restaurantID = rid
	return true, nil
}

// POST /marketing/discounts
func (c *MarketingController) CreateDiscount(ctx *fiber.Ctx) error {
	var discount models.DiscountCampaign
	if err := ctx.BodyParser(&discount); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if discount.Code == "" || discount.Type == "" {
		return response.BadRequest(ctx, "code and type are required")
	}

	// The server names the code's record and counts its uses.
	discount.ID, discount.Uses, discount.Given = "", 0, 0
	// Hours: checked and tidied like a dish's times. No slots means no limit.
	if discount.ActiveTimes != nil {
		if len(discount.ActiveTimes.Slots) == 0 {
			discount.ActiveTimes = nil
		} else {
			times, err := discount.ActiveTimes.Normalize()
			if err != nil {
				return response.BadRequest(ctx, strings.TrimPrefix(err.Error(), models.ErrInvalidDishTimes.Error()+": "))
			}
			discount.ActiveTimes = &times
		}
	}
	if discount.Status != "active" && discount.Status != "inactive" {
		discount.Status = ""
	}
	var rid string
	if discount.RestaurantID != nil {
		rid = *discount.RestaurantID
	}
	if ok, err := c.ownRestaurant(ctx, &rid); !ok {
		return err
	}
	if rid != "" {
		discount.RestaurantID = &rid
	}

	created, err := c.repo.CreateDiscount(ctx.Context(), discount)
	if err != nil {
		return response.InternalError(ctx, "could not create discount")
	}
	return response.Created(ctx, created)
}

// GET /marketing/ads — the ads customers see now, with the store each is
// for. Cost, spend and taps are the store's own business (see
// /vendor/marketing/ads).
func (c *MarketingController) GetAdCampaigns(ctx *fiber.Ctx) error {
	ads, err := c.repo.PublicAds(ctx.Context(), time.Now())
	if err != nil {
		log.Printf("public ads: %v", err)
		return response.InternalError(ctx, "could not fetch ad campaigns")
	}
	// With the customer's pin (?lat=&lng=), only stores that deliver there.
	if lat, lng := pinQuery(ctx); lat != nil {
		if ads, err = c.repo.AdsReaching(ctx.Context(), ads, *lat, *lng); err != nil {
			log.Printf("public ads: %v", err)
			return response.InternalError(ctx, "could not fetch ad campaigns")
		}
	}
	return response.Success(ctx, ads)
}

// POST /marketing/ads/:id/tap — a customer tapped the ad. Charged once per
// customer per ad per day; counted says whether this tap was.
func (c *MarketingController) TapAd(ctx *fiber.Ctx) error {
	counted, err := c.repo.TapAd(ctx.Context(), ctx.Params("id"), userID(ctx), time.Now())
	if errors.Is(err, repository.ErrAdNotShowing) {
		return response.Error(ctx, fiber.StatusConflict, "AD_NOT_SHOWING", err.Error())
	}
	if err != nil {
		log.Printf("tap ad %s: %v", ctx.Params("id"), err)
		return response.InternalError(ctx, "could not count the tap")
	}
	return response.Success(ctx, fiber.Map{"counted": counted})
}

// POST /marketing/ads
func (c *MarketingController) CreateAdCampaign(ctx *fiber.Ctx) error {
	var campaign models.AdCampaign
	if err := ctx.BodyParser(&campaign); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if campaign.Name == "" || campaign.Kind == "" {
		return response.BadRequest(ctx, "name and kind are required")
	}
	// The server names the campaign and counts its clicks and spend.
	campaign.ID, campaign.Clicks, campaign.Spend = "", 0, 0
	if campaign.Status != "active" {
		campaign.Status = ""
	}

	var rid string
	if campaign.RestaurantID != nil {
		rid = *campaign.RestaurantID
	}
	if ok, err := c.ownRestaurant(ctx, &rid); !ok {
		return err
	}
	if rid != "" {
		campaign.RestaurantID = &rid
	}

	created, err := c.repo.CreateAdCampaign(ctx.Context(), campaign)
	if errors.Is(err, repository.ErrBadSlot) {
		return response.Error(ctx, fiber.StatusBadRequest, "BAD_SLOT", err.Error())
	}
	if err != nil {
		log.Printf("create ad: %v", err)
		return response.InternalError(ctx, "could not create ad campaign")
	}
	return response.Created(ctx, created)
}

// POST /marketing/ads/:id/stop
func (c *MarketingController) StopAdCampaign(ctx *fiber.Ctx) error {
	id := ctx.Params("id")
	if id == "" {
		return response.BadRequest(ctx, "campaign id is required")
	}
	if t, _ := ctx.Locals("user_type").(string); t != "admin" {
		found, owned, err := c.repo.AdCampaignOwnedBy(ctx.Context(), id, userID(ctx))
		if err != nil {
			return response.InternalError(ctx, "could not check the campaign")
		}
		if !found {
			return response.NotFound(ctx, "ad campaign not found")
		}
		if !owned {
			return response.Forbidden(ctx, "you can only stop your own campaigns")
		}
	}
	if err := c.repo.StopAdCampaign(ctx.Context(), id); err != nil {
		return response.NotFound(ctx, "ad campaign not found")
	}
	return response.SuccessWithMessage(ctx, "Ad campaign stopped", nil)
}

// ownAd checks the caller may change ad id; false after writing the answer.
func (c *MarketingController) ownAd(ctx *fiber.Ctx, id string) (bool, error) {
	if id == "" {
		return false, response.BadRequest(ctx, "campaign id is required")
	}
	if t, _ := ctx.Locals("user_type").(string); t == "admin" {
		return true, nil
	}
	found, owned, err := c.repo.AdCampaignOwnedBy(ctx.Context(), id, userID(ctx))
	if err != nil {
		return false, response.InternalError(ctx, "could not check the campaign")
	}
	if !found {
		return false, response.NotFound(ctx, "ad campaign not found")
	}
	if !owned {
		return false, response.Forbidden(ctx, "you can only change your own campaigns")
	}
	return true, nil
}

// POST /marketing/ads/:id/pause — hides a running ad until it is resumed.
func (c *MarketingController) PauseAdCampaign(ctx *fiber.Ctx) error {
	return c.moveAd(ctx, c.repo.PauseAdCampaign, "Ad paused")
}

// POST /marketing/ads/:id/resume — shows a paused ad again.
func (c *MarketingController) ResumeAdCampaign(ctx *fiber.Ctx) error {
	return c.moveAd(ctx, c.repo.ResumeAdCampaign, "Ad running again")
}

func (c *MarketingController) moveAd(ctx *fiber.Ctx, move func(context.Context, string) error, done string) error {
	id := ctx.Params("id")
	if ok, err := c.ownAd(ctx, id); !ok {
		return err
	}
	if err := move(ctx.Context(), id); err != nil {
		if errors.Is(err, repository.ErrAdState) {
			return response.Error(ctx, fiber.StatusConflict, "AD_STATE", err.Error())
		}
		log.Printf("change ad %s: %v", id, err)
		return response.InternalError(ctx, "could not change the ad")
	}
	return response.SuccessWithMessage(ctx, done, nil)
}

// GET /marketing/ads/packs
func (c *MarketingController) GetAdPacks(ctx *fiber.Ctx) error {
	packs, err := c.repo.GetAdPacks(ctx.Context())
	if err != nil {
		return response.InternalError(ctx, "could not fetch ad packs")
	}
	return response.Success(ctx, packs)
}

// GET /orders/:order_id/out-of-stock
func (c *MarketingController) GetOrderOutOfStockItems(ctx *fiber.Ctx) error {
	orderID := ctx.Params("order_id")
	if ok, err := c.orderAccess(ctx, orderID, false); !ok {
		return err
	}
	productIDs, err := c.repo.GetOrderOutOfStockItems(ctx.Context(), orderID)
	if err != nil {
		return response.InternalError(ctx, "could not fetch out-of-stock items")
	}
	return response.Success(ctx, fiber.Map{"order_id": orderID, "product_ids": productIDs})
}

// orderAccess lets the store selling the order and admin through, and with
// sellerOnly false also its customer and rider; otherwise it answers 404/403
// and ok is false.
func (c *MarketingController) orderAccess(ctx *fiber.Ctx, orderID string, sellerOnly bool) (bool, error) {
	uid, _ := ctx.Locals("user_id").(string)
	userType, _ := ctx.Locals("user_type").(string)
	if userType == "admin" {
		return true, nil
	}
	found, customer, seller, rider, err := c.repo.OrderParts(ctx.Context(), orderID, uid)
	if err != nil {
		log.Printf("order %s access: %v", orderID, err)
		return false, response.InternalError(ctx, "could not read the order")
	}
	if !found {
		return false, response.NotFound(ctx, "order not found")
	}
	if seller || (!sellerOnly && (customer || rider)) {
		return true, nil
	}
	return false, response.Forbidden(ctx, "this isn't your order")
}
