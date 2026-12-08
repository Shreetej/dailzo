//go:build assistmodel

package onnxembed

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"

	"dailzo/pkg/assist"

	"github.com/daulet/tokenizers"
	ort "github.com/yalue/onnxruntime_go"
)

type model struct {
	mu  sync.Mutex
	tk  *tokenizers.Tokenizer
	s   *ort.DynamicAdvancedSession
	dim int
}

// Load opens model.onnx and tokenizer.json from dir, with ONNX Runtime's
// shared library at libPath. Call the returned func on shutdown.
func Load(dir, libPath string) (assist.Embedder, func(), error) {
	noop := func() {}
	for _, f := range []string{"model.onnx", "tokenizer.json"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			return nil, noop, fmt.Errorf("model file: %w", err)
		}
	}
	if _, err := os.Stat(libPath); err != nil {
		return nil, noop, fmt.Errorf("onnxruntime library: %w", err)
	}
	ort.SetSharedLibraryPath(libPath)
	if err := ort.InitializeEnvironment(); err != nil {
		return nil, noop, fmt.Errorf("start onnxruntime: %w", err)
	}
	tk, err := tokenizers.FromFile(filepath.Join(dir, "tokenizer.json"))
	if err != nil {
		_ = ort.DestroyEnvironment()
		return nil, noop, fmt.Errorf("load tokenizer: %w", err)
	}
	opts, err := ort.NewSessionOptions()
	if err != nil {
		tk.Close()
		_ = ort.DestroyEnvironment()
		return nil, noop, fmt.Errorf("session options: %w", err)
	}
	defer func() { _ = opts.Destroy() }()
	// Two threads per message: quick replies without taking every core
	// from the API.
	if err := opts.SetIntraOpNumThreads(2); err != nil {
		tk.Close()
		_ = ort.DestroyEnvironment()
		return nil, noop, fmt.Errorf("session threads: %w", err)
	}
	s, err := ort.NewDynamicAdvancedSession(filepath.Join(dir, "model.onnx"),
		[]string{"input_ids", "attention_mask"}, []string{"last_hidden_state"}, opts)
	if err != nil {
		tk.Close()
		_ = ort.DestroyEnvironment()
		return nil, noop, fmt.Errorf("load model: %w", err)
	}
	m := &model{tk: tk, s: s}
	// One run up front proves the model works and tells its width.
	v, err := m.Embed([]string{"hello"})
	if err != nil {
		m.close()
		return nil, noop, fmt.Errorf("first run: %w", err)
	}
	m.dim = len(v[0])
	return m, m.close, nil
}

func (m *model) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.s != nil {
		_ = m.s.Destroy()
		m.s = nil
	}
	if m.tk != nil {
		m.tk.Close()
		m.tk = nil
	}
	_ = ort.DestroyEnvironment()
}

// Embed returns each text's first-token (CLS) vector, unit length: the
// pooling the model was trained with.
func (m *model) Embed(texts []string) ([][]float32, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.s == nil {
		return nil, fmt.Errorf("model closed")
	}
	out := make([][]float32, 0, len(texts))
	for _, t := range texts {
		v, err := m.one(t)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (m *model) one(text string) ([]float32, error) {
	enc := m.tk.EncodeWithOptions(text, true, tokenizers.WithReturnAttentionMask())
	n := len(enc.IDs)
	if n == 0 {
		return nil, fmt.Errorf("no tokens")
	}
	if n > maxTokens { // keep the closing token
		enc.IDs = append(enc.IDs[:maxTokens-1], enc.IDs[n-1])
		enc.AttentionMask = enc.AttentionMask[:maxTokens]
		n = maxTokens
	}
	ids := make([]int64, n)
	mask := make([]int64, n)
	for i := 0; i < n; i++ {
		ids[i] = int64(enc.IDs[i])
		mask[i] = int64(enc.AttentionMask[i])
	}
	a, err := ort.NewTensor(ort.NewShape(1, int64(n)), ids)
	if err != nil {
		return nil, fmt.Errorf("input tensor: %w", err)
	}
	defer func() { _ = a.Destroy() }()
	b, err := ort.NewTensor(ort.NewShape(1, int64(n)), mask)
	if err != nil {
		return nil, fmt.Errorf("mask tensor: %w", err)
	}
	defer func() { _ = b.Destroy() }()
	res := []ort.Value{nil}
	if err := m.s.Run([]ort.Value{a, b}, res); err != nil {
		return nil, fmt.Errorf("run model: %w", err)
	}
	defer func() { _ = res[0].Destroy() }()
	h, ok := res[0].(*ort.Tensor[float32])
	if !ok {
		return nil, fmt.Errorf("unexpected output %T", res[0])
	}
	shape := h.GetShape()
	if len(shape) != 3 || shape[2] <= 0 {
		return nil, fmt.Errorf("unexpected output shape %v", shape)
	}
	dim := int(shape[2])
	cls := make([]float32, dim)
	copy(cls, h.GetData()[:dim])
	var norm float64
	for _, x := range cls {
		norm += float64(x) * float64(x)
	}
	norm = math.Sqrt(norm)
	if norm == 0 {
		return nil, fmt.Errorf("zero vector")
	}
	for i := range cls {
		cls[i] = float32(float64(cls[i]) / norm)
	}
	return cls, nil
}
