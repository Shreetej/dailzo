package controllers

import (
	"testing"

	"dailzo/pkg/assist"
	"dailzo/repository"
)

var botTopics = map[string]repository.HelpTopic{
	"where_order": {ID: "where_order", TitleEn: "Where is my order?", TitleAr: "أين طلبي؟", AnswerEn: "Here's your latest order.", AnswerAr: "هذا أحدث طلب لك.", Action: "order_status", AboutOrder: true, SortOrder: 10},
	"refund":      {ID: "refund", TitleEn: "I want a refund", TitleAr: "أريد استرداد المبلغ", AnswerEn: "Open the order and tap Request refund.", AnswerAr: "افتح الطلب.", Action: "refund_status", AboutOrder: true, SortOrder: 20},
	"human":       {ID: "human", TitleEn: "Talk to a person", TitleAr: "التحدث مع شخص", AnswerEn: "Passing this to our team.", AnswerAr: "سأحوّل محادثتك.", Action: "handoff", SortOrder: 110},
	"cancel":      {ID: "cancel", TitleEn: "Cancel my order", TitleAr: "إلغاء طلبي", AnswerEn: "Tap Talk to a person.", AnswerAr: "اضغط التحدث مع شخص.", Action: "cancel", AboutOrder: true, SortOrder: 30},
	"issue":       {ID: "issue", TitleEn: "Something's wrong with my order", TitleAr: "مشكلة في طلبي", AnswerEn: "Sorry about that.", AnswerAr: "نأسف لذلك.", Action: "offer_handoff", AboutOrder: true, SortOrder: 25},
	"faq":         {ID: "faq", TitleEn: "Change my address", TitleAr: "تغيير العنوان", AnswerEn: "Go to My Account > Addresses.", AnswerAr: "اذهب إلى حسابي.", SortOrder: 50},
}

func TestBotReply_AnswersWithTheTopicText(t *testing.T) {
	r := botReply(assist.Decision{Kind: assist.Answer, TopicID: "faq"}, botTopics, botInput{Lang: "en"})
	if r.Body != "Go to My Account > Addresses." || r.TopicID != "faq" || r.HandOff || r.Misses != 0 {
		t.Fatalf("faq answer = %+v", r)
	}
	r = botReply(assist.Decision{Kind: assist.Answer, TopicID: "faq"}, botTopics, botInput{Lang: "ar"})
	if r.Body != "اذهب إلى حسابي." {
		t.Fatalf("arabic answer = %q", r.Body)
	}
}

func TestBotReply_OrderStatusShowsTheRealOrder(t *testing.T) {
	order := map[string]any{"id": "ORDR1", "store": "Burger Point", "status": "placed"}
	r := botReply(assist.Decision{Kind: assist.Answer, TopicID: "where_order"}, botTopics, botInput{Lang: "en", Order: order})
	if r.Meta["order"] == nil || r.Body != "Here's your latest order." {
		t.Fatalf("with an order = %+v", r)
	}
	r = botReply(assist.Decision{Kind: assist.Answer, TopicID: "where_order"}, botTopics, botInput{Lang: "en"})
	if r.Meta["order"] != nil || r.Body != botText("en", "no_order") {
		t.Fatalf("without an order = %+v", r)
	}
}

func TestBotReply_RefundPointsAtTheOrder(t *testing.T) {
	r := botReply(assist.Decision{Kind: assist.Answer, TopicID: "refund"}, botTopics, botInput{Lang: "en"})
	if r.Meta["link"] != "refunds" || r.Meta["refund_order"] != nil {
		t.Fatalf("refund without an order = %+v", r.Meta)
	}
	order := map[string]any{"id": "ORDR1", "store": "Burger Point", "status": "delivered"}
	r = botReply(assist.Decision{Kind: assist.Answer, TopicID: "refund"}, botTopics, botInput{Lang: "en", Order: order})
	if r.Meta["refund_order"] == nil || r.Meta["order"] != nil {
		t.Fatalf("refund with an order = %+v", r.Meta)
	}
}

func TestBotReply_Cancel(t *testing.T) {
	cancel := assist.Decision{Kind: assist.Answer, TopicID: "cancel"}
	placed := map[string]any{"id": "O1", "status": "placed"}
	r := botReply(cancel, botTopics, botInput{Lang: "en", Order: placed})
	if r.Meta["offer_handoff"] != true || r.Meta["order"] == nil || r.HandOff {
		t.Fatalf("cancel a placed order = %+v", r)
	}
	delivered := map[string]any{"id": "O1", "status": "delivered"}
	r = botReply(cancel, botTopics, botInput{Lang: "en", Order: delivered})
	if r.Body != botText("en", "cancel_delivered") || r.Meta["refund_order"] == nil || r.Meta["offer_handoff"] != nil {
		t.Fatalf("cancel a delivered order = %+v", r)
	}
	r = botReply(cancel, botTopics, botInput{Lang: "en", Order: map[string]any{"id": "O1", "status": "cancelled"}})
	if r.Body != botText("en", "cancel_cancelled") || r.Meta["link"] != "refunds" {
		t.Fatalf("cancel a cancelled order = %+v", r)
	}
}

