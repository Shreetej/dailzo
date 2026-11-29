package storage_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"dailzo/config"
	"dailzo/pkg/storage"

	"github.com/joho/godotenv"
)

// Integration test against the configured bucket (S3_* in .env); skipped
// when storage isn't configured.
func TestStore_PutPresignDelete(t *testing.T) {
	// Tests run from this package's directory; pick up the repo-root .env
	// (no-op when it's absent, e.g. in CI with real env vars).
	_ = godotenv.Load("../../.env")
	store, err := storage.New(config.LoadConfig().Storage())
	if err == storage.ErrNotConfigured {
		t.Skip("object storage not configured")
	}
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	key := "test/storage-roundtrip-" + time.Now().Format("20060102150405.000000") + ".txt"
	body := "dailzo storage round trip"

	if err := store.Put(ctx, key, strings.NewReader(body), int64(len(body)), "text/plain"); err != nil {
		t.Fatalf("Put: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Delete(context.Background(), key); err != nil {
			t.Errorf("Delete: %v", err)
		}
	})

	obj, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, _ := io.ReadAll(obj.Body)
	obj.Body.Close()
	if string(got) != body || obj.Size != int64(len(body)) || obj.ETag == "" {
		t.Fatalf("Get = %q size %d etag %q", got, obj.Size, obj.ETag)
	}
	if _, err := store.Get(ctx, key+".missing"); err != storage.ErrNotFound {
		t.Fatalf("Get missing = %v, want ErrNotFound", err)
	}

	url, err := store.PresignedURL(ctx, key, time.Minute)
	if err != nil {
		t.Fatalf("PresignedURL: %v", err)
	}
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET presigned: %v", err)
	}
	defer resp.Body.Close()
	got, _ = io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(got) != body {
		t.Fatalf("GET presigned = %d %q, want 200 %q", resp.StatusCode, got, body)
	}
}
