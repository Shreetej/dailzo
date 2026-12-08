package assist

import (
	"errors"
	"testing"
)

// fakeModel maps known texts to fixed vectors and counts what it embeds.
type fakeModel struct {
	vecs  map[string][]float32
	calls map[string]int
	fail  bool
}

func (f *fakeModel) Embed(texts []string) ([][]float32, error) {
	if f.fail {
		return nil, errors.New("model down")
	}
	out := make([][]float32, len(texts))
	for i, t := range texts {
		f.calls[t]++
		v, ok := f.vecs[t]
		if !ok {
			v = []float32{0, 0, 1}
		}
		out[i] = v
	}
	return out, nil
}

func newFake() *fakeModel {
	return &fakeModel{calls: map[string]int{}, vecs: map[string][]float32{
		"where is my order": {1, 0, 0},
		"track my order":    {0.9, 0.436, 0},
		"i want a refund":   {0, 1, 0},
		"وين طلبي":          {0.98, 0.2, 0},
		"ابي فلوسي":         {0.1, 0.995, 0},
	}}
}

var embedTopics = []Topic{
	{ID: "where_order", Examples: []string{"where is my order", "track my order"}},
	{ID: "refund", Examples: []string{"i want a refund"}},
}

func TestEmbedMatcherRanksByMeaning(t *testing.T) {
	m := NewEmbedMatcher(newFake(), Thresholds{Answer: 0.8, Suggest: 0.5, Tie: 0.05})
	got := m.Match("وين طلبي", embedTopics)
	if len(got) != 2 || got[0].TopicID != "where_order" {
		t.Fatalf("got %+v, want where_order first", got)
	}
	if d := Decide(got, m.Thresholds()); d.Kind != Answer || d.TopicID != "where_order" {
		t.Fatalf("decision %+v, want answer where_order", d)
	}
	got = m.Match("ابي فلوسي", embedTopics)
	if got[0].TopicID != "refund" {
		t.Fatalf("got %+v, want refund first", got)
	}
}

func TestEmbedMatcherEmbedsEachExampleOnce(t *testing.T) {
	f := newFake()
	m := NewEmbedMatcher(f, Thresholds{Answer: 0.8, Suggest: 0.5})
	if err := m.Warm(embedTopics); err != nil {
		t.Fatal(err)
	}
	m.Match("وين طلبي", embedTopics)
	m.Match("ابي فلوسي", embedTopics)
	for _, ex := range []string{"where is my order", "track my order", "i want a refund"} {
		if f.calls[ex] != 1 {
			t.Errorf("%q embedded %d times, want 1", ex, f.calls[ex])
		}
	}
	// A topic edit adds an example: only the new one is embedded.
	edited := append([]Topic{}, embedTopics...)
	edited[1] = Topic{ID: "refund", Examples: []string{"i want a refund", "refund my money"}}
	m.Match("وين طلبي", edited)
	if f.calls["refund my money"] != 1 || f.calls["i want a refund"] != 1 {
		t.Errorf("calls after edit: %v", f.calls)
	}
}

func TestEmbedMatcherModelFailureOffersAPerson(t *testing.T) {
	f := newFake()
	f.fail = true
	m := NewEmbedMatcher(f, Thresholds{Answer: 0.8, Suggest: 0.5})
	got := m.Match("where is my order", embedTopics)
	if got != nil {
		t.Fatalf("got %+v, want nothing when the model fails", got)
	}
	if d := Decide(got, m.Thresholds()); d.Kind != Fallback {
		t.Fatalf("decision %+v, want fallback", d)
	}
}

func TestDecideTieAsksInsteadOfGuessing(t *testing.T) {
	scored := []Scored{{"a", 0.91}, {"b", 0.88}, {"c", 0.2}}
	if d := Decide(scored, Thresholds{Answer: 0.85, Suggest: 0.5, Tie: 0.05}); d.Kind != Suggest || len(d.Suggestions) != 2 {
		t.Fatalf("with tie 0.05 got %+v, want suggest a and b", d)
	}
	if d := Decide(scored, Thresholds{Answer: 0.85, Suggest: 0.5, Tie: 0.02}); d.Kind != Answer || d.TopicID != "a" {
		t.Fatalf("with tie 0.02 got %+v, want answer a", d)
	}
	// Tie 0 keeps the old default (0.03).
	if d := Decide(scored, Thresholds{Answer: 0.85, Suggest: 0.5}); d.Kind != Answer {
		t.Fatalf("default tie got %+v, want answer", d)
	}
}