func TestOrderReplies(t *testing.T) {
	o := map[string]any{"id": "O1", "store": "Burger Point", "status": "delivered"}
	r := confirmOrderReply("en", o, "refund")
	if r.Body != botText("en", "confirm_order") || r.Meta["confirm_order"] == nil || r.Meta["pending_topic"] != "refund" {
		t.Fatalf("confirm = %+v", r)
	}
	r = chooseOrderReply("en", []map[string]any{o, o}, "cancel")
	if l, _ := r.Meta["order_choices"].([]map[string]any); len(l) != 2 || r.Meta["pending_topic"] != "cancel" {
		t.Fatalf("choose = %+v", r)
	}
	if r = chooseOrderReply("en", nil, ""); r.Body != botText("en", "no_orders") {
		t.Fatalf("no orders = %+v", r)
	}
	// A delivered order: order topics, but not "Where is my order?".
	list := []repository.HelpTopic{botTopics["where_order"], botTopics["refund"], botTopics["cancel"], botTopics["issue"], botTopics["faq"]}
	list[0].AboutOrder, list[1].AboutOrder = true, true
	r = orderHelpReply("en", o, list)
	s, _ := r.Meta["suggestions"].([]map[string]string)
	if len(s) != 3 || s[0]["id"] != "refund" || r.Meta["order"] == nil {
		t.Fatalf("order help = %+v", r)
	}
}

// "I want a refund" -> answer; "there is no refund there" -> the same topic
// again, so the answer didn't help: offer a person, don't repeat it.
func TestBotReply_SameTopicAgainOffersAPerson(t *testing.T) {
	again := []assist.Decision{
		{Kind: assist.Answer, TopicID: "refund"},
		{Kind: assist.Suggest, Suggestions: []string{"refund", "faq"}},
	}
	for _, d := range again {
		r := botReply(d, botTopics, botInput{Lang: "en", LastTopic: "refund"})
		if r.Body != botText("en", "not_helped") || r.Meta["offer_handoff"] != true || r.Misses != 1 || r.HandOff {
			t.Fatalf("%+v after refund = %+v", d, r)
		}
		r = botReply(d, botTopics, botInput{Lang: "en", LastTopic: "refund", Misses: 1})
		if r.Body != botText("en", "fallback_again") {
			t.Fatalf("second time = %q", r.Body)
		}
	}
	// Tapping the topic, or a different topic, still answers.
	r := botReply(again[0], botTopics, botInput{Lang: "en", LastTopic: "refund", Tapped: true})
	if r.Body != "Open the order and tap Request refund." {
		t.Fatalf("tapped = %q", r.Body)
	}
	r = botReply(assist.Decision{Kind: assist.Answer, TopicID: "faq"}, botTopics, botInput{Lang: "en", LastTopic: "refund"})
	if r.Body != "Go to My Account > Addresses." {
		t.Fatalf("another topic = %q", r.Body)
	}
}

func TestBotReply_HandOff(t *testing.T) {
	// Asked before the bot has tried: it asks what it's about first.
	r := botReply(assist.Decision{Kind: assist.Answer, TopicID: "human", Suggestions: []string{"refund"}}, botTopics, botInput{Lang: "en"})
	if r.HandOff || r.Body != botText("en", "human_first") || r.Meta["offer_handoff"] != nil {
		t.Fatalf("first ask = %+v", r)
	}
	// Asked again (or after the bot tried): passed on.
	r = botReply(assist.Decision{Kind: assist.Answer, TopicID: "human"}, botTopics, botInput{Lang: "en", LastTopic: "human", Tried: true})
	if !r.HandOff || r.Body != "Passing this to our team." {
		t.Fatalf("handoff = %+v", r)
	}
}

func TestBotReply_SuggestsAndFallsBack(t *testing.T) {
	r := botReply(assist.Decision{Kind: assist.Suggest, Suggestions: []string{"refund", "faq"}}, botTopics, botInput{Lang: "en"})
	s, _ := r.Meta["suggestions"].([]map[string]string)
	if r.Body != botText("en", "suggest") || len(s) != 2 || s[0]["title"] != "I want a refund" || r.Misses != 0 {
		t.Fatalf("suggest = %+v", r)
	}
	// First miss: say so, offer topics and a person.
	r = botReply(assist.Decision{Kind: assist.Fallback}, botTopics, botInput{Lang: "en"})
	if r.Body != botText("en", "fallback") || r.Meta["offer_handoff"] != true || r.Misses != 1 || r.HandOff {
		t.Fatalf("first miss = %+v", r)
	}
	// Second miss in a row: stronger offer of a person, still not forced.
	r = botReply(assist.Decision{Kind: assist.Fallback}, botTopics, botInput{Lang: "en", Misses: 1})
	if r.Body != botText("en", "fallback_again") || r.Meta["offer_handoff"] != true || r.Misses != 2 || r.HandOff {
		t.Fatalf("second miss = %+v", r)
	}
}

func TestLanguageOf(t *testing.T) {
	for header, want := range map[string]string{"ar": "ar", "ar-SA,ar;q=0.9": "ar", "en": "en", "": "en", "fr": "en"} {
		if got := languageOf(header); got != want {
			t.Errorf("languageOf(%q) = %q, want %q", header, got, want)
		}
	}
}
