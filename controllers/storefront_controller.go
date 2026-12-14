package controllers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"

	"dailzo/models"
	"dailzo/pkg/i18n"
	"dailzo/pkg/response"
	"dailzo/repository"
	"dailzo/utils"

	"github.com/gofiber/fiber/v2"
)

// StorefrontController serves customer-facing storefront endpoints: catalog,
// server-side cart, checkout, order history, complaints and refunds.
type StorefrontController struct {
	repo    *repository.StorefrontRepository
	trans   *repository.TranslationRepository
	vendor  *repository.VendorSupportRepository
	billing *repository.BillingRepository
	// payments records a cash order's cash when its rider delivers it.
	payments *repository.PaymentV2Repository
	// photoUploaded checks a pickup photo really is in storage; tests swap it.
	photoUploaded func(ctx context.Context, url string) error
	// onlinePay is on when a card gateway is set up. Without one only cash
	// orders are taken.
	onlinePay bool
}

// TakeOnlinePayments says whether a card gateway is set up.
func (c *StorefrontController) TakeOnlinePayments(on bool) { c.onlinePay = on }

func NewStorefrontController(
	repo *repository.StorefrontRepository,
	trans *repository.TranslationRepository,
	vendor *repository.VendorSupportRepository,
	billing *repository.BillingRepository,
	payments *repository.PaymentV2Repository,
) *StorefrontController {
	return &StorefrontController{repo: repo, trans: trans, vendor: vendor, billing: billing, payments: payments,
		photoUploaded: utils.ImageUploaded}
}

// userID pulls the authenticated user id set by the JWT middleware.
func userID(ctx *fiber.Ctx) string {
	if v, ok := ctx.Locals("user_id").(string); ok {
		return v
	}
	return ""
}

// ─── Catalog (public) ─────────────────────────────────────────────────────────

// GET /catalog/categories?kind=food|grocery
func (c *StorefrontController) GetCategories(ctx *fiber.Ctx) error {
	kind := ctx.Query("kind", "food")
	cats, err := c.repo.GetCategories(ctx.Context(), kind)
	if err != nil {
		return response.InternalError(ctx, "could not fetch categories")
	}
	c.trans.LocalizeMaps(ctx.Context(), "category", i18n.ParseLang(ctx.Get("Accept-Language")), cats, "name", "description")
	return response.Success(ctx, cats)
}

// GET /catalog/products?category_id=&outlet_id=&restaurant_id=&q=&lat=&lng=
// With the customer's pin, each product says whether its store delivers there.
func (c *StorefrontController) GetProducts(ctx *fiber.Ctx) error {
	products, err := c.repo.GetProducts(ctx.Context(),
		ctx.Query("category_id"), ctx.Query("outlet_id"),
		ctx.Query("restaurant_id"), ctx.Query("q"))
	if err != nil {
		return response.InternalError(ctx, "could not fetch products")
	}
	if lat, lng := pinQuery(ctx); lat != nil {
		if err := c.repo.AnnotateReach(ctx.Context(), products, lat, lng, "restaurant_id", "outlet_id"); err != nil {
			log.Printf("products reach: %v", err)
			return response.InternalError(ctx, "could not fetch products")
		}
	}
	c.trans.LocalizeMaps(ctx.Context(), "product", i18n.ParseLang(ctx.Get("Accept-Language")), products, "name", "description")
	return response.Success(ctx, products)
}

// GET /catalog/restaurants?lat=&lng=
// With the customer's pin, each says how far it is and whether it delivers there.
func (c *StorefrontController) GetRestaurants(ctx *fiber.Ctx) error {
	restaurants, err := c.repo.GetRestaurants(ctx.Context())
	if err != nil {
		return response.InternalError(ctx, "could not fetch restaurants")
	}
	if lat, lng := pinQuery(ctx); lat != nil {
		if err := c.repo.AnnotateReach(ctx.Context(), restaurants, lat, lng, "id"); err != nil {
			log.Printf("restaurants reach: %v", err)
			return response.InternalError(ctx, "could not fetch restaurants")
		}
	}
	return response.Success(ctx, restaurants)
}

