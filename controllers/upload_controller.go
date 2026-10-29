package controllers

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"dailzo/pkg/response"
	"dailzo/pkg/storage"

	"github.com/gofiber/fiber/v2"
)

// maxUploadBytes stays under the app-wide 10 MB BodyLimit (main.go) so the
// multipart overhead never pushes a valid file over it.
const maxUploadBytes = 8 << 20

// presignTTL bounds how long a returned file URL stays usable.
const presignTTL = 15 * time.Minute

// uploadPurposes are the key prefixes a client may upload under.
var uploadPurposes = map[string]bool{"kyc": true}

// allowedUploadTypes maps the sniffed content type to the stored extension.
// The type is detected from the bytes, not trusted from the client.
var allowedUploadTypes = map[string]string{
	"image/jpeg":      ".jpg",
	"image/png":       ".png",
	"image/webp":      ".webp",
	"application/pdf": ".pdf",
}

type UploadController struct {
	store *storage.Store // nil when S3_* isn't configured
}

func NewUploadController(store *storage.Store) *UploadController {
	return &UploadController{store: store}
}

// POST /uploads — multipart `file` + `purpose`. Stores the file privately
// under <purpose>/<user id>/<random>.<ext> and returns its key (what callers
// persist, e.g. in kyc_documents) plus a short-lived URL to preview it.
func (c *UploadController) Upload(ctx *fiber.Ctx) error {
	if c.store == nil {
		return response.Error(ctx, fiber.StatusServiceUnavailable, "STORAGE_UNAVAILABLE", "File uploads are not configured")
	}
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "")
	}
	purpose := ctx.FormValue("purpose")
	if !uploadPurposes[purpose] {
		return response.BadRequest(ctx, "Invalid upload purpose")
	}
	fh, err := ctx.FormFile("file")
	if err != nil {
		return response.BadRequest(ctx, "A file is required")
	}
	if fh.Size <= 0 || fh.Size > maxUploadBytes {
		return response.BadRequest(ctx, "File must be smaller than 8 MB")
	}

	f, err := fh.Open()
	if err != nil {
		return response.BadRequest(ctx, "Could not read the file")
	}
	defer f.Close()

	head := make([]byte, 512)
	n, err := io.ReadFull(f, head)
	if err != nil && err != io.ErrUnexpectedEOF {
		return response.BadRequest(ctx, "Could not read the file")
	}
	head = head[:n]
	contentType := http.DetectContentType(head)
	ext, ok := allowedUploadTypes[contentType]
	if !ok {
		return response.BadRequest(ctx, "Only JPEG, PNG, WebP or PDF files are allowed")
	}

	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		return response.InternalError(ctx, "Upload failed")
	}
	key := fmt.Sprintf("%s/%s/%s%s", purpose, uid, hex.EncodeToString(random), ext)

	body := io.MultiReader(bytes.NewReader(head), f)
	if err := c.store.Put(ctx.Context(), key, body, fh.Size, contentType); err != nil {
		log.Printf("upload: %v", err)
		return response.InternalError(ctx, "Upload failed")
	}
	url, err := c.store.PresignedURL(ctx.Context(), key, presignTTL)
	if err != nil {
		log.Printf("upload: %v", err)
		return response.InternalError(ctx, "Upload failed")
	}
	return response.Created(ctx, fiber.Map{
		"key":          key,
		"url":          url,
		"content_type": contentType,
		"size":         fh.Size,
	})
}
