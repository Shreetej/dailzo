package utils

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestImageUploaded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/photo.jpg":
			w.Header().Set("Content-Type", "image/jpeg")
		case "/page":
			w.Header().Set("Content-Type", "text/html")
		case "/moved":
			http.Redirect(w, r, "/photo.jpg", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	if err := ImageUploaded(ctx, srv.URL+"/photo.jpg"); err != nil {
		t.Errorf("a stored image: %v", err)
	}
	for _, path := range []string{"/missing.jpg", "/page", "/moved"} {
		if err := ImageUploaded(ctx, srv.URL+path); err == nil {
			t.Errorf("%s passed", path)
		}
	}
}
