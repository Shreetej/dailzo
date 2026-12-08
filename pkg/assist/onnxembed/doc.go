// Package onnxembed runs Trdin Assist's embedding model (IBM Granite
// Embedding Multilingual R2, 311M, int8 ONNX) on the CPU with ONNX Runtime
// and Hugging Face's tokenizer.
//
// The model needs cgo, libonnxruntime and libtokenizers.a, so it is only
// built with the assistmodel build tag (the Dockerfile does that). Without
// the tag, Load reports ErrNotBuilt and the bot keeps its keyword matcher.
package onnxembed

import (
	"errors"

	"dailzo/pkg/assist"
)

// ErrNotBuilt means this binary was built without the assistmodel tag.
var ErrNotBuilt = errors.New("built without the assistmodel tag")

// maxTokens bounds a message's length in tokens; customer messages are
// short, and the first token carries the meaning used.
const maxTokens = 128

// Thresholds turn this model's similarities into answers, measured with
// cmd/assisteval on pkg/assist/testdata/eval.json so that at most 2% of
// questions get a wrong answer. Below Suggest, a message gets the fallback,
// which offers a person. Re-measure after changing help topics (last: 057).
var Thresholds = assist.Thresholds{Answer: 0.915, Suggest: 0.84, Tie: 0.02}