// pinQuery reads the customer's map pin from ?lat=&lng=; nil, nil when
// either is missing or not a real place.
func pinQuery(ctx *fiber.Ctx) (*float64, *float64) {
	lat, err1 := strconv.ParseFloat(ctx.Query("lat"), 64)
	lng, err2 := strconv.ParseFloat(ctx.Query("lng"), 64)
	if err1 != nil || err2 != nil || lat < -90 || lat > 90 || lng < -180 || lng > 180 || (lat == 0 && lng == 0) {
		return nil, nil
	}
	return &lat, &lng
}

// GET /catalog/popular?days=30&limit=10
// Restaurants ranked by orders and products by units sold in the window.
func (c *StorefrontController) GetPopular(ctx *fiber.Ctx) error {
	popular, err := c.repo.GetPopular(ctx.Context(), ctx.QueryInt("days", 30), ctx.QueryInt("limit", 10))
	if err != nil {
		return response.InternalError(ctx, "could not fetch popular items")
	}
	return response.Success(ctx, popular)
}

// ─── Cart (JWT) ────────────────────────────────────────────────────────────────

// GET /cart?type=food|grocery
func (c *StorefrontController) GetCart(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	items, err := c.repo.GetCart(ctx.Context(), uid, ctx.Query("type", "food"))
	if err != nil {
		return response.InternalError(ctx, "could not fetch cart")
	}
	return response.Success(ctx, items)
}

