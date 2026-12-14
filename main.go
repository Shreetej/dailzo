package main

import (
	"context"
	"dailzo/config"
	"dailzo/controllers"
	"dailzo/db"
	"dailzo/internal/api"
	"dailzo/internal/server"
	ws "dailzo/internal/websocket"
	"dailzo/middleware"
	"dailzo/models"
	"dailzo/payments"
	"dailzo/pkg/assist"
	"dailzo/pkg/assist/onnxembed"
	"dailzo/pkg/i18n"
	"dailzo/pkg/response"
	"dailzo/pkg/storage"
	"dailzo/repository"
	"dailzo/routes"
	"dailzo/utils"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/compress"
	"github.com/gofiber/fiber/v2/middleware/cors"
	"github.com/gofiber/fiber/v2/middleware/limiter"
	"github.com/gofiber/fiber/v2/middleware/logger"
	"github.com/gofiber/fiber/v2/middleware/recover"
	"github.com/gofiber/websocket/v2"
)

func main() {
	// Order times, shifts and payout weeks are the market's wall clock, as
	// the apps show them, whatever zone the host runs in (see db.Connect).
	time.Local = models.MarketLocation()

	// Load config and setup logger
	cfg := config.LoadConfig()
	log := config.SetupLogger()

	// Fail-safe check on the JWT secret — do not run with a weak/default secret
	// in production. Empty is fatal; the known-weak default logs a loud warning.
	if cfg.JWTSecret == "" {
		log.Fatal().Msg("JWT_SECRET is not set — refusing to start")
	}
	if cfg.JWTSecret == "secret" || len(cfg.JWTSecret) < 16 {
		log.Warn().Msg("JWT_SECRET is weak/default — set a strong (32+ char) secret before production")
	}

	// Connect to database
	db.ConnectDatabase(cfg)
	defer db.CloseDatabase()

	fmt.Print("User details:")

	// ─── Repositories ───────────────────────────────────────────────────
	userRepo := repository.NewUserRepository(db.DB)
	otpRepo := repository.NewOTPRepository(db.DB)
	addressRepo := repository.NewAddressRepository(db.DB)
	foodProductRepo := repository.NewFoodProductRepository(db.DB)
	orderRepo := repository.NewOrderRepository(db.DB)
	ratingRepo := repository.NewRatingRepository(db.DB)

	// New repositories for v1 API
	deliveryRepo := repository.NewDeliveryRepository(db.DB)
	deliveryVendorRepo := repository.NewDeliveryVendorRepository(db.DB)
	groceryRepo := repository.NewGroceryRepository(db.DB)
	adminRepo := repository.NewAdminRepository(db.DB)

	// Vendor-facing complaints and outlet ratings. The Partner app has always
	// called these endpoints; they had no server-side implementation, so every
	// complaint and ratings screen in the app 404'd.
	vendorSupportRepo := repository.NewVendorSupportRepository(db.DB)
	vendorSupportController := controllers.NewVendorSupportController(vendorSupportRepo)
	complaintCaseRepo := repository.NewComplaintCaseRepository(db.DB)
	complaintCaseController := controllers.NewComplaintCaseController(complaintCaseRepo, vendorSupportRepo)

	// Server-driven i18n: translate-on-write + admin-configurable surfaces.
	translator := i18n.NewTranslator()
	translationRepo := repository.NewTranslationRepository(db.DB, translator)
	configRepo := repository.NewConfigRepository(db.DB, translationRepo)
	configController := controllers.NewConfigController(configRepo)

	// ─── Legacy Controllers ─────────────────────────────────────────────
	userController := controllers.NewUserController(userRepo, otpRepo)
	addressController := controllers.NewAddressController(addressRepo)
	foodProductController := controllers.NewFoodProductController(foodProductRepo, translationRepo)
	ratingController := controllers.NewRatingController(ratingRepo)
	marketingRepo := repository.NewMarketingRepository(db.DB)
	registrationRepo := repository.NewRegistrationRepository(db.DB)
	marketingController := controllers.NewMarketingController(marketingRepo, registrationRepo)
	notificationsController := controllers.NewNotificationsController(repository.NewNotificationRepository(db.DB))
	registrationController := controllers.NewRegistrationController(registrationRepo)

	// Object storage is optional at startup: without S3_* the server still
	// runs and POST /uploads answers 503.
	store, err := storage.New(cfg.Storage())
	if err != nil {
		if !errors.Is(err, storage.ErrNotConfigured) {
			log.Fatal().Err(err).Msg("object storage misconfigured")
		}
		log.Warn().Msg("object storage not configured — file uploads disabled")
		store = nil
	}
	uploadController := controllers.NewUploadController(store)
	var media controllers.MediaSource
	if store != nil {
		media = store // a nil *Store in the interface would not compare nil
	}
	mediaController := controllers.NewMediaController(media)
	var joinFiles repository.JoinFiles
	var fileLinks controllers.FileLinks
	if store != nil {
		joinFiles, fileLinks = store, store
	}
	// Trdin Assist: the customer chat, answered from help topics, with a
	// hand-off to a person (agents are admins). It matches messages by
	// meaning with a small multilingual model when the server is built with
	// it (the Dockerfile does) and ASSIST_MODEL_DIR is set; otherwise, or if
	// the model won't load, by keywords.
	var assistMatcher assist.Matcher
	if dir := os.Getenv("ASSIST_MODEL_DIR"); dir != "" {
		model, closeModel, err := onnxembed.Load(dir, os.Getenv("ONNXRUNTIME_LIB"))
		if err != nil {
			log.Warn().Err(err).Msg("assist: model not loaded, matching by keywords")
		} else {
			defer closeModel()
			assistMatcher = assist.NewEmbedMatcher(model, onnxembed.Thresholds)
			log.Info().Msg("assist: matching by meaning (embedding model)")
		}
	}
	supportController := controllers.NewSupportController(repository.NewSupportRepository(db.DB), assistMatcher)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := supportController.WarmAssist(ctx); err != nil {
			log.Warn().Err(err).Msg("assist: warm-up failed; the first message will be slower")
		}
	}()
	storefrontRepo := repository.NewStorefrontRepository(db.DB)
	// Fees and VAT are a server-owned policy an admin edits, not constants in
	// the mobile apps.
	billingRepo := repository.NewBillingRepository(db.DB)
	storefrontController := controllers.NewStorefrontController(storefrontRepo, translationRepo, vendorSupportRepo, billingRepo,
		repository.NewPaymentV2Repository(db.DB))

	// Vendor "Product Intelligence" analytics (top products/categories,
	// low sellers) aggregated from orders.items jsonb.
	analyticsRepo := repository.NewAnalyticsRepository(db.DB)
	analyticsController := controllers.NewAnalyticsController(analyticsRepo)
	onboardingController := controllers.NewOnboardingController(repository.NewOnboardingRepository(db.DB))

	// Delivery-partner intelligence (earnings, SLA, peak-time insights, payout).
	deliveryAnalyticsRepo := repository.NewDeliveryAnalyticsRepository(db.DB)
	deliveryAnalyticsController := controllers.NewDeliveryAnalyticsController(deliveryAnalyticsRepo)

	// Payments redesign (docs/PAYMENTS_REDESIGN.md): immediate-capture + COD,
	// gateway behind an interface (mock until HyperPay/PayTabs creds exist).
	paymentV2Repo := repository.NewPaymentV2Repository(db.DB)
	// The mock gateway takes card payments without moving any money, so it
	// is plugged in only where PAYMENTS_MOCK_GATEWAY=on (test environments);
	// elsewhere card payments answer "no payment gateway configured" until a
	// real one is added. Its webhooks must be signed with
	// MOCK_WEBHOOK_SECRET.
	paymentGateways := map[string]payments.Gateway{}
	if os.Getenv("PAYMENTS_MOCK_GATEWAY") == "on" {
		paymentGateways[models.GatewayMock] = payments.NewMockGateway(os.Getenv("MOCK_WEBHOOK_SECRET"))
		log.Warn().Msg("payments: mock card gateway is on (no money moves)")
	}
	paymentV2Controller := controllers.NewPaymentV2Controller(paymentV2Repo, paymentGateways, models.GatewayMock)
	storefrontController.TakeOnlinePayments(len(paymentGateways) > 0)
	adminPartnerController := controllers.NewAdminPartnerController(adminRepo)

	// ─── WebSocket Hub ──────────────────────────────────────────────────
	// Created before apiServer so the delivery location-ping handler can
	// broadcast through it (previously nothing ever fed the hub at all).
	hub := ws.NewHub()
	go hub.Run()

	// ─── v1 API Server (implements OpenAPI ServerInterface) ─────────────
	authThrottle := repository.NewAuthThrottle(db.DB, cfg.JWTSecret)
	apiServer := server.NewServer(
		userRepo, orderRepo, foodProductRepo,
		deliveryRepo, deliveryVendorRepo, groceryRepo, adminRepo, otpRepo,
		authThrottle,
		hub, store,
	)
	// Partner accounts are made once the email's owner types the code sent.
	signupCodes := server.NewSignupCodes(userRepo, repository.NewPendingSignupRepository(db.DB, cfg.JWTSecret), authThrottle)

	// ─── Payment background jobs (docs/PAYMENTS_REDESIGN.md) ────────────
	// Reconciliation on the configured cadence + status-poll backstop for
	// payments stuck awaiting a webhook.
	jobCtx := context.Background()
	go payments.StartReconciliationScheduler(jobCtx, paymentV2Repo)
	go payments.StartStatusPollBackstop(jobCtx, paymentV2Repo, paymentGateways, 2*time.Minute, 10*time.Minute)

	// Phone notifications for Trdin's steps, when FCM credentials are here.
	if _, err := os.Stat(utils.FCMCredentialsFile); err == nil {
		repository.PushNotify = utils.SendNotification
	} else {
		log.Warn().Msg("FCM credentials not found: Trdin notices are not pushed")
	}

	// Order rules (auto-cancel, store and fleet warnings) and timed partner
	// actions ending, once a minute. An advisory lock keeps it to one
	// instance at a time.
	orderControlRepo := repository.NewOrderControlRepository(db.DB)
	payoutRepo := repository.NewPayoutRepository(db.DB)
	trdinControl := controllers.NewTrdinControlController(orderControlRepo, repository.NewPartnerActionsRepository(db.DB))
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-jobCtx.Done():
				return
			case <-t.C:
				runCtx, cancel := context.WithTimeout(jobCtx, 50*time.Second)
				if err := orderControlRepo.RunRules(runCtx); err != nil {
					log.Error().Err(err).Msg("order rules run failed")
				}
				if err := payoutRepo.MakeDueWeeks(runCtx); err != nil {
					log.Error().Err(err).Msg("weekly payouts failed")
				}
				cancel()
			}
		}
	}()

	// ─── Fiber App ──────────────────────────────────────────────────────
	// Behind Railway's edge every request arrives from the edge, so without
	// this the per-address limits below (and sign-in limits' logs) would see
	// one address for all users. The edge replaces X-Real-IP with the real
	// client's address on every request, so a caller can't fake it there.
	// CLIENT_IP_HEADER overrides it; locally, with no proxy, it stays off,
	// since a caller could then set the header to anything.
	clientIPHeader := os.Getenv("CLIENT_IP_HEADER")
	if clientIPHeader == "" && os.Getenv("RAILWAY_ENVIRONMENT") != "" {
		clientIPHeader = "X-Real-IP"
	}
	if clientIPHeader == "-" {
		clientIPHeader = ""
	}
	app := fiber.New(fiber.Config{
		ProxyHeader:        clientIPHeader,
		EnableIPValidation: true,
		ReadTimeout:        15 * time.Second,
		WriteTimeout:       15 * time.Second,
		IdleTimeout:        60 * time.Second,
		BodyLimit:          10 * 1024 * 1024, // 10 MB
		ErrorHandler: func(c *fiber.Ctx, err error) error {
			code := fiber.StatusInternalServerError
			if e, ok := err.(*fiber.Error); ok {
				code = e.Code
			}
			return response.Error(c, code, "ERROR", err.Error())
		},
	})

	// Global middleware
	app.Use(recover.New())
	app.Use(compress.New())

	// Access logging — no request/audit trail existed at all before this
	// (only ad-hoc application logs). Format omits headers/body so it
	// doesn't leak Authorization tokens or request payloads into logs.
	app.Use(logger.New(logger.Config{
		Format: "${time} ${status} ${latency} ${method} ${path} ${ip}\n",
	}))

	// CORS — restrict to configured origins in production (CORS_ORIGINS,
	// comma-separated); defaults to "*" for local dev. A wide-open origin
	// combined with credentialed (Authorization-header) requests is unsafe in
	// production, so refuse to start rather than silently serve that
	// combination — APP_ENV must be set explicitly to allow "*".
	//
	// "none" is the third answer, and the right one for this API today: its
	// clients are the two Flutter apps, which send no Origin header at all,
	// so CORS never applies to them and there is no real browser origin to
	// name. Naming a fake one to satisfy the check would be worse than saying
	// plainly that no browser may call this API cross-origin.
	corsOrigins := strings.TrimSpace(cfg.CORSOrigins)
	switch corsOrigins {
	case "none":
		log.Info().Msg("CORS_ORIGINS=none — no cross-origin browser access; native app clients are unaffected.")
	case "", "*":
		if cfg.AppEnv == "production" {
			log.Fatal().Msg("CORS_ORIGINS is unset/\"*\" with APP_ENV=production — refusing to start with a wide-open CORS policy. Set CORS_ORIGINS to your real frontend origin(s), or to \"none\" if only native apps call this API.")
		}
		app.Use(cors.New(cors.Config{
			AllowOrigins: "*",
			AllowMethods: "GET,POST,PUT,PATCH,DELETE,OPTIONS",
			AllowHeaders: "Origin,Content-Type,Accept,Authorization",
			MaxAge:       300,
		}))
	default:
		// Fiber panics on a malformed origin, with a stack trace and no hint
		// about which value was wrong. Check first and say so plainly.
		if bad := invalidOrigins(corsOrigins); len(bad) > 0 {
			log.Fatal().Msgf("CORS_ORIGINS contains %d value(s) that are not valid origins: %s. "+
				"Each must be scheme://host[:port] with no trailing slash or path (e.g. https://app.example.com), "+
				"or use \"none\" when only native apps call this API.",
				len(bad), strings.Join(bad, ", "))
		}
		app.Use(cors.New(cors.Config{
			AllowOrigins: corsOrigins,
			AllowMethods: "GET,POST,PUT,PATCH,DELETE,OPTIONS",
			AllowHeaders: "Origin,Content-Type,Accept,Authorization",
			MaxAge:       300,
		}))
	}

	// Rate limiting — throttles brute force / abuse. Generous global cap;
	// skips health check and websocket upgrades. Cap is overridable via
	// RATE_LIMIT_MAX (defaults to 300 requests/minute per IP).
	rateLimitMax := 300
	if v := os.Getenv("RATE_LIMIT_MAX"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			rateLimitMax = n
		}
	}
	app.Use(limiter.New(limiter.Config{
		Max:        rateLimitMax,
		Expiration: 1 * time.Minute,
		Next: func(c *fiber.Ctx) bool {
			p := c.Path()
			return p == "/health" || strings.HasPrefix(p, "/ws")
		},
		LimitReached: func(c *fiber.Ctx) error {
			return response.Error(c, fiber.StatusTooManyRequests, "RATE_LIMITED",
				"Too many requests, please slow down.")
		},
	}))

	// ─── Health Check ───────────────────────────────────────────────────
	app.Get("/health", healthCheck)

	// ─── Legacy Routes (/api) ───────────────────────────────────────────
	// Only what the customer app still calls: its own addresses, favourites
	// and rating an order it received. Everything else moved to /api/v1.
	routes.SetupRoutes(app, userController, addressController, ratingController)

	// ─── v1 API Routes (/api/v1) ────────────────────────────────────────
	v1 := app.Group("/api/v1")

	// Auth endpoints must be reachable without a token; everything else on
	// v1 goes through JWT.
	publicV1Paths := map[string]bool{
		"/api/v1/auth/login":           true,
		"/api/v1/auth/signup":          true,
		"/api/v1/auth/send-otp":        true,
		"/api/v1/auth/verify-otp":      true,
		"/api/v1/auth/forgot-password": true,
		"/api/v1/auth/reset-password":  true,
		"/api/v1/is-user-registered":   true,
	}
	jwtHandler := middleware.JWTMiddleware()
	// Every /api/v1/admin route is admin only, before any route is matched.
	// v1Auth's prefix check below only runs for the generated handlers,
	// which are registered last, so explicit routes once slipped past it.
	v1.Use("/admin", jwtHandler, middleware.AdminOnly())
	v1Auth := func(c *fiber.Ctx) error {
		if publicV1Paths[strings.ToLower(c.Path())] {
			return c.Next()
		}
		// The generated /admin/* routes (approvals, partners, complaints, KPIs)
		// were previously reachable by any authenticated user — this whole
		// route group only ever got v1Auth's plain JWT check, never
		// middleware.AdminOnly(), unlike /config/* and /users which chain it
		// explicitly. middleware.AuthenticateRequest (unlike JWTMiddleware)
		// doesn't call c.Next() itself, so the admin-role check below can run
		// between authentication and the real handler.
		if !middleware.AuthenticateRequest(c) {
			return nil // 401 already written
		}
		if strings.HasPrefix(strings.ToLower(c.Path()), "/api/v1/admin") {
			userType, _ := c.Locals("user_type").(string)
			if userType != "admin" {
				return response.Forbidden(c, "Insufficient permissions")
			}
		}
		return c.Next()
	}

	// Marketing & vendor-ops routes on v1 (same handlers as the legacy /api
	// copies registered in routes.SetupRoutes). Registered before the
	// generated handlers so they are not shadowed.
	// Read-only public marketing displays (customer app shows these on Home
	// before/without a vendor session) stay public. Everything that mutates
	// vendor/order state, or reads a specific order's contents, requires auth.
	v1.Get("/marketing/discounts", marketingController.GetDiscounts)
	v1.Post("/marketing/discounts", jwtHandler, marketingController.CreateDiscount)
	v1.Get("/marketing/ads", marketingController.GetAdCampaigns)
	v1.Post("/marketing/ads", jwtHandler, marketingController.CreateAdCampaign)
	v1.Post("/marketing/ads/:id/stop", jwtHandler, marketingController.StopAdCampaign)
	v1.Post("/marketing/ads/:id/tap", jwtHandler, marketingController.TapAd)
	v1.Post("/marketing/ads/:id/pause", jwtHandler, marketingController.PauseAdCampaign)
	v1.Post("/marketing/ads/:id/resume", jwtHandler, marketingController.ResumeAdCampaign)
	v1.Get("/marketing/ads/packs", marketingController.GetAdPacks)
	v1.Get("/vendor/marketing/discounts", jwtHandler, marketingController.GetMyDiscounts)
	v1.Get("/vendor/marketing/ads", jwtHandler, marketingController.GetMyAdCampaigns)
	v1.Get("/orders/:order_id/out-of-stock", jwtHandler, marketingController.GetOrderOutOfStockItems)
	// Notifications: every account's own list behind the bell.
	v1.Get("/notifications", jwtHandler, notificationsController.List)
	v1.Post("/notifications/read", jwtHandler, notificationsController.MarkRead)
	// New outlets go through POST /vendor/outlets, which checks hours,
	// charges and cuisines; this older route saved the body unchecked and
	// let the caller pick the outlet's id.
	v1.Post("/restaurant/:restaurant_id/outlets", jwtHandler, func(c *fiber.Ctx) error {
		return response.Error(c, fiber.StatusGone, "USE_VENDOR_OUTLETS", "add outlets with POST /vendor/outlets")
	})

	// ─── Storefront (customer app) ──────────────────────────────────────
	// Catalog browse is public; cart/orders/complaints/refunds require JWT
	// (they read the authenticated user via ctx.Locals("user_id")).
	v1.Get("/catalog/categories", storefrontController.GetCategories)
	v1.Get("/catalog/products", storefrontController.GetProducts)
	v1.Get("/catalog/restaurants", storefrontController.GetRestaurants)
	v1.Get("/catalog/popular", storefrontController.GetPopular)
	// Customisation groups for one product. Registered after the plain
	// /catalog/products route so it doesn't shadow it.
	v1.Get("/catalog/products/:id/options", storefrontController.GetProductOptions)
	// Billing policy + the priced cart. The apps render these rather than
	// computing fees or VAT themselves.
	v1.Get("/config/billing", storefrontController.GetBillingConfig)
	v1.Get("/admin/billing-config", jwtHandler, middleware.AdminOnly(), storefrontController.ListBillingConfigs)
	deliveryAreaController := controllers.NewDeliveryAreaController(repository.NewDeliveryAreaRepository(db.DB))
	v1.Get("/admin/delivery-areas", jwtHandler, middleware.AdminOnly(), deliveryAreaController.Get)
	v1.Put("/admin/delivery-areas/countries/:region", jwtHandler, middleware.AdminOnly(), deliveryAreaController.SetCountry)
	v1.Put("/admin/delivery-areas/stores/:id", jwtHandler, middleware.AdminOnly(), deliveryAreaController.SetStore)
	v1.Post("/admin/delivery-areas/stores/:id/ask-pin", jwtHandler, middleware.AdminOnly(), deliveryAreaController.AskForPin)
	v1.Put("/admin/billing-config/:region", jwtHandler, middleware.AdminOnly(), storefrontController.UpdateBillingConfig)
	v1.Get("/cart/quote", jwtHandler, storefrontController.GetCartQuote)
	// Prices the lines the client is displaying, so the bill can't disagree
	// with the list above it when the local and server carts drift apart.
	v1.Post("/cart/quote", storefrontController.PostCartQuote)

	// Server-driven config: options (enum lists) + content sections + category
	// CRUD. GETs are public and localized via Accept-Language; mutations require
	// auth (admin). Content added here is auto-translated on write.
	v1.Get("/config/options", configController.GetOptions)
	v1.Get("/config/sections", configController.GetSections)
	v1.Post("/config/options", jwtHandler, middleware.AdminOnly(), configController.UpsertOption)
	v1.Delete("/config/options/:id", jwtHandler, middleware.AdminOnly(), configController.DeleteOption)
	v1.Post("/config/sections", jwtHandler, middleware.AdminOnly(), configController.UpsertSection)
	v1.Delete("/config/sections/:id", jwtHandler, middleware.AdminOnly(), configController.DeleteSection)
	v1.Post("/config/categories", jwtHandler, middleware.AdminOnly(), configController.UpsertCategory)
	v1.Delete("/config/categories/:id", jwtHandler, middleware.AdminOnly(), configController.DeleteCategory)
	v1.Put("/config/translations", jwtHandler, middleware.AdminOnly(), configController.SetTranslation)
	v1.Get("/cart", jwtHandler, storefrontController.GetCart)
	v1.Post("/cart/items", jwtHandler, storefrontController.AddCartItem)
	v1.Patch("/cart/items/:id", jwtHandler, storefrontController.UpdateCartItem)
	v1.Delete("/cart/items/:id", jwtHandler, storefrontController.DeleteCartItem)
	v1.Delete("/cart", jwtHandler, storefrontController.ClearCart)
	v1.Post("/orders", jwtHandler, storefrontController.CreateOrder)
	v1.Get("/my-orders", jwtHandler, storefrontController.GetMyOrders)
	v1.Get("/order/:id", jwtHandler, storefrontController.GetOrder)
	v1.Get("/vendor/orders", jwtHandler, storefrontController.GetVendorOrders)
	v1.Patch("/vendor/orders/:id/status", jwtHandler, storefrontController.UpdateVendorOrderStatus)
	v1.Post("/complaints", jwtHandler, storefrontController.CreateComplaint)
	v1.Get("/my-complaints", jwtHandler, storefrontController.GetComplaints)
	// Vendor product create/delete on v1 (maps to the food-product controller;
	// request-shape reconciliation with the vendor Product model is Phase 3).
	v1.Post("/products", jwtHandler, foodProductController.CreateFoodProduct)
	v1.Delete("/products/:id", jwtHandler, foodProductController.DeleteFoodProduct)
	// A partner's customer choices on their own dish (Portion, Add-ons ...).
	productOptionsController := controllers.NewProductOptionsController(storefrontRepo, foodProductRepo)
	v1.Put("/vendor/products/order", jwtHandler, productOptionsController.SaveOrder)
	v1.Put("/vendor/products/times", jwtHandler, productOptionsController.SaveTimes)
	v1.Get("/vendor/product-options", jwtHandler, productOptionsController.OwnOptions)
	v1.Get("/vendor/products/:id/options", jwtHandler, productOptionsController.GetOptions)
	v1.Put("/vendor/products/:id/options", jwtHandler, productOptionsController.SaveOptions)
	v1.Post("/refunds", jwtHandler, storefrontController.CreateRefund)

	// Vendor Product Intelligence analytics.
	v1.Get("/analytics/vendor/products/trending", jwtHandler, analyticsController.ProductTrends)
	v1.Get("/analytics/vendor/categories/trending", jwtHandler, analyticsController.CategoryTrends)
	v1.Get("/analytics/vendor/products/low-sellers", jwtHandler, analyticsController.LowSellers)
	v1.Get("/vendor/search-demand/unmet", jwtHandler, analyticsController.UnmetDemand)
	// The restaurant dashboard's payout card. Scoped to the caller's own
	// items in delivered orders (it used to add up every restaurant).
	v1.Get("/vendor/payout-summary", jwtHandler, analyticsController.PayoutSummary)
	v1.Get("/vendor/reports/summary", jwtHandler, analyticsController.Report)
	// Vendor store open/closed switch (restaurant + grocery).
	v1.Get("/vendor/store-status", jwtHandler, analyticsController.GetStoreStatus)
	v1.Put("/vendor/store-status", jwtHandler, analyticsController.SetStoreStatus)

	// GetDeliveryAvailable/PostDeliveryAvailableClaim, the grocery dashboard
	// handlers below, etc. aren't part of the OpenAPI-generated
	// api.ServerInterface apiServer is typed as, hence the concrete-type
	// assertion (same underlying *server.Server either way).
	deliveryQueue := apiServer.(*server.Server)

	// Grocery vendor dashboard. These handlers already existed in
	// internal/server/grocery_handlers.go but were never registered as
	// routes, so the vendor app's grocery dashboard/profile screens 404'd
	// on every one of these and silently fell back to client-side mock data.
	// payout-summary specifically used to be routed to the platform-wide
	// analyticsController.PayoutSummary (aggregate revenue across ALL
	// grocery vendors) instead of this vendor-scoped one — any grocery
	// vendor would see every other vendor's revenue summed into their own
	// "next payout" figure.
	v1.Post("/grocery/onboarding", jwtHandler, deliveryQueue.PostGroceryOnboarding)
	v1.Get("/grocery/profile", jwtHandler, deliveryQueue.GetGroceryProfile)
	v1.Get("/grocery/kpis", jwtHandler, deliveryQueue.GetGroceryKpis)
	v1.Get("/grocery/expiry-alerts", jwtHandler, deliveryQueue.GetGroceryExpiryAlerts)
	v1.Get("/grocery/stock-alerts", jwtHandler, deliveryQueue.GetGroceryStockAlerts)
	v1.Get("/grocery/settings", jwtHandler, deliveryQueue.GetGrocerySettings)
	v1.Get("/grocery/documents", jwtHandler, deliveryQueue.GetGroceryDocuments)
	v1.Get("/grocery/payout-account", jwtHandler, deliveryQueue.GetGroceryPayoutAccount)
	v1.Get("/grocery/payout-summary", jwtHandler, deliveryQueue.GetGroceryPayoutSummary)
	// Customer search-demand logging (feeds vendor unmet-demand). Public —
	// search demand is often pre-login/anonymous; user_id is captured when present.
	v1.Post("/search-log", middleware.OptionalJWTMiddleware(), analyticsController.LogSearch)

	// Delivery vendor (fleet/agency) — the caller's own profile (which
	// includes their invite_code once approved) and their own riders' review
	// queue. Ownership-scoped by the caller's user_id inside each handler,
	// not by a path parameter, so one fleet can't touch another's riders.
	v1.Get("/delivery-vendor/mine", jwtHandler, deliveryQueue.GetDeliveryVendorMine)
	v1.Get("/delivery-vendor/riders", jwtHandler, deliveryQueue.GetDeliveryVendorRiders)
	v1.Post("/delivery-vendor/riders/:id/approve", jwtHandler, deliveryQueue.PostDeliveryVendorRidersApprove)
	v1.Post("/delivery-vendor/riders/:id/reject", jwtHandler, deliveryQueue.PostDeliveryVendorRidersReject)
	v1.Get("/delivery-vendor/riders/active", jwtHandler, deliveryQueue.GetDeliveryVendorRidersActive)
	v1.Get("/delivery-vendor/riders/suspended", jwtHandler, deliveryQueue.GetDeliveryVendorRidersSuspended)
	// Suspend and reinstate go through Trdin's partner actions: a fleet
	// can't lift Trdin's suspension, nor suspend again a rider Trdin
	// reinstated on appeal.
	v1.Post("/delivery-vendor/riders/:id/suspend", jwtHandler, trdinControl.FleetSuspend)
	v1.Post("/delivery-vendor/riders/:id/reinstate", jwtHandler, trdinControl.FleetReinstate)
	v1.Post("/delivery-vendor/riders/:id/release-order", jwtHandler, trdinControl.FleetRelease)
	// Complaints on orders this fleet's own riders delivered — resolve
	// (service-level, no refund authority), escalate (hand off to platform
	// admin), or log an investigation update without closing it.
	// Fleet dashboard + payouts, aggregated over this fleet's own riders.
	v1.Get("/delivery-vendor/kpis", jwtHandler, deliveryQueue.GetDeliveryVendorKpis)
	v1.Get("/delivery-vendor/payout-summary", jwtHandler, deliveryQueue.GetDeliveryVendorPayoutSummary)
	v1.Get("/delivery-vendor/earnings", jwtHandler, deliveryQueue.GetDeliveryVendorRiderEarnings)
	// Best riders, each rider's scorecard, and complaints as cases.
	fleetScoreController := controllers.NewFleetScoreController(repository.NewFleetScoreRepository(db.DB), complaintCaseRepo)
	v1.Get("/delivery-vendor/best-riders", jwtHandler, fleetScoreController.BestRiders)
	v1.Get("/delivery-vendor/riders/:id/score", jwtHandler, fleetScoreController.RiderScore)
	v1.Get("/delivery-vendor/cases", jwtHandler, fleetScoreController.Cases)
	fleetRewardsController := controllers.NewFleetRewardsController(repository.NewFleetRewardsRepository(db.DB))
	v1.Get("/delivery-vendor/rewards", jwtHandler, fleetRewardsController.Get)
	v1.Put("/delivery-vendor/rewards", jwtHandler, fleetRewardsController.Save)
	v1.Get("/delivery/rewards", jwtHandler, fleetRewardsController.ForRider)
	// Rider shifts are set by Trdin admin (common shifts, or a fleet's own);
	// riders book them and fleet owners see who booked.
	shifts := controllers.NewShiftController(repository.NewShiftRepository(db.DB))
	// Trdin's final say: live orders, order rules, partner actions, appeals.
	v1.Get("/admin/live-orders", jwtHandler, middleware.AdminOnly(), trdinControl.Live)
	// Every order, finished ones too, and one order (the same page as a live one).
	v1.Get("/admin/orders", jwtHandler, middleware.AdminOnly(), trdinControl.Orders)
	v1.Get("/admin/orders/:id", jwtHandler, middleware.AdminOnly(), trdinControl.Order)
	v1.Get("/admin/live-orders/:id", jwtHandler, middleware.AdminOnly(), trdinControl.Order)
	v1.Get("/admin/live-orders/:id/riders", jwtHandler, middleware.AdminOnly(), trdinControl.OnlineRiders)
	v1.Post("/admin/live-orders/:id/assign", jwtHandler, middleware.AdminOnly(), trdinControl.Assign)
	v1.Post("/admin/live-orders/:id/reoffer", jwtHandler, middleware.AdminOnly(), trdinControl.Reoffer)
	v1.Post("/admin/live-orders/:id/release", jwtHandler, middleware.AdminOnly(), trdinControl.Release)
	v1.Post("/admin/live-orders/:id/cancel", jwtHandler, middleware.AdminOnly(), trdinControl.Cancel)
	v1.Get("/admin/order-rules", jwtHandler, middleware.AdminOnly(), trdinControl.Rules)
	v1.Put("/admin/order-rules", jwtHandler, middleware.AdminOnly(), trdinControl.SaveRules)
	v1.Get("/admin/partner-control", jwtHandler, middleware.AdminOnly(), trdinControl.Partners)
	v1.Get("/admin/partner-control/:type/:id", jwtHandler, middleware.AdminOnly(), trdinControl.History)
	v1.Post("/admin/partner-control/:type/:id", jwtHandler, middleware.AdminOnly(), trdinControl.Act)
	v1.Post("/admin/partner-actions/:id/lift", jwtHandler, middleware.AdminOnly(), trdinControl.Lift)
	v1.Get("/admin/appeals", jwtHandler, middleware.AdminOnly(), trdinControl.Appeals)
	v1.Post("/admin/appeals/:id/decide", jwtHandler, middleware.AdminOnly(), trdinControl.Decide)
	v1.Get("/partner/notices", jwtHandler, trdinControl.Notices)
	v1.Post("/partner/notices/:id/acknowledge", jwtHandler, trdinControl.Acknowledge)
	v1.Post("/partner/notices/:id/appeal", jwtHandler, trdinControl.Appeal)
	v1.Post("/vendor/orders/:id/ask-rider", jwtHandler, trdinControl.AskForRider)
	v1.Get("/admin/shifts", jwtHandler, middleware.AdminOnly(), shifts.Overview)
	v1.Post("/admin/shifts", jwtHandler, middleware.AdminOnly(), shifts.Create)
	v1.Get("/admin/shifts/fleets/:id", jwtHandler, middleware.AdminOnly(), shifts.Fleet)
	v1.Put("/admin/shifts/fleets/:id", jwtHandler, middleware.AdminOnly(), shifts.FleetMode)
	v1.Put("/admin/shifts/:id", jwtHandler, middleware.AdminOnly(), shifts.Update)
	v1.Delete("/admin/shifts/:id", jwtHandler, middleware.AdminOnly(), shifts.Delete)
	v1.Get("/delivery/shift-week", jwtHandler, middleware.DeliveryOnly(), shifts.RiderWeek)
	v1.Post("/delivery/shift-week/:shiftId/book", jwtHandler, middleware.DeliveryOnly(), shifts.Book)
	v1.Post("/delivery/shift-week/:shiftId/cancel", jwtHandler, middleware.DeliveryOnly(), shifts.Cancel)
	v1.Get("/delivery-vendor/shift-week", jwtHandler, shifts.FleetWeek)
	v1.Get("/delivery-vendor/complaints", jwtHandler, deliveryQueue.GetDeliveryVendorComplaints)
	v1.Post("/delivery-vendor/complaints/:id/resolve", jwtHandler, deliveryQueue.PostDeliveryVendorComplaintsResolve)
	v1.Post("/delivery-vendor/complaints/:id/escalate", jwtHandler, deliveryQueue.PostDeliveryVendorComplaintsEscalate)
	v1.Post("/delivery-vendor/complaints/:id/update", jwtHandler, deliveryQueue.PostDeliveryVendorComplaintsUpdate)

	// Rider vehicle + KYC checklist, derived from the delivery_profiles
	// columns captured at onboarding (there is no separate vehicle or
	// document table). The Partner app's delivery profile screen has always
	// called both; neither had a route, so the screen 404'd on every open.
	v1.Get("/delivery/vehicle", jwtHandler, deliveryQueue.GetDeliveryVehicle)
	v1.Get("/delivery/documents", jwtHandler, deliveryQueue.GetDeliveryDocuments)

	// Vendor-facing complaints. Distinct from /my-complaints (the customer
	// reading their own) and /admin/complaints (platform-wide): these are
	// complaints filed against THIS vendor's orders, scoped by the caller's
	// user_id. "summary" is registered before ":id" so Fiber's
	// registration-order matching doesn't capture it as a complaint id.
	v1.Get("/complaints/summary", jwtHandler, vendorSupportController.GetComplaintSummary)
	v1.Get("/complaints", jwtHandler, vendorSupportController.GetComplaints)
	v1.Get("/complaints/:id", jwtHandler, vendorSupportController.GetComplaintByID)
	v1.Patch("/complaints/:id/status", jwtHandler, vendorSupportController.UpdateComplaintStatus)
	// Complaints as partners now answer them: refund from their payout, or ask
	// Trdin (the support desk) to decide.
	v1.Get("/vendor/complaints", jwtHandler, complaintCaseController.PartnerCases)
	v1.Get("/vendor/complaints/:id", jwtHandler, complaintCaseController.PartnerCase)
	v1.Post("/vendor/complaints/:id/refund", jwtHandler, complaintCaseController.PartnerRefund)
	v1.Post("/vendor/complaints/:id/ask-trdin", jwtHandler, complaintCaseController.PartnerAskTrdin)

	// Outlet ratings for the vendor's own outlets.
	v1.Get("/ratings/outlets", jwtHandler, vendorSupportController.GetOutletRatings)
	v1.Get("/ratings/outlets/:outletId", jwtHandler, vendorSupportController.GetOutletRating)
	v1.Get("/ratings/outlets/:outletId/reviews", jwtHandler, vendorSupportController.GetOutletReviews)

	// Stateless-JWT logout: the client discards its token, this confirms the
	// call so the app's logout path doesn't fail on a 404.
	v1.Post("/auth/logout", jwtHandler, deliveryQueue.PostAuthLogout)

	// Health check is also exposed under /api/v1 because both apps build
	// every request off a base URL that already ends in /api/v1 — a probe of
	// the root /health route below is unreachable for them.
	v1.Get("/health", healthCheck)

	// Delivery-partner intelligence dashboard.
	v1.Get("/delivery/kpis", jwtHandler, deliveryAnalyticsController.Kpis)
	v1.Get("/delivery/earnings/weekly", jwtHandler, deliveryAnalyticsController.WeeklyEarnings)
	v1.Get("/delivery/sla-kpis", jwtHandler, deliveryAnalyticsController.SlaKpis)
	v1.Get("/delivery/earnings-insights", jwtHandler, deliveryAnalyticsController.EarningsInsights)
	v1.Get("/delivery/recommendations", jwtHandler, deliveryAnalyticsController.Recommendations)
	v1.Get("/delivery/shifts", jwtHandler, deliveryAnalyticsController.Shifts)
	v1.Get("/delivery/payout-summary", jwtHandler, deliveryAnalyticsController.PayoutSummary)
	v1.Get("/delivery/online", jwtHandler, deliveryAnalyticsController.GetOnline)
	v1.Put("/delivery/online", jwtHandler, deliveryAnalyticsController.SetOnline)
	// Real delivery job queue: ready orders with no partner yet, and an atomic
	// claim. Delivery-partner-only now that GenerateJWT actually embeds
	// user_type (previously RoleMiddleware silently matched nothing).
	v1.Get("/delivery/available", jwtHandler, middleware.DeliveryOnly(), deliveryQueue.GetDeliveryAvailable)
	v1.Post("/delivery/available/:orderId/claim", jwtHandler, middleware.DeliveryOnly(), deliveryQueue.PostDeliveryAvailableClaim)
	v1.Post("/delivery/available/:orderId/skip", jwtHandler, middleware.DeliveryOnly(), deliveryQueue.PostDeliveryAvailableSkip)
	v1.Get("/delivery/limits", jwtHandler, middleware.DeliveryOnly(), deliveryQueue.GetDeliveryLimits)
	v1.Get("/delivery/active-tasks", jwtHandler, middleware.DeliveryOnly(), deliveryQueue.GetDeliveryActiveTasks)
	v1.Post("/delivery/ask-handover", jwtHandler, middleware.DeliveryOnly(), deliveryQueue.PostDeliveryAskHandover)
	v1.Post("/delivery/orders/:orderId/arrived", jwtHandler, middleware.DeliveryOnly(), deliveryQueue.PostDeliveryArrivedStore)
	v1.Get("/delivery/trips", jwtHandler, middleware.DeliveryOnly(), deliveryQueue.GetDeliveryTrips)
	// Live location ping -> feeds the websocket hub so /ws/delivery/track/:orderId
	// actually pushes something (see PostDeliveryLocation doc comment).
	v1.Post("/delivery/location", jwtHandler, middleware.DeliveryOnly(), deliveryQueue.PostDeliveryLocation)
	// Device push-token registration — also not part of the generated
	// ServerInterface, same reason as the delivery routes above.
	v1.Patch("/auth/fcm-token", jwtHandler, deliveryQueue.PatchAuthFCMToken)

	// Payments v2 (docs/PAYMENTS_REDESIGN.md): immediate-capture + COD lifecycle.
	// Webhook is PUBLIC (provider callback, signature-verified, no JWT).
	v1.Post("/payments/webhook/:gateway", paymentV2Controller.Webhook)
	v1.Post("/payments", jwtHandler, paymentV2Controller.CreatePayment)
	v1.Get("/payments", jwtHandler, paymentV2Controller.ListPayments)
	v1.Get("/payments/:id", jwtHandler, paymentV2Controller.GetPayment)
	v1.Post("/payments/:id/refund", jwtHandler, middleware.AdminOnly(), paymentV2Controller.Refund)
	v1.Post("/payments/:id/cod/collect", jwtHandler, paymentV2Controller.CODCollect)
	v1.Post("/payments/:id/cod/reconcile", jwtHandler, middleware.AdminOnly(), paymentV2Controller.CODReconcile)
	v1.Get("/admin/reconciliation/config", jwtHandler, middleware.AdminOnly(), paymentV2Controller.GetReconConfig)
	v1.Put("/admin/reconciliation/config", jwtHandler, middleware.AdminOnly(), paymentV2Controller.UpdateReconConfig)
	v1.Get("/admin/reconciliation/runs", jwtHandler, middleware.AdminOnly(), paymentV2Controller.ListReconRuns)
	v1.Post("/admin/reconciliation/run", jwtHandler, middleware.AdminOnly(), paymentV2Controller.RunReconNow)
	v1.Get("/orders/:orderId/invoices", jwtHandler, paymentV2Controller.GetOrderInvoices)

	// Admin partner management: resume/reinstate, commission rate, real
	// per-partner performance, platform revenue trend, and platform-wide
	// unmet search demand — previously either missing entirely (resume,
	// commission, performance, revenue trend) or 404ing because the client
	// called an admin path with no matching route (search-demand/unmet).
	v1.Post("/admin/partners/:id/resume", jwtHandler, middleware.AdminOnly(), adminPartnerController.PostResume)
	v1.Get("/admin/partners/:id/performance", jwtHandler, middleware.AdminOnly(), adminPartnerController.GetPerformance)
	v1.Get("/admin/partners/:id/commission", jwtHandler, middleware.AdminOnly(), adminPartnerController.GetCommission)
	v1.Put("/admin/partners/:id/commission", jwtHandler, middleware.AdminOnly(), adminPartnerController.PutCommission)
	v1.Get("/admin/reports/timeseries", jwtHandler, middleware.AdminOnly(), adminPartnerController.GetRevenueTimeseries)
	v1.Get("/admin/search-demand/unmet", jwtHandler, middleware.AdminOnly(), analyticsController.AdminUnmetDemand)
	// Onboarding: partners who haven't finished joining, with Trdin's calls
	// and email reminders to them.
	v1.Get("/admin/onboarding", jwtHandler, middleware.AdminOnly(), onboardingController.Board)
	v1.Post("/admin/onboarding/:userId/remind", jwtHandler, middleware.AdminOnly(), onboardingController.Remind)
	v1.Post("/admin/onboarding/:userId/call", jwtHandler, middleware.AdminOnly(), onboardingController.Call)
	v1.Post("/admin/onboarding/:userId/take-off", jwtHandler, middleware.AdminOnly(), onboardingController.TakeOff)
	v1.Post("/admin/onboarding/:userId/put-back", jwtHandler, middleware.AdminOnly(), onboardingController.PutBack)

	// Restaurant registration flow used by the Partner app.
	// Unified vendor onboarding (restaurant/grocery/delivery) — JWT-scoped.
	v1.Post("/uploads", jwtHandler, uploadController.Upload)
	// Product and catalog pictures, public and cached for a year.
	v1.Get("/media/*", mediaController.Get)
	// Trdin Assist chat (customer) and the support queue (agents).
	v1.Get("/support/chat", jwtHandler, supportController.GetChat)
	v1.Get("/support/chat/messages", jwtHandler, supportController.GetChatMessages)
	v1.Post("/support/chat/messages", jwtHandler, supportController.PostChatMessage)
	v1.Post("/support/chat/order", jwtHandler, supportController.PostChatOrder)
	v1.Post("/support/chat/handoff", jwtHandler, supportController.PostHandOff)
	v1.Get("/admin/support/chats", jwtHandler, middleware.AdminOnly(), supportController.AgentQueue)
	v1.Get("/admin/support/chats/:id", jwtHandler, middleware.AdminOnly(), supportController.AgentChat)
	v1.Post("/admin/support/chats/:id/claim", jwtHandler, middleware.AdminOnly(), supportController.AgentClaim)
	v1.Post("/admin/support/chats/:id/messages", jwtHandler, middleware.AdminOnly(), supportController.AgentReply)
	v1.Post("/admin/support/chats/:id/resolve", jwtHandler, middleware.AdminOnly(), supportController.AgentResolve)

	// The support desk: agents, supervisors and admin share these. Staff checks
	// the account is on the team (and still active); Lead is supervisors and
	// admin.
	desk := controllers.NewSupportDeskController(repository.NewSupportDeskRepository(db.DB))
	v1.Get("/desk/me", jwtHandler, desk.Staff, desk.Me)
	v1.Put("/desk/me/status", jwtHandler, desk.Staff, desk.SetStatus)
	v1.Get("/desk/cases", jwtHandler, desk.Staff, desk.Cases)
	v1.Get("/desk/cases/:id", jwtHandler, desk.Staff, desk.Case)
	v1.Post("/desk/cases/:id/take", jwtHandler, desk.Staff, desk.Take)
	v1.Post("/desk/cases/:id/decide", jwtHandler, desk.Staff, desk.Decide)
	v1.Post("/desk/cases/:id/send-to-admin", jwtHandler, desk.Staff, desk.SendToAdmin)
	v1.Post("/desk/cases/:id/reassign", jwtHandler, desk.Staff, desk.Lead, desk.Reassign)
	v1.Get("/desk/overview", jwtHandler, desk.Staff, desk.Lead, desk.Overview)
	v1.Get("/desk/team", jwtHandler, desk.Staff, desk.Lead, desk.Team)
	v1.Get("/desk/chats", jwtHandler, desk.Staff, supportController.AgentQueue)
	v1.Get("/desk/chats/:id", jwtHandler, desk.Staff, supportController.AgentChat)
	v1.Post("/desk/chats/:id/claim", jwtHandler, desk.Staff, supportController.AgentClaim)
	v1.Post("/desk/chats/:id/messages", jwtHandler, desk.Staff, supportController.AgentReply)
	v1.Post("/desk/chats/:id/resolve", jwtHandler, desk.Staff, supportController.AgentResolve)
	v1.Post("/desk/chats/:id/send-to-admin", jwtHandler, desk.Staff, desk.ChatToAdmin)
	// A customer cancels before the store accepts, or then asks Trdin to;
	// support cancels within their refund limit.
	orderCancel := controllers.NewOrderCancelController(orderControlRepo, repository.NewSupportRepository(db.DB), storefrontRepo)
	v1.Post("/orders/:id/cancel", jwtHandler, orderCancel.Cancel)
	v1.Post("/orders/:id/ask-cancel", jwtHandler, orderCancel.AskCancel)
	v1.Get("/desk/orders/:id", jwtHandler, desk.Staff, trdinControl.Order)
	v1.Post("/desk/orders/:id/cancel", jwtHandler, desk.Staff, orderCancel.DeskCancel)
	// A store runs out of an item: the customer goes on without it or
	// cancels free; no answer in 5 minutes goes on without it.
	v1.Post("/orders/:order_id/out-of-stock", jwtHandler, orderCancel.OutOfStock)
	v1.Post("/orders/:id/out-of-stock/answer", jwtHandler, orderCancel.AnswerOutOfStock)
	// Refunds: support decides requests within their limit; the customer
	// takes Trdin credit or a bank transfer, which admin sends.
	refundDesk := controllers.NewRefundDeskController(repository.NewRefundDesk(db.DB))
	v1.Get("/my-refunds", jwtHandler, refundDesk.Mine)
	v1.Get("/my-credit", jwtHandler, refundDesk.Credit)
	v1.Post("/refunds/:id/method", jwtHandler, refundDesk.Choose)
	v1.Get("/desk/refunds", jwtHandler, desk.Staff, refundDesk.Queue)
	v1.Post("/desk/refunds/:id/decide", jwtHandler, desk.Staff, refundDesk.Decide)
	v1.Post("/admin/refunds/:id/sent", jwtHandler, middleware.AdminOnly(), refundDesk.MarkSent)
	// Weekly payouts, made every Monday for the week before.
	payouts := controllers.NewPayoutController(payoutRepo)
	v1.Get("/admin/payouts", jwtHandler, middleware.AdminOnly(), payouts.AdminWeek)
	v1.Post("/admin/payouts/make", jwtHandler, middleware.AdminOnly(), payouts.MakeWeek)
	v1.Get("/admin/payouts/:id", jwtHandler, middleware.AdminOnly(), payouts.One)
	v1.Post("/admin/payouts/:id/paid", jwtHandler, middleware.AdminOnly(), payouts.MarkPaid)
	v1.Get("/admin/fleets/:id/pay", jwtHandler, middleware.AdminOnly(), payouts.FleetPay)
	v1.Put("/admin/fleets/:id/trip-rate", jwtHandler, middleware.AdminOnly(), payouts.SetTripRate)
	v1.Put("/admin/fleets/:id/shift-rule", jwtHandler, middleware.AdminOnly(), payouts.SetRequireShift)
	v1.Get("/admin/fleets/:id/cash-held", jwtHandler, middleware.AdminOnly(), payouts.CashHeld)
	v1.Post("/admin/riders/:id/cash-handed-in", jwtHandler, middleware.AdminOnly(), payouts.CashHandedIn)
	v1.Get("/partner/payouts", jwtHandler, payouts.Mine)
	v1.Get("/partner/payouts/:id", jwtHandler, payouts.One)
	v1.Get("/delivery-vendor/rider-payout", jwtHandler, payouts.MyFleetPay)
	v1.Get("/delivery-vendor/cash-held", jwtHandler, payouts.MyCashHeld)
	v1.Put("/delivery-vendor/rider-payout", jwtHandler, payouts.SetRiderPayout)
	v1.Get("/delivery/rider-payout", jwtHandler, middleware.DeliveryOnly(), payouts.MyRiderPay)
	v1.Post("/admin/support/team", jwtHandler, middleware.AdminOnly(), desk.AddStaff)
	v1.Patch("/admin/support/team/:id", jwtHandler, middleware.AdminOnly(), desk.UpdateStaff)
	v1.Put("/admin/support/settings", jwtHandler, middleware.AdminOnly(), desk.SaveSettings)
	adminHome := controllers.NewAdminHomeController(repository.NewAdminHomeRepository(db.DB))
	v1.Get("/admin/today", jwtHandler, middleware.AdminOnly(), adminHome.Today)
	adminReports := controllers.NewAdminReportsController(repository.NewAdminReportsRepository(db.DB))
	v1.Get("/admin/reports", jwtHandler, middleware.AdminOnly(), adminReports.Report)
	v1.Get("/admin/partners/:id/summary", jwtHandler, middleware.AdminOnly(), adminHome.Partner)
	v1.Post("/vendor/register", jwtHandler, registrationController.RegisterVendor)
	v1.Post("/auth/signup/start", signupCodes.Start)
	v1.Post("/auth/signup/resend", signupCodes.Resend)
	v1.Post("/auth/signup/confirm", signupCodes.Confirm)
	// Partners join in steps saved after each one (canvas p15), with their
	// country's documents and formats (pkg/market).
	joinController := controllers.NewJoinController(repository.NewJoinRepository(db.DB, joinFiles), configRepo, fileLinks)
	v1.Get("/join/spec", jwtHandler, joinController.Spec)
	v1.Get("/join/spec/:role", joinController.PublicSpec)
	v1.Get("/join/draft", jwtHandler, joinController.Draft)
	v1.Put("/join/draft/:step", jwtHandler, joinController.Save)
	v1.Post("/join/submit", jwtHandler, joinController.Submit)
	v1.Get("/admin/approvals/:id/application", jwtHandler, middleware.AdminOnly(), joinController.Application)
	v1.Post("/admin/approvals/:id/ask-fix", jwtHandler, middleware.AdminOnly(), joinController.AskFix)
	v1.Get("/vendor/registration", jwtHandler, registrationController.GetVendorRegistration)
	// All of these previously had no auth at all — any caller could read or
	// overwrite any restaurant's registration/payment data by guessing
	// restaurant_id. The vendor app is already logged in by this step in
	// onboarding (DioClient attaches the JWT to every request), so requiring
	// it here costs nothing legitimate; the controllers now also verify the
	// caller owns the restaurant_id they're touching.
	v1.Post("/restaurant/register", jwtHandler, registrationController.RegisterRestaurant)
	v1.Put("/restaurant/:restaurant_id/payment", jwtHandler, registrationController.UpdatePaymentInfo)
	v1.Put("/restaurant/:restaurant_id/complete", jwtHandler, registrationController.CompleteRegistration)
	v1.Get("/restaurant/:restaurant_id/outlets", jwtHandler, registrationController.GetVendorOutlets)
	v1.Get("/vendor/outlets", jwtHandler, registrationController.MyOutlets)
	v1.Patch("/vendor/outlets/:id", jwtHandler, registrationController.UpdateMyOutlet)
	v1.Post("/vendor/outlets", jwtHandler, registrationController.CreateMyOutlet)
	v1.Get("/vendor/business", jwtHandler, registrationController.MyBusiness)
	v1.Patch("/vendor/business", jwtHandler, registrationController.UpdateMyBusiness)
	// Must be registered before /restaurant/:restaurant_id below — Fiber
	// matches routes in registration order, so "mine" would otherwise be
	// captured as a :restaurant_id path param instead of hitting this route.
	v1.Get("/restaurant/mine", jwtHandler, registrationController.GetMyRestaurant)
	v1.Get("/restaurant/:restaurant_id", jwtHandler, registrationController.GetRestaurantData)

	// Register OpenAPI-generated routes with JWT middleware
	api.RegisterHandlersWithOptions(v1, apiServer, api.FiberServerOptions{
		Middlewares: []api.MiddlewareFunc{
			api.MiddlewareFunc(v1Auth),
		},
	})

	// ─── WebSocket Route ────────────────────────────────────────────────
	app.Use("/ws", func(c *fiber.Ctx) error {
		if websocket.IsWebSocketUpgrade(c) {
			return c.Next()
		}
		return fiber.ErrUpgradeRequired
	})
	// Live tracking shows where the rider is, so only the order's customer,
	// the store selling it, its rider and admin may watch. It used to take
	// anyone, signed in or not. A browser or app that can't set headers on
	// a websocket sends the token as ?token=.
	trackGuard := func(c *fiber.Ctx) error {
		if c.Get("Authorization") == "" && c.Query("token") != "" {
			c.Request().Header.Set("Authorization", "Bearer "+c.Query("token"))
		}
		if !middleware.AuthenticateRequest(c) {
			return nil // 401 already written
		}
		orderID := c.Params("orderId")
		uid, _ := c.Locals("user_id").(string)
		userType, _ := c.Locals("user_type").(string)
		order, err := paymentV2Repo.OrderForPayment(c.Context(), orderID)
		if errors.Is(err, repository.ErrOrderNotFound) {
			return response.NotFound(c, "order not found")
		}
		if err != nil {
			log.Error().Err(err).Str("order", orderID).Msg("track: read order")
			return response.InternalError(c, "could not read the order")
		}
		if order.CanSee(uid, userType) {
			return c.Next()
		}
		if _, seller, _, err := storefrontRepo.OrderActor(c.Context(), orderID, uid); err == nil && seller {
			return c.Next()
		}
		return response.Forbidden(c, "this isn't your order")
	}
	app.Get("/ws/delivery/track/:orderId", trackGuard, websocket.New(ws.TrackDeliveryHandler(hub)))

	// ─── Graceful Shutdown ──────────────────────────────────────────────
	go func() {
		quit := make(chan os.Signal, 1)
		signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
		<-quit
		log.Info().Msg("Shutting down: draining in-flight requests")
		// Drain the server first (finish in-flight requests) before closing DB.
		if err := app.ShutdownWithTimeout(15 * time.Second); err != nil {
			log.Error().Err(err).Msg("Server shutdown error")
		}
		db.CloseDatabase()
		log.Info().Msg("Shutdown complete")
	}()

	// ─── Start Server ───────────────────────────────────────────────────
	log.Info().Str("port", cfg.AppPort).Msg("Starting Dailzo backend")
	if err := app.Listen(":" + cfg.AppPort); err != nil {
		log.Fatal().Err(err).Msg("Failed to start server")
	}
}

// invalidOrigins returns the comma-separated entries of CORS_ORIGINS that
// Fiber would reject.
//
// Fiber validates origins itself and panics when one is malformed —
// "panic: [CORS] Invalid origin format in configuration: none" with a stack
// trace, which says nothing about where the value came from or what a valid
// one looks like. A misconfigured deployment deserves a sentence, not a
// goroutine dump.
func invalidOrigins(list string) []string {
	var bad []string
	for _, raw := range strings.Split(list, ",") {
		origin := strings.TrimSpace(raw)
		if origin == "" {
			continue
		}
		u, err := url.Parse(origin)
		// An origin is scheme + host only: no path, no trailing slash, no
		// query. "example.com" and "https://example.com/" are both rejected
		// by Fiber, so reject them here with an explanation.
		if err != nil || u.Scheme == "" || u.Host == "" || u.Path != "" || u.RawQuery != "" {
			bad = append(bad, origin)
		}
	}
	return bad
}

// healthCheck serves both the root /health probe and its /api/v1 alias.
func healthCheck(c *fiber.Ctx) error {
	return c.JSON(fiber.Map{
		"status":  "ok",
		"service": "dailzo-backend",
	})
}
