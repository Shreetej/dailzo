// Package assist decides how Trdin Assist answers a customer message: which
// help topic it matches, or which topics to suggest when it isn't sure. It
// never writes free text: answers are the help topics' own texts, so it
// can't promise anything the team didn't write.
//
// Matching is pluggable. KeywordMatcher (below) needs nothing but Go and
// handles English and Arabic, typos included; an embedding model can
// implement Matcher too and replace it.
package assist

import (
	"sort"
	"strings"
	"unicode"
)

// Topic is what a match is made against: the topic id and its example
// phrasings.
type Topic struct {
	ID       string
	Examples []string
}

// Scored is a topic's similarity to the message, 0..1.
type Scored struct {
	TopicID string
	Score   float64
}

// Matcher ranks topics for a message, best first.
type Matcher interface {
	Match(text string, topics []Topic) []Scored
	Thresholds() Thresholds
}

// Thresholds turn scores into a decision. They depend on the matcher: an
// embedding model's similarities sit in a different range than keywords'.
type Thresholds struct {
	Answer  float64 // at or above: answer with the top topic
	Suggest float64 // at or above: offer it as a suggestion
	// Tie is how close a runner-up can be before the bot asks instead of
	// picking one; 0 means nearTie.
	Tie float64
}

type Kind int

const (
	Fallback Kind = iota // nothing close: say so and offer a person
	Suggest              // close but unsure: "Did you mean…"
	Answer               // confident: answer the top topic
)

// Decision is what to do with one message.
type Decision struct {
	Kind        Kind
	TopicID     string   // Answer
	Suggestions []string // Suggest (and, with weak matches, Fallback)
}

// nearTie is the default Thresholds.Tie.
const nearTie = 0.03

// Decide picks the response for ranked scores (best first).
func Decide(scored []Scored, th Thresholds) Decision {
	if len(scored) == 0 || scored[0].Score < th.Suggest {
		return Decision{Kind: Fallback}
	}
	tie := th.Tie
	if tie == 0 {
		tie = nearTie
	}
	top := scored[0]
	if top.Score >= th.Answer && (len(scored) < 2 || top.Score-scored[1].Score > tie) {
		return Decision{Kind: Answer, TopicID: top.TopicID}
	}
	var s []string
	for _, x := range scored {
		if x.Score < th.Suggest || len(s) == 3 {
			break
		}
		s = append(s, x.TopicID)
	}
	return Decision{Kind: Suggest, Suggestions: s}
}

// KeywordMatcher scores a message against each topic's examples by shared
// words and, for typos, shared letter triples. Arabic is normalised (letter
// variants, diacritics) so "أين" and "اين" match.
type KeywordMatcher struct{}

func (KeywordMatcher) Thresholds() Thresholds { return Thresholds{Answer: 0.45, Suggest: 0.22} }

func (KeywordMatcher) Match(text string, topics []Topic) []Scored {
	q := normalize(text)
	if q == "" {
		return nil
	}
	qWords := contentWords(q)
	qGrams := trigrams(q)
	out := make([]Scored, 0, len(topics))
	for _, t := range topics {
		best := 0.0
		for _, ex := range t.Examples {
			e := normalize(ex)
			s := max(wordScore(qWords, contentWords(e)), 0.9*jaccard(qGrams, trigrams(e)))
			best = max(best, s)
		}
		out = append(out, Scored{TopicID: t.ID, Score: best})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Score > out[j].Score })
	return out
}

// Words that carry no meaning for matching.
var stop = map[string]bool{
	"i": true, "a": true, "an": true, "the": true, "is": true, "my": true, "me": true, "to": true, "do": true,
	"can": true, "how": true, "please": true, "pls": true, "want": true, "of": true, "for": true, "it": true,
	"in": true, "on": true, "and": true, "you": true, "your": true, "with": true, "this": true, "that": true,
	"في": true, "من": true, "على": true, "هل": true, "لو": true, "ممكن": true, "انا": true,
}

func contentWords(s string) map[string]bool {
	w := map[string]bool{}
	for _, f := range strings.Fields(s) {
		if !stop[f] {
			w[f] = true
		}
	}
	return w
}

// wordScore is the share of the example's meaningful words the message
// contains, weighted by how much of the message they cover (an F1).
func wordScore(q, e map[string]bool) float64 {
	if len(q) == 0 || len(e) == 0 {
		return 0
	}
	hit := 0
	for w := range q {
		if e[w] {
			hit++
		}
	}
	if hit == 0 {
		return 0
	}
	p, r := float64(hit)/float64(len(q)), float64(hit)/float64(len(e))
	return 2 * p * r / (p + r)
}

func trigrams(s string) map[string]bool {
	g := map[string]bool{}
	r := []rune(" " + s + " ")
	for i := 0; i+3 <= len(r); i++ {
		g[string(r[i:i+3])] = true
	}
	return g
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	in := 0
	for x := range a {
		if b[x] {
			in++
		}
	}
	return float64(in) / float64(len(a)+len(b)-in)
}

var arabicFold = strings.NewReplacer("أ", "ا", "إ", "ا", "آ", "ا", "ة", "ه", "ى", "ي", "ؤ", "و", "ئ", "ي", "ـ", "")

// normalize lowercases, folds Arabic letter variants, drops diacritics and
// punctuation, and collapses spaces.
func normalize(s string) string {
	s = arabicFold.Replace(strings.ToLower(s))
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Mn, r): // Arabic harakat and other marks
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			space = false
		default:
			if !space && b.Len() > 0 {
				b.WriteByte(' ')
				space = true
			}
		}
	}
	return strings.TrimSpace(b.String())
}
