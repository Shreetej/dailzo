package controllers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"dailzo/pkg/market"
	"dailzo/pkg/response"
	"dailzo/repository"
	"dailzo/utils"

	"github.com/gofiber/fiber/v2"
)

// FileLinks makes short-lived links to private files (the object store).
type FileLinks interface {
	PresignedURL(ctx context.Context, key string, expiry time.Duration) (string, error)
}

// JoinController serves the partner joining steps (canvas p15) and Trdin's
// review of what was sent.
type JoinController struct {
	repo   *repository.JoinRepository
	config *repository.ConfigRepository
	links  FileLinks // nil when object storage isn't set up
	// tellFix emails the partner about a change Trdin asked for; swappable
	// in tests. It runs after answering, so a slow mail server doesn't hold
	// up the reviewer.
	tellFix func(f *repository.FixAsked)
}

func NewJoinController(repo *repository.JoinRepository, config *repository.ConfigRepository, links FileLinks) *JoinController {
	return &JoinController{repo: repo, config: config, links: links, tellFix: func(f *repository.FixAsked) {
		if f.Email == "" {
			return
		}
		go func() {
			t := repository.JoinStepTitle(f.Role, f.Step)
			if err := utils.SendJoinFixEmail(f.Email, t.En, t.Ar, f.Note); err != nil {
				log.Printf("ask fix email: %v", err)
			}
		}()
	}}
}

func (c *JoinController) partner(ctx *fiber.Ctx) (userID, role string, ok bool, resp error) {
	userID = userIDOf(ctx)
	if userID == "" {
		return "", "", false, response.Unauthorized(ctx, "")
	}
	role, _ = ctx.Locals("user_type").(string)
	if !market.Roles[role] {
		return "", "", false, response.Forbidden(ctx, "This account doesn't join as a partner")
	}
	return userID, role, true, nil
}

func userIDOf(ctx *fiber.Ctx) string { return userID(ctx) }

// joinOut is a step's result with the refused answers in the caller's language.
type joinOut struct {
	Draft    *repository.JoinDraft `json:"draft"`
	Problems map[string]string     `json:"problems"`
	Missing  []string              `json:"missing"`
}

func localize(res *repository.JoinResult, lang string) joinOut {
	out := joinOut{Draft: res.Draft, Problems: map[string]string{}, Missing: res.Missing}
	for k, p := range res.Problems {
		out.Problems[k] = p.In(lang)
	}
	if out.Missing == nil {
		out.Missing = []string{}
	}
	return out
}

func (c *JoinController) failed(ctx *fiber.Ctx, err error, what string) error {
	switch {
	case errors.Is(err, repository.ErrJoinRole):
		return response.Forbidden(ctx, err.Error())
	case errors.Is(err, repository.ErrJoinStep):
		return response.BadRequest(ctx, err.Error())
	case errors.Is(err, repository.ErrJoinLocked):
		return response.Error(ctx, fiber.StatusConflict, "ALREADY_SENT", err.Error())
	}
	log.Printf("%s: %v", what, err)
	return response.InternalError(ctx, "Something went wrong. Try again.")
}

// GET /join/spec — the caller's country's steps: formats, documents and
// choices, in their language.
func (c *JoinController) Spec(ctx *fiber.Ctx) error {
	_, role, ok, resp := c.partner(ctx)
	if !ok {
		return resp
	}
	return c.spec(ctx, role)
}

// GET /join/spec/:role — the same before signing in, so the create-account
// screen can show the country's mobile format. It holds only the country's
// rules and choices, nothing about anyone.
func (c *JoinController) PublicSpec(ctx *fiber.Ctx) error {
	role := ctx.Params("role")
	if !market.Roles[role] {
		return response.NotFound(ctx, "no such kind of partner")
	}
	return c.spec(ctx, role)
}

func (c *JoinController) spec(ctx *fiber.Ctx, role string) error {
	spec, err := c.specFor(ctx, market.Live(), role)
	if err != nil {
		return c.failed(ctx, err, "join spec")
	}
	return response.Success(ctx, fiber.Map{"spec": spec, "steps": repository.JoinSteps[role]})
}

