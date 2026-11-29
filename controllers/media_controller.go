package controllers

import (
	"context"
	"errors"
	"log"
	"strings"

	"dailzo/pkg/response"
	"dailzo/pkg/storage"

	"github.com/gofiber/fiber/v2"
)

// mediaPrefixes are the bucket folders anyone may read through /media:
// product pictures vendors upload and the starter catalog pictures. KYC
// documents share the bucket and stay reachable only by presigned URL.
var mediaPrefixes = []string{"product/", "catalog/"}

// mediaPathPrefix is what an image_url starts with when the picture lives in
// the bucket. Rows store the path, not a host, so the same row works for the
// emulator, a phone and production; each app puts its API address in front.
const mediaPathPrefix = "/api/v1/media/"

func mediaPath(key string) string { return mediaPathPrefix + key }

type MediaSource interface {
	Get(ctx context.Context, key string) (*storage.Object, error)
}

type MediaController struct {
	src MediaSource // nil when S3_* isn't configured
}

func NewMediaController(src MediaSource) *MediaController {
	return &MediaController{src: src}
}

func publicMediaKey(key string) bool {
	if strings.Contains(key, "..") || strings.Contains(key, "//") || strings.HasSuffix(key, "/") {
		return false
	}
	for _, p := range mediaPrefixes {
		if strings.HasPrefix(key, p) && len(key) > len(p) {
			return true
		}
	}
	return false
}

// GET /api/v1/media/* — streams a public picture from the bucket. Keys are
// never reused (each upload gets a random name), so a picture can be cached
// for a year: a vendor changing a picture produces a new URL, and the apps
// download only that one.
func (c *MediaController) Get(ctx *fiber.Ctx) error {
	if c.src == nil {
		return response.Error(ctx, fiber.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "Pictures are not configured")
	}
	key := ctx.Params("*")
	if !publicMediaKey(key) {
		return response.NotFound(ctx, "Picture not found")
	}
	obj, err := c.src.Get(ctx.Context(), key)
	if errors.Is(err, storage.ErrNotFound) {
		return response.NotFound(ctx, "Picture not found")
	}
	if err != nil {
		log.Printf("media: %v", err)
		return response.InternalError(ctx, "Could not load the picture")
	}
	etag := `"` + strings.Trim(obj.ETag, `"`) + `"`
	ctx.Set(fiber.HeaderCacheControl, "public, max-age=31536000, immutable")
	ctx.Set(fiber.HeaderETag, etag)
	if ctx.Get(fiber.HeaderIfNoneMatch) == etag {
		obj.Body.Close()
		return ctx.SendStatus(fiber.StatusNotModified)
	}
	if obj.ContentType != "" {
		ctx.Set(fiber.HeaderContentType, obj.ContentType)
	}
	// Fiber closes the body once it has been written.
	return ctx.SendStream(obj.Body, int(obj.Size))
}
