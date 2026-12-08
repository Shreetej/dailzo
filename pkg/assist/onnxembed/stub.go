//go:build !assistmodel

package onnxembed

import "dailzo/pkg/assist"

// Load reports ErrNotBuilt: this binary has no model support.
func Load(dir, libPath string) (assist.Embedder, func(), error) {
	return nil, func() {}, ErrNotBuilt
}
