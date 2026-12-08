package assist

import (
	"log"
	"math"
	"sort"
	"strings"
	"sync"
)

// Embedder turns texts into unit-length vectors whose dot product says how
// alike their meanings are. pkg/assist/onnxembed runs a small multilingual
// model on the CPU.
type Embedder interface {
	Embed(texts []string) ([][]float32, error)
}

// EmbedMatcher scores a message against each topic's examples by meaning
// rather than shared words, so paraphrases, Gulf dialect and typos match.
// It still only picks topics: the reply is always a topic's own text.
//
// Example vectors are kept, so each message costs one model run. If the
// model fails, Match returns nothing, which the bot answers by offering a
// person rather than guessing.
type EmbedMatcher struct {
	model Embedder
	th    Thresholds

	mu    sync.Mutex
	cache map[string][]float32 // example text → vector
}

// NewEmbedMatcher wraps model with thresholds calibrated for it
// (cmd/assisteval measures them on pkg/assist/testdata/eval.json).
func NewEmbedMatcher(model Embedder, th Thresholds) *EmbedMatcher {
	return &EmbedMatcher{model: model, th: th, cache: map[string][]float32{}}
}

func (m *EmbedMatcher) Thresholds() Thresholds { return m.th }

func (m *EmbedMatcher) Match(text string, topics []Topic) []Scored {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if err := m.warm(topics); err != nil {
		log.Printf("assist: embedding topic examples: %v", err)
		return nil
	}
	qv, err := m.model.Embed([]string{text})
	if err != nil || len(qv) != 1 {
		log.Printf("assist: embedding message: %v", err)
		return nil
	}
	q := qv[0]
	m.mu.Lock()
	out := make([]Scored, 0, len(topics))
	for _, t := range topics {
		best := math.Inf(-1)
		for _, ex := range t.Examples {
			if v, ok := m.cache[ex]; ok {
				best = math.Max(best, dot(q, v))
			}
		}
		if !math.IsInf(best, -1) {
			out = append(out, Scored{TopicID: t.ID, Score: best})
		}
	}
	m.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}

// Warm embeds every example not seen yet, so the first customer message
// after a start (or a topic edit) isn't slow.
func (m *EmbedMatcher) Warm(topics []Topic) error { return m.warm(topics) }

func (m *EmbedMatcher) warm(topics []Topic) error {
	m.mu.Lock()
	var missing []string
	seen := map[string]bool{}
	for _, t := range topics {
		for _, ex := range t.Examples {
			if _, ok := m.cache[ex]; !ok && !seen[ex] && strings.TrimSpace(ex) != "" {
				seen[ex] = true
				missing = append(missing, ex)
			}
		}
	}
	m.mu.Unlock()
	if len(missing) == 0 {
		return nil
	}
	vs, err := m.model.Embed(missing)
	if err != nil {
		return err
	}
	if len(vs) != len(missing) {
		return errEmbedCount
	}
	m.mu.Lock()
	for i, ex := range missing {
		m.cache[ex] = vs[i]
	}
	m.mu.Unlock()
	return nil
}

type embedError string

func (e embedError) Error() string { return string(e) }

const errEmbedCount = embedError("the model returned a different number of vectors than texts")

func dot(a, b []float32) float64 {
	n := min(len(a), len(b))
	var s float64
	for i := 0; i < n; i++ {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}