// specFor is what country asks of role, in the caller's language, with the
// lists Trdin's admin keeps (kinds of food, store types, vehicles, ...).
func (c *JoinController) specFor(ctx *fiber.Ctx, country *market.Country, role string) (market.Spec, error) {
	l := lang(ctx)
	spec := country.Spec(role, l)
	for _, kind := range market.OptionKinds[role] {
		items, err := c.config.ListOptions(ctx.Context(), kind, l)
		if err != nil {
			return spec, fmt.Errorf("join spec %s: %w", kind, err)
		}
		list := []market.SpecOption{}
		for _, it := range items {
			list = append(list, market.SpecOption{Code: it.Code, Name: it.Label})
		}
		spec.Options[kind] = list
	}
	return spec, nil
}

// GET /join/draft — what the partner has filled in so far, and where the
// sign-up stands.
func (c *JoinController) Draft(ctx *fiber.Ctx) error {
	uid, role, ok, resp := c.partner(ctx)
	if !ok {
		return resp
	}
	d, err := c.repo.Draft(ctx.Context(), uid, role)
	if err != nil {
		return c.failed(ctx, err, "join draft")
	}
	return response.Success(ctx, d)
}

// PUT /join/draft/:step — saves one step. Always answers 200 with the
// answers that were refused, so the app can show them by their fields.
func (c *JoinController) Save(ctx *fiber.Ctx) error {
	uid, role, ok, resp := c.partner(ctx)
	if !ok {
		return resp
	}
	var values map[string]any
	if err := ctx.BodyParser(&values); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	res, err := c.repo.Save(ctx.Context(), uid, role, ctx.Params("step"), values)
	if err != nil {
		return c.failed(ctx, err, "join save")
	}
	return response.Success(ctx, localize(res, lang(ctx)))
}

// POST /join/submit — sends the sign-up. 422 NOT_READY lists what's left.
func (c *JoinController) Submit(ctx *fiber.Ctx) error {
	uid, role, ok, resp := c.partner(ctx)
	if !ok {
		return resp
	}
	res, err := c.repo.Submit(ctx.Context(), uid, role)
	if errors.Is(err, repository.ErrJoinNotReady) {
		return ctx.Status(fiber.StatusUnprocessableEntity).JSON(response.ApiResponse{
			Success: false, Data: localize(res, lang(ctx)),
			Error: &response.ApiError{Code: "NOT_READY", Message: "Some answers or documents are missing"},
		})
	}
	if err != nil {
		return c.failed(ctx, err, "join send")
	}
	return response.Success(ctx, localize(res, lang(ctx)))
}

// docLinkTTL is how long Trdin's links to a partner's documents work.
const docLinkTTL = 10 * time.Minute

// GET /admin/approvals/:id/application — what the partner sent, with
// short-lived links to each document.
func (c *JoinController) Application(ctx *fiber.Ctx) error {
	app, err := c.repo.Application(ctx.Context(), ctx.Params("id"))
	if errors.Is(err, repository.ErrApprovalNotFound) {
		return response.NotFound(ctx, err.Error())
	}
	if err != nil {
		return c.failed(ctx, err, "application")
	}
	links := map[string]string{}
	for code, key := range app.Files {
		if c.links == nil {
			break
		}
		u, err := c.links.PresignedURL(ctx.Context(), key, docLinkTTL)
		if err != nil {
			return c.failed(ctx, err, "application link")
		}
		links[code] = u
	}
	country := market.Live()
	if cc, ok := market.Get(app.Country); ok {
		country = cc
	}
	spec, err := c.specFor(ctx, country, app.Role)
	if err != nil {
		return c.failed(ctx, err, "application")
	}
	return response.Success(ctx, fiber.Map{
		"application": app, "links": links, "steps": repository.JoinSteps[app.Role],
		"spec": spec,
	})
}

// POST /admin/approvals/:id/ask-fix {step, note} — sends the sign-up back to
// the partner to change one part.
func (c *JoinController) AskFix(ctx *fiber.Ctx) error {
	var in struct {
		Step string `json:"step"`
		Note string `json:"note"`
	}
	if err := ctx.BodyParser(&in); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	fix, err := c.repo.AskFix(ctx.Context(), ctx.Params("id"), in.Step, in.Note, userID(ctx))
	switch {
	case errors.Is(err, repository.ErrApprovalNotFound):
		return response.NotFound(ctx, err.Error())
	case errors.Is(err, repository.ErrFixNote), errors.Is(err, repository.ErrJoinStep):
		return response.BadRequest(ctx, err.Error())
	case err != nil:
		return c.failed(ctx, err, "ask fix")
	}
	c.tellFix(fix)
	return response.Success(ctx, fiber.Map{"status": "needs_fix"})
}