// POST /cart/items  { cart_type, product_id, variant_id?, quantity }
func (c *StorefrontController) AddCartItem(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	var body struct {
		CartType  string `json:"cart_type"`
		ProductID string `json:"product_id"`
		VariantID string `json:"variant_id"`
		Quantity  int    `json:"quantity"`
		// Chosen product_options ids. Only the ids travel: every price is
		// resolved server-side at checkout so a client can't set its own.
		SelectedOptionIDs []string `json:"selected_option_ids"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if body.ProductID == "" {
		return response.BadRequest(ctx, "product_id is required")
	}
	if body.CartType == "" {
		body.CartType = "food"
	}
	if body.Quantity > 99 {
		return response.BadRequest(ctx, "at most 99 of one item")
	}
	id, err := c.repo.AddCartItem(ctx.Context(), uid, body.CartType, body.ProductID,
		body.VariantID, body.Quantity, body.SelectedOptionIDs)
	var other *repository.CartOtherRestaurantError
	if errors.As(err, &other) {
		return response.Error(ctx, fiber.StatusConflict, "CART_OTHER_RESTAURANT", other.Restaurant)
	}
	var notNow *repository.DishNotAvailableError
	if errors.As(err, &notNow) {
		return response.Error(ctx, fiber.StatusConflict, "DISH_NOT_AVAILABLE", notNow.Error())
	}
	var closed *repository.StoreClosedError
	if errors.As(err, &closed) {
		return storeClosed(ctx, closed)
	}
	if errors.Is(err, repository.ErrBadVariant) {
		return response.Error(ctx, fiber.StatusBadRequest, "BAD_VARIANT", err.Error())
	}
	var choices *repository.BadChoicesError
	if errors.As(err, &choices) {
		return response.Error(ctx, fiber.StatusBadRequest, "OPTIONS_INVALID", choices.Error())
	}
	if gone := outOfStock(ctx, err); gone != nil {
		return gone
	}
	if err != nil {
		log.Printf("add to cart %s: %v", body.ProductID, err)
		return response.InternalError(ctx, "could not add to cart")
	}
	return response.Created(ctx, fiber.Map{"id": id})
}

// PATCH /cart/items/:id  { quantity }
func (c *StorefrontController) UpdateCartItem(ctx *fiber.Ctx) error {
	if userID(ctx) == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	var body struct {
		Quantity int `json:"quantity"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if body.Quantity > 99 {
		return response.BadRequest(ctx, "at most 99 of one item")
	}
	if err := c.repo.SetCartItemQty(ctx.Context(), userID(ctx), ctx.Params("id"), body.Quantity); err != nil {
		if errors.Is(err, repository.ErrCartItemNotFound) {
			return response.NotFound(ctx, err.Error())
		}
		if gone := outOfStock(ctx, err); gone != nil {
			return gone
		}
		log.Printf("cart item %s: %v", ctx.Params("id"), err)
		return response.InternalError(ctx, "could not update cart item")
	}
	return response.SuccessWithMessage(ctx, "updated", nil)
}

// DELETE /cart/items/:id
func (c *StorefrontController) DeleteCartItem(ctx *fiber.Ctx) error {
	if userID(ctx) == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	if err := c.repo.DeleteCartItem(ctx.Context(), userID(ctx), ctx.Params("id")); err != nil {
		if errors.Is(err, repository.ErrCartItemNotFound) {
			return response.NotFound(ctx, err.Error())
		}
		log.Printf("cart item %s: %v", ctx.Params("id"), err)
		return response.InternalError(ctx, "could not remove cart item")
	}
	return response.SuccessWithMessage(ctx, "removed", nil)
}

// DELETE /cart?type=food|grocery
func (c *StorefrontController) ClearCart(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	if err := c.repo.ClearCart(ctx.Context(), uid, ctx.Query("type", "food")); err != nil {
		return response.InternalError(ctx, "could not clear cart")
	}
	return response.SuccessWithMessage(ctx, "cleared", nil)
}

// ─── Orders (JWT) ────────────────────────────────────────────────────────────

// POST /orders  { cart_type, delivery_address, delivery_lat, delivery_lng, customer_name, payment_method, tip, restaurant_id }
func (c *StorefrontController) CreateOrder(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	var meta map[string]any
	if err := ctx.BodyParser(&meta); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	// An order with no method is paid in cash. Any other method needs a card
	// gateway: without one the payment could never be taken, yet the store
	// made the order and the rider handed it over without asking for money.
	method := strings.TrimSpace(fmt.Sprint(meta["payment_method"]))
	if meta["payment_method"] == nil || method == "" {
		meta["payment_method"] = "Cash On Delivery"
	} else if !repository.IsCashMethod(method) && !c.onlinePay {
		return response.Error(ctx, fiber.StatusConflict, "PAYMENT_METHOD_UNAVAILABLE",
			"only cash on delivery is available right now")
	}
	order, err := c.repo.Checkout(ctx.Context(), uid, meta)
	if err != nil {
		if err.Error() == "cart is empty" {
			return response.BadRequest(ctx, "cart is empty")
		}
		var notNow *repository.DishNotAvailableError
		if errors.As(err, &notNow) {
			return response.Error(ctx, fiber.StatusConflict, "DISH_NOT_AVAILABLE", notNow.Error())
		}
		if errors.Is(err, repository.ErrCartManyRestaurants) {
			return response.Error(ctx, fiber.StatusConflict, "CART_MANY_RESTAURANTS", "order from one restaurant at a time")
		}
		if gone := outOfStock(ctx, err); gone != nil {
			return gone
		}
		var closed *repository.StoreClosedError
		if errors.As(err, &closed) {
			return storeClosed(ctx, closed)
		}
		var far *repository.OutOfAreaError
		if errors.As(err, &far) {
			return response.ErrorWithDetails(ctx, fiber.StatusConflict, "OUT_OF_AREA", far.Error(), []response.ErrorDetail{
				{Field: "store", Message: far.Store},
				{Field: "distance_km", Message: strconv.FormatFloat(far.DistanceKm, 'f', 1, 64)},
				{Field: "radius_km", Message: strconv.FormatFloat(far.RadiusKm, 'f', 1, 64)}})
		}
		if errors.Is(err, repository.ErrStoreNotAvailable) {
			return response.Error(ctx, fiber.StatusConflict, "STORE_NOT_TAKING_ORDERS", "this store isn't taking orders right now")
		}
		if errors.Is(err, repository.ErrDeliveryAddressRequired) {
			return response.Error(ctx, fiber.StatusBadRequest, "DELIVERY_ADDRESS_REQUIRED",
				"add a delivery address to place this order")
		}
		if errors.Is(err, repository.ErrBadTip) {
			return response.Error(ctx, fiber.StatusBadRequest, "BAD_TIP", err.Error())
		}
		if errors.Is(err, repository.ErrCouponNotApplicable) {
			return response.Error(ctx, fiber.StatusBadRequest, "COUPON_NOT_APPLICABLE",
				"coupon is not valid for this order")
		}
		log.Printf("place order: %v", err)
		return response.InternalError(ctx, "could not place order")
	}
	// A cash order gets its payment record here, so the rider is always
	// asked for the cash and reconciliation counts it. It used to depend on
	// a second call from the app, and orders whose call failed had none.
	if id, _ := order["id"].(string); id != "" {
		if po, err := c.payments.OrderForPayment(ctx.Context(), id); err != nil {
			log.Printf("order %s cash payment: %v", id, err)
		} else if po.IsCash() && po.Total > 0.004 {
			if _, err := c.payments.StartCOD(ctx.Context(), po, "pay-"+id); err != nil {
				log.Printf("order %s cash payment: %v", id, err)
			}
		}
	}
	return response.Created(ctx, order)
}

// GET /my-orders
func (c *StorefrontController) GetMyOrders(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	orders, err := c.repo.GetMyOrders(ctx.Context(), uid)
	if err != nil {
		return response.InternalError(ctx, "could not fetch orders")
	}
	return response.Success(ctx, orders)
}

// GET /order/:id — for the customer who placed it, the store that sells
// it, its rider and admin. Each sees only their own code: the customer the
// delivery code they give the rider, the store the pickup code it gives
// the rider; the rider neither, since typing them in is their proof.
func (c *StorefrontController) GetOrder(ctx *fiber.Ctx) error {
	orderID := ctx.Params("id")
	uid := userID(ctx)
	userType, _ := ctx.Locals("user_type").(string)
	order, err := c.repo.GetOrder(ctx.Context(), orderID)
	if err != nil {
		return response.NotFound(ctx, "order not found")
	}
	customer := fmt.Sprint(order["user_id"]) == uid && uid != ""
	_, seller, rider, err := c.repo.OrderActor(ctx.Context(), orderID, uid)
	if err != nil {
		log.Printf("get order %s: %v", orderID, err)
		return response.InternalError(ctx, "could not read the order")
	}
	if !customer && !seller && !rider && userType != "admin" {
		return response.NotFound(ctx, "order not found")
	}
	if userType != "admin" {
		if !customer {
			delete(order, "delivery_otp")
		}
		if !seller {
			delete(order, "pickup_otp")
		}
	}
	return response.Success(ctx, order)
}

// GET /vendor/orders?status=  — vendor view of incoming customer orders.
func (c *StorefrontController) GetVendorOrders(ctx *fiber.Ctx) error {
	// outlet_id (falling back to restaurant_id, same query param either app
	// might send) scopes the list to one outlet instead of every order in the
	// system — see the trust-boundary note on GetAllOrders.
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}

	outletID := ctx.Query("outlet_id")
	if outletID == "" {
		outletID = ctx.Query("restaurant_id")
	}

	// Falling back to "no filter" used to mean "every order on the
	// platform": any authenticated vendor who omitted the query parameter —
	// as the grocery dashboard always does — got every other vendor's orders.
	// The caller's own businesses and outlets are now the floor, and an
	// explicit outlet_id may only narrow within them.
	scope, err := c.vendor.GetVendorScope(ctx.Context(), uid)
	if err != nil {
		return response.InternalError(ctx, "could not resolve vendor")
	}
	if outletID != "" && !scope.Owns(outletID) {
		return response.Forbidden(ctx, "outlet does not belong to this account")
	}

	orders, err := c.repo.GetVendorOrders(ctx.Context(), ctx.Query("status"), outletID, scope)
	if err != nil {
		return response.InternalError(ctx, "could not fetch orders")
	}
	return response.Success(ctx, orders)
}

