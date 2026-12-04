package assist

import (
	"strings"
	"unicode"
)

// OrderRef is one of the customer's orders as the assistant can recognise
// it: the store and item names, and the order id (customers quote its last
// digits, e.g. "#400018").
type OrderRef struct {
	ID    string
	Names []string
}

// Words in item names too common to point at one order.
var weakNameWords = map[string]bool{
	"ml": true, "kg": true, "gm": true, "pack": true, "soft": true, "drink": true, "refreshing": true,
	"order": true, "food": true, "fresh": true, "new": true, "with": true, "and": true, "the": true,
}

// MatchOrders returns the orders the message most likely talks about, best
// first: those whose number it quotes, else those sharing the most of a
// store or item name with it (a typo still counts). None when nothing is
// named, several when it's a tie (e.g. two orders from the same store).
func MatchOrders(text string, orders []OrderRef) []string {
	q := normalize(text)
	words := strings.Fields(q)

	// An order number wins outright.
	var byNumber []string
	for _, w := range words {
		if len(w) < 4 || !allDigits(w) {
			continue
		}
		for _, o := range orders {
			id := strings.TrimSpace(o.ID)
			if strings.HasSuffix(id, w) {
				byNumber = append(byNumber, o.ID)
			}
		}
	}
	if len(byNumber) > 0 {
		return byNumber
	}

	best, out := 0.0, []string{}
	for _, o := range orders {
		s := 0.0
		for _, n := range o.Names {
			if v := nameScore(words, n); v > s {
				s = v
			}
		}
		switch {
		case s < 0.5:
		case s > best+0.01:
			best, out = s, []string{o.ID}
		case s >= best-0.01:
			out = append(out, o.ID)
		}
	}
	return out
}

// nameScore is the share of a name's meaningful words found in the message.
func nameScore(msg []string, name string) float64 {
	total, hit := 0, 0
	for _, n := range strings.Fields(normalize(name)) {
		if len([]rune(n)) < 3 || weakNameWords[n] || stop[n] || allDigits(n) {
			continue
		}
		total++
		for _, w := range msg {
			if w == n || (len([]rune(w)) >= 4 && len([]rune(n)) >= 4 && jaccard(trigrams(w), trigrams(n)) >= 0.5) {
				hit++
				break
			}
		}
	}
	if total == 0 {
		return 0
	}
	return float64(hit) / float64(total)
}

func allDigits(s string) bool {
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return s != ""
}
