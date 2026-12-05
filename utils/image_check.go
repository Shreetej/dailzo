package utils

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// imageCheckClient asks storage about uploaded images. It doesn't follow
// redirects: a stored image answers directly.
var imageCheckClient = &http.Client{
	Timeout: 8 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// ImageUploaded checks that url is an image that's really in storage, so a
// made-up link can't stand in for a photo. Callers check whose storage the
// link points at first.
func ImageUploaded(ctx context.Context, url string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, url, nil)
	if err != nil {
		return fmt.Errorf("check image: %w", err)
	}
	res, err := imageCheckClient.Do(req)
	if err != nil {
		return fmt.Errorf("check image: %w", err)
	}
	if err := res.Body.Close(); err != nil {
		return fmt.Errorf("check image: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("check image: storage answered %d", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/") {
		return fmt.Errorf("check image: not an image (%q)", ct)
	}
	return nil
}
