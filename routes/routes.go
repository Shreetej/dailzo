package routes

import (
	"dailzo/controllers"
	"dailzo/middleware"

	"github.com/gofiber/fiber/v2"
)

// SetupRoutes registers the few /api routes the customer app still calls.
// Each acts only on the signed-in user's own data: addresses and favourites
// are read and written for the token's user, and a rating is accepted only
// for an order that user received. The old open CRUD routes (users, orders,
// payments, refunds, products, restaurants, offers, ...) were removed: any
// signed-in user, and for offers anyone, could change or delete other
// people's records through them.
func SetupRoutes(
	app *fiber.App,
	userController *controllers.UserController,
	addressController *controllers.AddressController,
	ratingController *controllers.RatingController,
) {
	api := app.Group("/api")
	auth := middleware.JWTMiddleware()

	// favourite_foods holds both dish-level and grocery-product ids — the
	// column is just a generic "favourite items" list, so addFevFood/
	// removeFevFood double as the grocery-product favorite endpoints too.
	api.Put("/addFevResto", auth, userController.UpdateFavoriteRestaurant)
	api.Put("/removeFevResto", auth, userController.RemoveFavoriteRestaurant)
	api.Put("/addFevFood", auth, userController.UpdateFavoriteFoods)
	api.Put("/removeFevFood", auth, userController.RemoveFavoriteFood)

	api.Post("/address", auth, addressController.CreateAddress)
	api.Get("/address", auth, addressController.GetAddresses)
	api.Get("/address/:id", auth, addressController.GetAddressById)
	api.Put("/address/:id", auth, addressController.UpdateAddress)
	api.Delete("/address/:id", auth, addressController.DeleteAddress)

	api.Post("/rating", auth, ratingController.CreateRating)
}
