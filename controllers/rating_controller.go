package controllers

import (
	"errors"
	"log"

	"dailzo/models"
	"dailzo/repository"
	"fmt"

	"github.com/gofiber/fiber/v2"
)

type RatingController struct {
	repo *repository.RatingRepository
}

func NewRatingController(repo *repository.RatingRepository) *RatingController {
	return &RatingController{repo: repo}
}

// CreateRating saves the signed-in customer's rating of an order they
// received: the food ("restaurant") or the delivery ("delivery"). The order
// comes as order_id; older app builds sent it as entity_id for a delivery.
func (c *RatingController) CreateRating(ctx *fiber.Ctx) error {
	var req struct {
		Rating     int    `json:"rating"`
		Comment    string `json:"comment"`
		EntityType string `json:"entity_type"`
		EntityID   string `json:"entity_id"`
		OrderID    string `json:"order_id"`
	}
	if err := ctx.BodyParser(&req); err != nil {
		return ctx.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid input"})
	}
	userID, _ := ctx.Locals("user_id").(string)
	if userType, _ := ctx.Locals("user_type").(string); userType != "customer" {
		return ctx.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": "only customers rate orders"})
	}
	orderID := req.OrderID
	if orderID == "" && req.EntityType == "delivery" {
		orderID = req.EntityID
	}
	id, err := c.repo.RateOrder(ctx.Context(), userID, orderID, req.EntityType, req.Rating, req.Comment)
	switch {
	case errors.Is(err, repository.ErrRatingNotYours):
		return ctx.Status(fiber.StatusForbidden).JSON(fiber.Map{"error": err.Error()})
	case errors.Is(err, repository.ErrRatingBadInput), errors.Is(err, repository.ErrRatingNotDelivered),
		errors.Is(err, repository.ErrRatingNoRider), errors.Is(err, repository.ErrRatingNoStore):
		return ctx.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": err.Error()})
	case err != nil:
		log.Printf("rate order %s: %v", orderID, err)
		return ctx.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "could not save the rating"})
	}
	return ctx.Status(fiber.StatusCreated).JSON(fiber.Map{"id": id})
}

func (c *RatingController) GetRating(ctx *fiber.Ctx) error {
	ratingID := ctx.Params("id")
	rating, err := c.repo.GetRatingByID(ctx.Context(), ratingID)
	if err != nil {
		return ctx.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "Rating not found"})
	}
	return ctx.JSON(rating)
}

func (c *RatingController) GetTopRatedEntities(ctx *fiber.Ctx) error {
	entityType := ctx.Params("toprated")
	fmt.Printf("Entity type: %s\n", entityType)
	ratings, err := c.repo.GetTopRatedEntities(ctx.Context(), entityType)
	if err != nil {
		return ctx.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "No ratings found"})
	}
	return ctx.JSON(ratings)
}
func (c *RatingController) GetRatings(ctx *fiber.Ctx) error {
	ratings, err := c.repo.GetRatings(ctx.Context())
	if err != nil {
		return ctx.Status(fiber.StatusNotFound).JSON(fiber.Map{"error": "No ratings found"})
	}
	return ctx.JSON(ratings)
}

func (c *RatingController) UpdateRating(ctx *fiber.Ctx) error {
	var rating models.Rating
	if err := ctx.BodyParser(&rating); err != nil {
		return ctx.Status(fiber.StatusBadRequest).JSON(fiber.Map{"error": "invalid input"})
	}

	if err := c.repo.UpdateRating(ctx.Context(), rating); err != nil {
		return ctx.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to update rating"})
	}

	return ctx.Status(fiber.StatusOK).JSON(fiber.Map{"message": "Rating updated successfully"})
}

func (c *RatingController) DeleteRating(ctx *fiber.Ctx) error {
	ratingID := ctx.Params("id")
	if err := c.repo.DeleteRating(ctx.Context(), ratingID); err != nil {
		return ctx.Status(fiber.StatusInternalServerError).JSON(fiber.Map{"error": "failed to delete rating"})
	}

	return ctx.Status(fiber.StatusOK).JSON(fiber.Map{"message": "Rating deleted successfully"})
}
