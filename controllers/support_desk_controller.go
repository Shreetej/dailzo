package controllers

import (
	"errors"
	"log"

	"dailzo/pkg/response"
	"dailzo/repository"
	"dailzo/utils"

	"github.com/gofiber/fiber/v2"
)

// SupportDeskController serves the support desk (agents), the supervisor
// desk, and admin's running of the team.
type SupportDeskController struct {
	repo *repository.SupportDeskRepository
}

func NewSupportDeskController(repo *repository.SupportDeskRepository) *SupportDeskController {
	return &SupportDeskController{repo: repo}
}

// Staff lets through admins and active agents and supervisors, and notes
// their desk role and refund limit for the handlers.
func (c *SupportDeskController) Staff(ctx *fiber.Ctx) error {
	uid, _ := ctx.Locals("user_id").(string)
	if uid == "" {
		return response.Unauthorized(ctx, "authentication required")
	}
	role, limit, err := c.repo.Role(ctx.Context(), uid)
	if errors.Is(err, repository.ErrNotStaff) {
		return response.Forbidden(ctx, "Trdin team only")
	}
	if err != nil {
		return response.InternalError(ctx, "could not check your account")
	}
	ctx.Locals("desk_role", role)
	ctx.Locals("desk_limit", limit)
	return ctx.Next()
}

// Lead lets through supervisors and admins (after Staff).
func (c *SupportDeskController) Lead(ctx *fiber.Ctx) error {
	if role, _ := ctx.Locals("desk_role").(string); role == repository.DeskSupervisor || role == repository.DeskAdmin {
		return ctx.Next()
	}
	return response.Forbidden(ctx, "supervisors only")
}

func deskErr(ctx *fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, repository.ErrCaseNotFound):
		return response.NotFound(ctx, "complaint not found")
	case errors.Is(err, repository.ErrNotStaff):
		return response.NotFound(ctx, "not on the team")
	case errors.Is(err, repository.ErrEmailTaken):
		return response.Conflict(ctx, err.Error())
	case errors.Is(err, repository.ErrCaseClosed), errors.Is(err, repository.ErrBadRefund), errors.Is(err, repository.ErrOverLimit),
		errors.Is(err, repository.ErrNotYours), errors.Is(err, repository.ErrInvalidStaff), errors.Is(err, repository.ErrConversationTaken):
		return response.BadRequest(ctx, err.Error())
	}
	log.Printf("support desk: %v", err)
	return response.InternalError(ctx, "something went wrong")
}

func uidOf(ctx *fiber.Ctx) string { s, _ := ctx.Locals("user_id").(string); return s }

// Me handles GET /desk/me: who you are on the desk, your limit and numbers.
func (c *SupportDeskController) Me(ctx *fiber.Ctx) error {
	role, _ := ctx.Locals("desk_role").(string)
	limit, _ := ctx.Locals("desk_limit").(float64)
	out := fiber.Map{"role": role, "refund_limit": limit}
	if role != repository.DeskAdmin {
		me, err := c.repo.Me(ctx.Context(), uidOf(ctx))
		if err != nil {
			return deskErr(ctx, err)
		}
		out["me"] = me
	}
	return response.Success(ctx, out)
}

