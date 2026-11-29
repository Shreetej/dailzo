package controllers

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"dailzo/pkg/storage"

	"github.com/gofiber/fiber/v2"
)

type fakeMedia map[string]string

func (f fakeMedia) Get(_ context.Context, key string) (*storage.Object, error) {
	body, ok := f[key]
	if !ok {
		return nil, storage.ErrNotFound
	}
	return &storage.Object{Body: io.NopCloser(strings.NewReader(body)), Size: int64(len(body)),
		ContentType: "image/jpeg", ETag: "abc"}, nil
}

func mediaApp(src MediaSource) *fiber.App {
	app := fiber.New()
	app.Get("/api/v1/media/*", NewMediaController(src).Get)
	return app
}

func TestMedia_ServesPublicPicturesWithLongCache(t *testing.T) {
	app := mediaApp(fakeMedia{"product/u1/a.jpg": "JPEG", "catalog/b.jpg": "CAT"})
	for path, want := range map[string]string{"product/u1/a.jpg": "JPEG", "catalog/b.jpg": "CAT"} {
		resp, err := app.Test(httptest.NewRequest("GET", "/api/v1/media/"+path, nil))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 || string(body) != want {
			t.Fatalf("%s = %d %q, want 200 %q", path, resp.StatusCode, body, want)
		}
		if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "immutable") {
			t.Errorf("%s Cache-Control = %q, want immutable", path, cc)
		}
		if ct := resp.Header.Get("Content-Type"); ct != "image/jpeg" {
			t.Errorf("%s Content-Type = %q", path, ct)
		}
	}
}

// KYC documents share the bucket; they must never be readable here.
func TestMedia_RefusesPrivateAndOddKeys(t *testing.T) {
	app := mediaApp(fakeMedia{"kyc/u1/id.jpg": "SECRET", "product/../kyc/u1/id.jpg": "SECRET"})
	for _, path := range []string{"kyc/u1/id.jpg", "product/../kyc/u1/id.jpg", "product/", "test/x.txt", ""} {
		resp, err := app.Test(httptest.NewRequest("GET", "/api/v1/media/"+path, nil))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 404 || strings.Contains(string(body), "SECRET") {
			t.Errorf("%q = %d %q, want 404", path, resp.StatusCode, body)
		}
	}
}

func TestMedia_MissingAndUnchanged(t *testing.T) {
	app := mediaApp(fakeMedia{"catalog/b.jpg": "CAT"})
	resp, _ := app.Test(httptest.NewRequest("GET", "/api/v1/media/catalog/none.jpg", nil))
	if resp.StatusCode != 404 {
		t.Errorf("missing = %d, want 404", resp.StatusCode)
	}
	req := httptest.NewRequest("GET", "/api/v1/media/catalog/b.jpg", nil)
	req.Header.Set("If-None-Match", `"abc"`)
	resp, _ = app.Test(req)
	if resp.StatusCode != 304 {
		t.Errorf("If-None-Match = %d, want 304", resp.StatusCode)
	}
}

func TestMedia_NotConfigured(t *testing.T) {
	resp, _ := mediaApp(nil).Test(httptest.NewRequest("GET", "/api/v1/media/catalog/b.jpg", nil))
	if resp.StatusCode != 503 {
		t.Errorf("no storage = %d, want 503", resp.StatusCode)
	}
}

func TestUploadPurpose_ProductIsForSellersAndPicturesOnly(t *testing.T) {
	cases := []struct {
		purpose, userType, contentType string
		ok                             bool
	}{
		{"product", "restaurant", "image/jpeg", true},
		{"product", "grocery", "image/webp", true},
		{"product", "admin", "image/png", true},
		{"product", "customer", "image/jpeg", false},
		{"product", "restaurant", "application/pdf", false},
		{"kyc", "customer", "application/pdf", true},
		{"avatar", "restaurant", "image/jpeg", false},
	}
	for _, c := range cases {
		if got := uploadAllowed(c.purpose, c.userType, c.contentType); got != c.ok {
			t.Errorf("uploadAllowed(%s,%s,%s) = %v, want %v", c.purpose, c.userType, c.contentType, got, c.ok)
		}
	}
	if p := mediaPath("product/u1/a.jpg"); p != "/api/v1/media/product/u1/a.jpg" {
		t.Errorf("mediaPath = %q", p)
	}
}
