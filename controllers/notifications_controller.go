package controllers

import (
	"log"
	"strconv"

	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// NotificationsController serves the signed-in account's Notifications list.
type NotificationsController struct {
	repo *repository.NotificationRepository
}

func NewNotificationsController(repo *repository.NotificationRepository) *NotificationsController {
	return &NotificationsController{repo: repo}
}

// GET /notifications?limit=50 — newest first, with the unread count.
func (c *NotificationsController) List(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	limit := repository.MaxNotifications
	if v := ctx.Query("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return response.BadRequest(ctx, "limit must be a positive number")
		}
		limit = n
	}
	list, err := c.repo.List(ctx.Context(), uid, limit)
	if err != nil {
		log.Printf("notifications for %s: %v", uid, err)
		return response.InternalError(ctx, "could not load notifications")
	}
	return response.Success(ctx, list)
}

// POST /notifications/read {"ids": [...]} — marks those read; no ids marks
// every one read.
func (c *NotificationsController) MarkRead(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	var in struct {
		IDs []string `json:"ids"`
	}
	if len(ctx.Body()) > 0 {
		if err := ctx.BodyParser(&in); err != nil {
			return response.BadRequest(ctx, "invalid input")
		}
	}
	n, err := c.repo.MarkRead(ctx.Context(), uid, in.IDs)
	if err != nil {
		log.Printf("mark notifications read for %s: %v", uid, err)
		return response.InternalError(ctx, "could not mark notifications read")
	}
	return response.Success(ctx, fiber.Map{"marked": n})
}
