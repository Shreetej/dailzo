package middleware

import (
	"dailzo/pkg/response"
	"dailzo/utils"

	"github.com/gofiber/fiber/v2"
)

// AuthenticateRequest validates the Authorization header and, on success,
// attaches user_id/user_type to c.Locals and returns true. On failure it
// writes the 401 and returns false; the caller must then stop without
// calling c.Next(). Unlike JWTMiddleware it does not call c.Next() itself, so
// a caller (main.go's v1Auth) can run more checks (like an admin-only path
// check) between authentication and the route handler.
//
// It used to return the error from writing the 401 — nil — so callers that
// checked `err != nil` carried on into the handler: every protected route
// ran for callers with no token, answering 401 but with the real data.
func AuthenticateRequest(c *fiber.Ctx) bool {
	tokenStr := c.Get("Authorization")
	if tokenStr == "" {
		_ = response.Unauthorized(c, "Authorization header is missing")
		return false
	}

	// Remove "Bearer " prefix if present
	if len(tokenStr) > 7 && tokenStr[:7] == "Bearer " {
		tokenStr = tokenStr[7:]
	}

	// Parse and validate the JWT token
	claims, err := utils.ParseJWT(tokenStr)
	if err != nil {
		_ = response.Unauthorized(c, "Invalid or expired token")
		return false
	}

	// Attach user ID to the context. This is the ONLY place the
	// authenticated user id is stored — per-request, via fiber's Locals
	// (backed by fasthttp's per-request UserValue store), not a
	// package-level variable. A prior version also mirrored this into a
	// process-wide global (globals.CurrentLoggedInUser) that every
	// concurrent request wrote to; under load, one request's audit-trail
	// writes (created_by/last_modified_by) could pick up a different
	// concurrent request's user id. Removed — repositories now read the
	// user id via repository.LoggedInUserID(ctx.Context()), which safely
	// resolves to this same per-request value (fasthttp.RequestCtx.Value
	// delegates to UserValue).
	if sub, ok := claims["sub"].(string); ok {
		c.Locals("user_id", sub)
	}

	// Attach user_type to the context for role-based access control
	if userType, ok := claims["user_type"].(string); ok {
		c.Locals("user_type", userType)
	}

	return true
}

func JWTMiddleware() fiber.Handler {
	return func(c *fiber.Ctx) error {
		if !AuthenticateRequest(c) {
			return nil
		}
		return c.Next()
	}
}

// OptionalJWTMiddleware extracts user info if token is present but doesn't require it
func OptionalJWTMiddleware() fiber.Handler {
	return func(c *fiber.Ctx) error {
		tokenStr := c.Get("Authorization")
		if tokenStr == "" {
			return c.Next()
		}

		// Remove "Bearer " prefix if present
		if len(tokenStr) > 7 && tokenStr[:7] == "Bearer " {
			tokenStr = tokenStr[7:]
		}

		// Parse and validate the JWT token
		claims, err := utils.ParseJWT(tokenStr)
		if err != nil {
			// Token is invalid but it's optional, so continue
			return c.Next()
		}

		// Attach user ID to the context. This is the ONLY place the
		// authenticated user id is stored — per-request, via fiber's Locals
		// (backed by fasthttp's per-request UserValue store), not a
		// package-level variable. A prior version also mirrored this into a
		// process-wide global (globals.CurrentLoggedInUser) that every
		// concurrent request wrote to; under load, one request's audit-trail
		// writes (created_by/last_modified_by) could pick up a different
		// concurrent request's user id. Removed — repositories now read the
		// user id via repository.LoggedInUserID(ctx.Context()), which safely
		// resolves to this same per-request value (fasthttp.RequestCtx.Value
		// delegates to UserValue).
		if sub, ok := claims["sub"].(string); ok {
			c.Locals("user_id", sub)
		}

		// Attach user_type to the context
		if userType, ok := claims["user_type"].(string); ok {
			c.Locals("user_type", userType)
		}

		return c.Next()
	}
}
