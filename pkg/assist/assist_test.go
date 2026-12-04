package assist

import "testing"

var topics = []Topic{
	{ID: "where_order", Examples: []string{"where is my order", "track my order", "my order is late", "order status", "أين طلبي", "وين طلبي", "تتبع الطلب", "الطلب متأخر"}},
	{ID: "refund", Examples: []string{"i want a refund", "refund my money", "where is my refund", "أريد استرداد المبلغ", "حالة الاسترداد"}},
	{ID: "change_address", Examples: []string{"change my address", "how do i change my delivery address", "تغيير العنوان"}},
	{ID: "human", Examples: []string{"talk to a person", "i want a human", "speak to an agent", "أريد موظف"}},
}

func TestKeywordMatcher_ClearQuestions(t *testing.T) {
	m := KeywordMatcher{}
	cases := map[string]string{
		"Where is my order??":         "where_order",
		"track order please":          "where_order",
		"وين طلبي":                    "where_order",
		"أين طلبي؟":                   "where_order",
		"I want a refund":             "refund",
		"refund":                      "refund",
		"how can I change my address": "change_address",
		"Can I talk to a person":      "human",
	}
	for text, want := range cases {
		d := Decide(m.Match(text, topics), m.Thresholds())
		if d.Kind != Answer || d.TopicID != want {
			t.Errorf("%q -> %+v, want answer %s", text, d, want)
		}
	}
}

func TestKeywordMatcher_UnclearGetsSuggestionsOrFallback(t *testing.T) {
	m := KeywordMatcher{}
	// Badly misspelled: asks "Did you mean…" rather than guessing.
	if d := Decide(m.Match("tarck my ordr", topics), m.Thresholds()); d.Kind != Suggest || d.Suggestions[0] != "where_order" {
		t.Errorf("typos -> %+v, want where_order suggested first", d)
	}
	d := Decide(m.Match("asdf qwerty", topics), m.Thresholds())
	if d.Kind != Fallback {
		t.Errorf("gibberish -> %+v, want fallback", d)
	}
	if d := Decide(m.Match("", topics), m.Thresholds()); d.Kind != Fallback {
		t.Errorf("empty -> %+v, want fallback", d)
	}
}

func TestDecide(t *testing.T) {
	th := Thresholds{Answer: .6, Suggest: .3}
	d := Decide([]Scored{{"a", .9}, {"b", .5}}, th)
	if d.Kind != Answer || d.TopicID != "a" {
		t.Errorf("clear winner -> %+v", d)
	}
	d = Decide([]Scored{{"a", .5}, {"b", .45}, {"c", .35}, {"d", .2}}, th)
	if d.Kind != Suggest || len(d.Suggestions) != 3 || d.Suggestions[0] != "a" {
		t.Errorf("middling -> %+v, want 3 suggestions led by a", d)
	}
	d = Decide([]Scored{{"a", .1}}, th)
	if d.Kind != Fallback {
		t.Errorf("weak -> %+v, want fallback", d)
	}
	// Two topics nearly tied above the answer bar: ask instead of guessing.
	d = Decide([]Scored{{"a", .7}, {"b", .69}}, th)
	if d.Kind != Suggest {
		t.Errorf("near tie -> %+v, want suggestions", d)
	}
}