// PATCH /vendor/orders/:id/status  { status }
func (c *StorefrontController) UpdateVendorOrderStatus(ctx *fiber.Ctx) error {
	var body struct {
		Status string `json:"status"`
		// The preparation time the kitchen picked when accepting (moving to
		// preparing); optional, minutes.
		PrepMinutes int `json:"prep_minutes"`
		// The rider took the customer's cash; required to deliver a cash
		// order, so every cash payment is recorded.
		CashCollected bool `json:"cashCollected"`
		// The rider's proof: the store's pickup code or a handover photo,
		// and the customer's delivery code.
		PickupOtp      string `json:"pickupOtp"`
		PickupImageURL string `json:"pickupImageUrl"`
		DeliveryOtp    string `json:"deliveryOtp"`
		// Why the store cancels: items_ran_out, too_busy, closing_early, other.
		Reason string `json:"reason"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if body.Status == "" {
		return response.BadRequest(ctx, "status is required")
	}
	if body.PrepMinutes < 0 || body.PrepMinutes > repository.MaxPrepMinutes {
		return response.BadRequest(ctx, "prep_minutes must be between 1 and 180")
	}
	if !models.IsValidOrderStatus(body.Status) {
		return response.BadRequest(ctx, "invalid status value")
	}
	// Status comes from the restaurant or store selling the order, its rider
	// for delivery steps, or an admin, one step after another (see
	// repository.CheckStatusChange).
	orderID := ctx.Params("id")
	uid := userID(ctx)
	userType, _ := ctx.Locals("user_type").(string)
	found, seller, rider, err := c.repo.OrderActor(ctx.Context(), orderID, uid)
	if err != nil {
		log.Printf("order %s status: %v", orderID, err)
		return response.InternalError(ctx, "could not update order status")
	}
	if !found {
		return response.NotFound(ctx, "order not found")
	}
	steps, err := c.repo.OrderSteps(ctx.Context(), orderID)
	if err != nil {
		log.Printf("order %s status: %v", orderID, err)
		return response.InternalError(ctx, "could not update order status")
	}
	to := strings.ToLower(body.Status)
	if steps.Status == to && (seller || rider || userType == "admin") {
		// Already there, e.g. a retry after a dropped connection.
		return response.SuccessWithMessage(ctx, "updated", nil)
	}
	switch err := repository.CheckStatusChange(steps.Status, to, seller, rider, userType); {
	case errors.Is(err, repository.ErrStatusNotYours):
		return response.Forbidden(ctx, err.Error())
	case err != nil:
		return response.Error(ctx, fiber.StatusConflict, "STATUS_OUT_OF_ORDER", err.Error())
	}
	if steps.WaitBlocks(to) {
		return response.Error(ctx, fiber.StatusConflict, "WAITING_FOR_CUSTOMER", repository.ErrWaitingForCustomer.Error())
	}
	byRider := rider && !seller && userType != "admin"
	if to == "picked_up" && !byRider && !steps.HasRider {
		return response.Error(ctx, fiber.StatusConflict, "NO_RIDER_YET", "no rider has taken this order yet")
	}
	// The rider proves they're at the store with the store's pickup code,
	// or, when the store can't give it, a photo of the handover that Trdin
	// can look at later: taken for this order, really uploaded, and only
	// after the rider said they're at the store.
	if byRider && to == "picked_up" {
		switch {
		case body.PickupOtp != "":
			if resp, ok := c.checkCode(ctx, orderID, false, steps.PickupOTP, body.PickupOtp); !ok {
				return resp
			}
		case body.PickupImageURL != "":
			if ok, resp := c.checkPickupPhoto(ctx, orderID, uid, body.PickupImageURL); !ok {
				return resp
			}
		default:
			return response.Error(ctx, fiber.StatusBadRequest, "PICKUP_PROOF_NEEDED", "enter the store's pickup code or add a photo of the order")
		}
	}
	// The customer gives the rider the delivery code on receiving the order.
	if byRider && to == "delivered" {
		if resp, ok := c.checkCode(ctx, orderID, true, steps.DeliveryOTP, body.DeliveryOtp); !ok {
			return resp
		}
	}
	// The rider delivering a cash order records the cash first: a retry
	// after a failed status change finds it already collected.
	if to == "delivered" && byRider {
		cod, err := c.payments.PendingCOD(ctx.Context(), orderID)
		if err != nil {
			log.Printf("deliver %s: %v", orderID, err)
			return response.InternalError(ctx, "could not check the order's payment")
		}
		if cod != nil {
			if !body.CashCollected {
				return response.Error(ctx, fiber.StatusBadRequest, "CASH_NOT_COLLECTED",
					fmt.Sprintf("collect %.2f %s cash before marking this order delivered", cod.Amount, cod.Currency))
			}
			paid, err := c.payments.SetCODCollected(ctx.Context(), cod.ID, uid, false)
			if err != nil {
				log.Printf("deliver %s: %v", orderID, err)
				return response.InternalError(ctx, "could not record the cash")
			}
			// The cash is in, so the order is delivered either way; a missing
			// invoice is logged and made again by the cash route.
			if err := issueInvoice(ctx.Context(), c.payments, paid); err != nil {
				log.Printf("deliver %s: invoice: %v", orderID, err)
			}
		}
	}
	// Trdin cancels from Live orders, which refunds and tells everyone.
	if to == "cancelled" && userType == "admin" {
		return response.Error(ctx, fiber.StatusConflict, "USE_CANCEL", "cancel the order from Live orders, not by setting its status")
	}
	// The store cancelling: the customer and rider are told, the delivery
	// ends and nothing is charged (repository.StoreCancel).
	if to == "cancelled" && seller && userType != "admin" {
		switch err := c.repo.StoreCancel(ctx.Context(), uid, orderID, steps.Status, body.Reason); {
		case errors.Is(err, repository.ErrStatusChanged):
			return response.Error(ctx, fiber.StatusConflict, "STATUS_CHANGED", err.Error())
		case errors.Is(err, repository.ErrOrderClosed):
			return response.Error(ctx, fiber.StatusConflict, "STATUS_OUT_OF_ORDER", err.Error())
		case err != nil:
			log.Printf("order %s store cancel: %v", orderID, err)
			return response.InternalError(ctx, "could not cancel the order")
		}
		return response.SuccessWithMessage(ctx, "updated", nil)
	}
	if err := c.repo.UpdateOrderStatus(ctx.Context(), orderID, steps.Status, to); err != nil {
		if errors.Is(err, repository.ErrStatusChanged) {
			return response.Error(ctx, fiber.StatusConflict, "STATUS_CHANGED", err.Error())
		}
		log.Printf("order %s status: %v", orderID, err)
		return response.InternalError(ctx, "could not update order status")
	}
	if byRider && to == "picked_up" && body.PickupOtp == "" {
		if err := c.repo.RecordPickupPhoto(ctx.Context(), orderID, uid, body.PickupImageURL); err != nil {
			log.Printf("order %s pickup photo: %v", orderID, err)
		}
	}
	if to == "preparing" {
		if err := c.repo.AcceptOrder(ctx.Context(), orderID, body.PrepMinutes); err != nil {
			return response.InternalError(ctx, "could not save the preparation time")
		}
	}
	return response.SuccessWithMessage(ctx, "updated", nil)
}

// checkCode compares a pickup or delivery code the rider typed with the
// order's, using up one of its tries; ok is false when the answer (written
// to ctx and returned as resp) is a refusal.
func (c *StorefrontController) checkCode(ctx *fiber.Ctx, orderID string, delivery bool, want, got string) (resp error, ok bool) {
	claimed, err := c.repo.ClaimCodeTry(ctx.Context(), orderID, delivery)
	if err != nil {
		log.Printf("order %s: %v", orderID, err)
		return response.InternalError(ctx, "could not check the code"), false
	}
	if !claimed {
		return response.Error(ctx, fiber.StatusTooManyRequests, "CODE_LOCKED", repository.ErrCodeLocked.Error()), false
	}
	if !repository.CodeMatches(want, got) {
		if delivery {
			return response.Error(ctx, fiber.StatusBadRequest, "WRONG_DELIVERY_CODE",
				"that delivery code isn't right; ask the customer for the code in their app"), false
		}
		return response.Error(ctx, fiber.StatusBadRequest, "WRONG_PICKUP_CODE",
			"that pickup code isn't right; ask the store for it again"), false
	}
	if err := c.repo.ReturnCodeTry(ctx.Context(), orderID, delivery); err != nil {
		log.Printf("order %s: %v", orderID, err)
	}
	return nil, true
}

// ─── Complaints (JWT) ────────────────────────────────────────────────────────

// POST /complaints  { order_id?, complaint_type, description, priority? }
func (c *StorefrontController) CreateComplaint(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	var body map[string]any
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if strVal(body["description"]) == "" {
		return response.BadRequest(ctx, "description is required")
	}
	created, err := c.repo.CreateComplaint(ctx.Context(), uid, body)
	if errors.Is(err, repository.ErrNotYourOrder) {
		return response.Forbidden(ctx, err.Error())
	}
	if errors.Is(err, repository.ErrBadRefundAmount) {
		return response.BadRequest(ctx, err.Error())
	}
	if err != nil {
		log.Printf("file complaint: %v", err)
		return response.InternalError(ctx, "could not file complaint")
	}
	return response.Created(ctx, created)
}

// GET /my-complaints
func (c *StorefrontController) GetComplaints(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	list, err := c.repo.GetComplaints(ctx.Context(), uid)
	if err != nil {
		return response.InternalError(ctx, "could not fetch complaints")
	}
	return response.Success(ctx, list)
}

// ─── Refunds (JWT) ───────────────────────────────────────────────────────────

// POST /refunds  { payment_id?, amount, reason }
func (c *StorefrontController) CreateRefund(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	var body map[string]any
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	created, err := c.repo.CreateRefund(ctx.Context(), uid, body)
	if errors.Is(err, repository.ErrRefundAlreadyAsked) {
		return response.Error(ctx, fiber.StatusConflict, "REFUND_ALREADY_ASKED", err.Error())
	}
	if errors.Is(err, repository.ErrNotYourOrder) {
		return response.Forbidden(ctx, err.Error())
	}
	if errors.Is(err, repository.ErrBadRefundAmount) {
		return response.BadRequest(ctx, err.Error())
	}
	if err != nil {
		log.Printf("request refund: %v", err)
		return response.InternalError(ctx, "could not request refund")
	}
	return response.Created(ctx, created)
}

// strVal mirrors the repository helper for controller-side validation.
func strVal(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// GET /catalog/products/:id/options — customisation groups for one product.
// Public: the customisation sheet opens before a user is necessarily signed in.
func (c *StorefrontController) GetProductOptions(ctx *fiber.Ctx) error {
	productID := ctx.Params("id")
	if productID == "" {
		return response.BadRequest(ctx, "product id is required")
	}

	groups, err := c.repo.GetProductOptionGroups(ctx.Context(), productID)
	if err != nil {
		return response.InternalError(ctx, "could not fetch product options")
	}

	// An empty list is a valid answer: a product with nothing to customise.
	return response.Success(ctx, groups)
}

// GET /cart/quote?cart_type=food&region=SA&tip=0&coupon_code=SAVE15
//
// The fully priced bill for the signed-in user's cart. The customer app shows
// exactly these lines instead of computing fees and VAT itself.
func (c *StorefrontController) GetCartQuote(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}

	cartType := ctx.Query("cart_type")
	if cartType == "" {
		cartType = "food"
	}
	tip, _ := strconv.ParseFloat(ctx.Query("tip", "0"), 64)

	// The discount comes from the coupon code, priced on the server; a
	// client-supplied discount amount is not accepted.
	quote, err := c.repo.QuoteCart(ctx.Context(), uid, cartType, ctx.Query("region"), tip,
		ctx.Query("coupon_code"))
	if err != nil {
		return response.InternalError(ctx, "could not price cart")
	}
	return response.Success(ctx, quote)
}

// GET /config/billing?region=SA — the market's fee schedule.
//
// Public: the app shows delivery/minimum-order messaging before sign-in.
func (c *StorefrontController) GetBillingConfig(ctx *fiber.Ctx) error {
	cfg, err := c.billing.GetBillingConfig(ctx.Context(), ctx.Query("region"))
	if err != nil {
		return response.InternalError(ctx, "could not load billing config")
	}
	return response.Success(ctx, cfg)
}

// GET /admin/billing-config — every market's fee schedule, for the admin editor.
func (c *StorefrontController) ListBillingConfigs(ctx *fiber.Ctx) error {
	configs, err := c.billing.ListBillingConfigs(ctx.Context())
	if err != nil {
		return response.InternalError(ctx, "could not list billing configs")
	}
	return response.Success(ctx, configs)
}

// PUT /admin/billing-config/:region — change what customers are charged.
//
// Admin-only (enforced by the /admin/ prefix check in the v1 auth middleware).
// Values are validated in the repository, since they decide real money.
func (c *StorefrontController) UpdateBillingConfig(ctx *fiber.Ctx) error {
	region := ctx.Params("region")
	if region == "" {
		return response.BadRequest(ctx, "region is required")
	}

	var body repository.BillingConfig
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	body.RegionCode = region

	if err := c.billing.UpsertBillingConfig(ctx.Context(), body, userID(ctx)); err != nil {
		return response.BadRequest(ctx, err.Error())
	}

	saved, err := c.billing.GetBillingConfig(ctx.Context(), region)
	if err != nil {
		return response.InternalError(ctx, "saved, but could not read it back")
	}
	return response.SuccessWithMessage(ctx, "billing config updated", saved)
}

// POST /cart/quote — price the lines the client is showing.
//
// Public: the cart is usable before sign-in, and this reveals no private data
// (it prices products the catalog already exposes). Every price still comes
// from the database and the billing policy; the body only says which products
// and how many.
func (c *StorefrontController) PostCartQuote(ctx *fiber.Ctx) error {
	var body struct {
		CartType   string                 `json:"cart_type"`
		Region     string                 `json:"region"`
		Tip        float64                `json:"tip"`
		CouponCode string                 `json:"coupon_code"`
		Lines      []repository.QuoteLine `json:"lines"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if body.CartType == "" {
		body.CartType = "food"
	}

	quote, err := c.repo.QuoteLines(ctx.Context(), body.CartType, body.Region,
		body.Tip, body.CouponCode, body.Lines)
	if errors.Is(err, repository.ErrTooManyLines) {
		return response.BadRequest(ctx, err.Error())
	}
	if err != nil {
		return response.InternalError(ctx, "could not price cart")
	}
	return response.Success(ctx, quote)
}

// checkPickupPhoto reports whether a rider's pickup photo may stand in for
// the store's code; when not, resp is the reply sent.
func (c *StorefrontController) checkPickupPhoto(ctx *fiber.Ctx, orderID, riderID, url string) (ok bool, resp error) {
	if !repository.IsPickupPhotoFor(url, orderID) {
		return false, response.Error(ctx, fiber.StatusBadRequest, "PICKUP_PHOTO_INVALID",
			"take the photo for this order in the app")
	}
	arrived, err := c.repo.RiderArrivedAtStore(ctx.Context(), orderID, riderID)
	if err != nil {
		log.Printf("pickup %s: %v", orderID, err)
		return false, response.InternalError(ctx, "could not check the pickup")
	}
	if !arrived {
		return false, response.Error(ctx, fiber.StatusConflict, "NOT_AT_STORE",
			"say you're at the store before picking up with a photo")
	}
	if err := c.photoUploaded(ctx.Context(), url); err != nil {
		log.Printf("pickup %s photo: %v", orderID, err)
		return false, response.Error(ctx, fiber.StatusBadRequest, "PICKUP_PHOTO_INVALID",
			"the photo didn't upload, take it again")
	}
	return true, nil
}

// storeClosed answers 409 STORE_CLOSED, with why (switched_off or hours) and,
// for hours, when ordering opens (HH:MM) in the details.
// outOfStock answers 409 OUT_OF_STOCK when err is a grocery item with too
// few left, with how many there are; nil for any other error.
func outOfStock(ctx *fiber.Ctx, err error) error {
	var gone *repository.OutOfStockError
	if !errors.As(err, &gone) {
		return nil
	}
	return response.ErrorWithDetails(ctx, fiber.StatusConflict, "OUT_OF_STOCK", gone.Error(), []response.ErrorDetail{
		{Field: "item", Message: gone.Item}, {Field: "left", Message: strconv.Itoa(gone.Left)}})
}

func storeClosed(ctx *fiber.Ctx, e *repository.StoreClosedError) error {
	return response.ErrorWithDetails(ctx, fiber.StatusConflict, "STORE_CLOSED", e.Error(), []response.ErrorDetail{
		{Field: "store", Message: e.Store}, {Field: "closed_reason", Message: e.ClosedReason}, {Field: "opens_at", Message: e.OpensAt}})
}