// SetStatus handles PUT /desk/me/status {status}.
func (c *SupportDeskController) SetStatus(ctx *fiber.Ctx) error {
	var body struct {
		Status string `json:"status"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if err := c.repo.SetStatus(ctx.Context(), uidOf(ctx), body.Status); err != nil {
		return deskErr(ctx, err)
	}
	return response.SuccessWithMessage(ctx, "status set", nil)
}

// Overview handles GET /desk/overview (supervisors, admin).
func (c *SupportDeskController) Overview(ctx *fiber.Ctx) error {
	o, err := c.repo.Overview(ctx.Context())
	if err != nil {
		return deskErr(ctx, err)
	}
	return response.Success(ctx, o)
}

// Cases handles GET /desk/cases?list=waiting|mine|open|overdue|with_partner|sent_to_admin|closed.
func (c *SupportDeskController) Cases(ctx *fiber.Ctx) error {
	list, err := c.repo.Cases(ctx.Context(), ctx.Query("list", repository.DeskWaiting), uidOf(ctx))
	if err != nil {
		return deskErr(ctx, err)
	}
	return response.Success(ctx, list)
}

// Case handles GET /desk/cases/:id.
func (c *SupportDeskController) Case(ctx *fiber.Ctx) error {
	cc, err := c.repo.Case(ctx.Context(), ctx.Params("id"))
	if err != nil {
		return deskErr(ctx, err)
	}
	return response.Success(ctx, cc)
}

// Take handles POST /desk/cases/:id/take.
func (c *SupportDeskController) Take(ctx *fiber.Ctx) error {
	if err := c.repo.Take(ctx.Context(), uidOf(ctx), ctx.Params("id")); err != nil {
		return deskErr(ctx, err)
	}
	return response.SuccessWithMessage(ctx, "taken", nil)
}

// Decide handles POST /desk/cases/:id/decide {culprit, refund, note}.
func (c *SupportDeskController) Decide(ctx *fiber.Ctx) error {
	var d repository.Decision
	if err := ctx.BodyParser(&d); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if err := c.repo.Decide(ctx.Context(), uidOf(ctx), ctx.Params("id"), d); err != nil {
		return deskErr(ctx, err)
	}
	return response.SuccessWithMessage(ctx, "decided", nil)
}

// SendToAdmin handles POST /desk/cases/:id/send-to-admin {culprit, refund, note}.
func (c *SupportDeskController) SendToAdmin(ctx *fiber.Ctx) error {
	var d repository.Decision
	if err := ctx.BodyParser(&d); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if err := c.repo.SendToAdmin(ctx.Context(), uidOf(ctx), ctx.Params("id"), d); err != nil {
		return deskErr(ctx, err)
	}
	return response.SuccessWithMessage(ctx, "sent to admin", nil)
}

// Reassign handles POST /desk/cases/:id/reassign {agent_id} (supervisors, admin).
func (c *SupportDeskController) Reassign(ctx *fiber.Ctx) error {
	var body struct {
		AgentID string `json:"agent_id"`
	}
	if err := ctx.BodyParser(&body); err != nil || body.AgentID == "" {
		return response.BadRequest(ctx, "agent_id is required")
	}
	if err := c.repo.Reassign(ctx.Context(), ctx.Params("id"), body.AgentID); err != nil {
		return deskErr(ctx, err)
	}
	return response.SuccessWithMessage(ctx, "reassigned", nil)
}

// ChatToAdmin handles POST /desk/chats/:id/send-to-admin {note}.
func (c *SupportDeskController) ChatToAdmin(ctx *fiber.Ctx) error {
	var body struct {
		Note string `json:"note"`
	}
	_ = ctx.BodyParser(&body)
	if err := c.repo.ChatToAdmin(ctx.Context(), uidOf(ctx), ctx.Params("id"), body.Note); err != nil {
		return deskErr(ctx, err)
	}
	return response.SuccessWithMessage(ctx, "sent to admin", nil)
}

// Team handles GET /desk/team (supervisors, admin): the team and settings.
func (c *SupportDeskController) Team(ctx *fiber.Ctx) error {
	team, err := c.repo.Team(ctx.Context())
	if err != nil {
		return deskErr(ctx, err)
	}
	st, err := c.repo.Settings(ctx.Context())
	if err != nil {
		return deskErr(ctx, err)
	}
	return response.Success(ctx, fiber.Map{"team": team, "settings": st})
}

// AddStaff handles POST /admin/support/team. The new person is emailed to set
// a password with "Forgot password"; if the email can't go, the account still
// exists and the reply says so.
func (c *SupportDeskController) AddStaff(ctx *fiber.Ctx) error {
	var in repository.StaffInput
	if err := ctx.BodyParser(&in); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	id, err := c.repo.AddStaff(ctx.Context(), uidOf(ctx), in)
	if err != nil {
		return deskErr(ctx, err)
	}
	sent := true
	if err := utils.SendStaffInviteEmail(in.Email, in.Name); err != nil {
		log.Printf("support desk: invite email for %s: %v", id, err)
		sent = false
	}
	return response.Created(ctx, fiber.Map{"user_id": id, "email_sent": sent})
}

// UpdateStaff handles PATCH /admin/support/team/:id {refund_limit, handles, is_active}.
func (c *SupportDeskController) UpdateStaff(ctx *fiber.Ctx) error {
	var body struct {
		RefundLimit *float64 `json:"refund_limit"`
		Handles     []string `json:"handles"`
		IsActive    *bool    `json:"is_active"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if err := c.repo.UpdateStaff(ctx.Context(), ctx.Params("id"), body.RefundLimit, body.Handles, body.IsActive); err != nil {
		return deskErr(ctx, err)
	}
	return response.SuccessWithMessage(ctx, "updated", nil)
}

// SaveSettings handles PUT /admin/support/settings.
func (c *SupportDeskController) SaveSettings(ctx *fiber.Ctx) error {
	var s repository.DeskSettings
	if err := ctx.BodyParser(&s); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	if err := c.repo.SaveSettings(ctx.Context(), uidOf(ctx), s); err != nil {
		return deskErr(ctx, err)
	}
	return response.SuccessWithMessage(ctx, "saved", nil)
}
