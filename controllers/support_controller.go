package controllers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"dailzo/pkg/assist"
	"dailzo/pkg/response"
	"dailzo/repository"

	"github.com/gofiber/fiber/v2"
)

// SupportController is Trdin Assist: the customer's chat, answered by the
// assistant from help topics and the customer's real orders, and handed to a
// person when it can't help. Agents (admins) take waiting chats, reply in the
// same chat and resolve them.
type SupportController struct {
	repo    *repository.SupportRepository
	matcher assist.Matcher

	mu       sync.Mutex
	topics   []repository.HelpTopic
	loadedAt time.Time
}

func NewSupportController(repo *repository.SupportRepository, matcher assist.Matcher) *SupportController {
	if matcher == nil {
		matcher = assist.KeywordMatcher{}
	}
	return &SupportController{repo: repo, matcher: matcher}
}

// The assistant's own lines (everything else is help-topic text).
var botTexts = map[string]map[string]string{
	"en": {
		"no_order":         "You don't have an order on the way right now.",
		"suggest":          "Did you mean one of these?",
		"fallback":         "Sorry, I didn't get that. You can pick a topic below, or talk to a person.",
		"fallback_again":   "I'm not able to help with this one. Shall I pass it to a person from our team?",
		"not_helped":       "Sorry that didn't help. A person from our team can look into it with you.",
		"human_first":      "I can connect you with our team. So they can help faster, what's it about? Pick a topic or tell me in a few words.",
		"confirm_order":    "Is it this order?",
		"choose_order":     "Which order is it about?",
		"no_orders":        "I can't find any orders from the last 30 days.",
		"order_help":       "What do you need help with on this order?",
		"cancel_delivered": "This order was already delivered, so it can't be cancelled. If something was wrong with it, you can request a refund.",
		"cancel_cancelled": "This order is already cancelled. Any refund due shows under Refund status.",
		"handoff":          "I'm passing this to our support team. Someone will reply here.",
		"resolved":         "Our team marked this as resolved. Message us again any time.",
		"cancel_asked":     "Your request to cancel order #%s is with Trdin's support team. They'll reply here, usually within a few minutes.",
		"cancel_ask_msg":   "Please cancel order #%s. Reason: %s.",
		"r_too_long":       "taking too long",
		"r_wrong_address":  "wrong address",
		"r_mistake":        "ordered by mistake",
		"r_other":          "another reason",
	},
	"ar": {
		"no_order":         "ليس لديك طلب في الطريق الآن.",
		"suggest":          "هل تقصد أحد هذه المواضيع؟",
		"fallback":         "عذرًا، لم أفهم ذلك. يمكنك اختيار موضوع أدناه، أو التحدث مع شخص.",
		"fallback_again":   "لا أستطيع المساعدة في هذا. هل أحوّله إلى أحد أفراد فريقنا؟",
		"not_helped":       "عذرًا، لم يساعدك ذلك. يمكن لأحد أفراد فريقنا متابعة الأمر معك.",
		"human_first":      "يمكنني توصيلك بفريقنا. حتى يساعدوك أسرع، ما الموضوع؟ اختر موضوعًا أو اكتبه في كلمات قليلة.",
		"confirm_order":    "هل هو هذا الطلب؟",
		"choose_order":     "عن أي طلب تتحدث؟",
		"no_orders":        "لا أجد أي طلبات خلال آخر 30 يومًا.",
		"order_help":       "بماذا أساعدك في هذا الطلب؟",
		"cancel_delivered": "تم توصيل هذا الطلب بالفعل، لذا لا يمكن إلغاؤه. إذا كانت فيه مشكلة، يمكنك طلب استرداد.",
		"cancel_cancelled": "هذا الطلب ملغى بالفعل. أي مبلغ مسترد يظهر في حالة الاسترداد.",
		"handoff":          "سأحوّل محادثتك إلى فريق الدعم. سيرد عليك أحدهم هنا.",
		"resolved":         "أغلق فريقنا هذه المحادثة. راسلنا مرة أخرى في أي وقت.",
		"cancel_asked":     "طلبك لإلغاء الطلب رقم %s لدى فريق دعم تردين. سيردون عليك هنا، عادةً خلال دقائق.",
		"cancel_ask_msg":   "أرجو إلغاء الطلب رقم %s. السبب: %s.",
		"r_too_long":       "تأخر كثيرًا",
		"r_wrong_address":  "العنوان خاطئ",
		"r_mistake":        "طلبته بالخطأ",
		"r_other":          "سبب آخر",
	},
}

func botText(lang, key string) string {
	if t, ok := botTexts[lang][key]; ok {
		return t
	}
	return botTexts["en"][key]
}

// languageOf reads the app's Accept-Language ("ar" or "ar-SA,…"); English
// otherwise.
func languageOf(header string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(header)), "ar") {
		return "ar"
	}
	return "en"
}

// reply is what the assistant says to one message.
type reply struct {
	Body    string
	TopicID string
	Meta    map[string]any
	HandOff bool // pass the chat to a person
	Misses  int  // messages in a row it couldn't place
}

func topicText(t repository.HelpTopic, lang string) (title, answer string) {
	if lang == "ar" {
		return t.TitleAr, t.AnswerAr
	}
	return t.TitleEn, t.AnswerEn
}

func suggestionList(ids []string, topics map[string]repository.HelpTopic, lang string) []map[string]string {
	out := []map[string]string{}
	for _, id := range ids {
		if t, ok := topics[id]; ok {
			title, _ := topicText(t, lang)
			out = append(out, map[string]string{"id": id, "title": title})
		}
	}
	return out
}

// botInput is what the assistant knows when it answers one message.
type botInput struct {
	Lang      string
	Order     map[string]any // the order the answer is about (nil if none)
	Misses    int            // messages in a row it couldn't place so far
	LastTopic string         // topic of its previous answer in this chat
	Tapped    bool           // the customer tapped a topic rather than typing
	Tried     bool           // it has already tried to help in this chat
}

func orderFinal(order map[string]any) string {
	switch fmt.Sprint(order["status"]) {
	case "delivered":
		return "delivered"
	case "cancelled":
		return "cancelled"
	}
	return ""
}

// repeats: typing about the topic it just answered ("there's no refund
// there") means the answer didn't help.
func repeats(d assist.Decision, topics map[string]repository.HelpTopic, in botInput) bool {
	top := d.TopicID
	if d.Kind == assist.Suggest && len(d.Suggestions) > 0 {
		top = d.Suggestions[0]
	}
	return !in.Tapped && d.Kind != assist.Fallback && top != "" && top == in.LastTopic &&
		topics[top].Action != "handoff" && topics[top].SortOrder < 900
}

// botReply turns a decision into the assistant's message. It only ever uses
// help-topic texts and its own fixed lines, so it can't promise anything.
func botReply(d assist.Decision, topics map[string]repository.HelpTopic, in botInput) reply {
	lang := in.Lang
	if repeats(d, topics, in) {
		key := "not_helped"
		if in.Misses >= 1 {
			key = "fallback_again"
		}
		return reply{Body: botText(lang, key), TopicID: in.LastTopic, Misses: in.Misses + 1,
			Meta: map[string]any{"offer_handoff": true}}
	}
	switch d.Kind {
	case assist.Answer:
		t, ok := topics[d.TopicID]
		if !ok {
			break
		}
		_, answer := topicText(t, lang)
		r := reply{Body: answer, TopicID: t.ID, Meta: map[string]any{}}
		if t.AboutOrder && in.Order != nil {
			r.Meta["order"] = in.Order
		}
		switch t.Action {
		case "order_status":
			if in.Order == nil {
				r.Body = botText(lang, "no_order")
			}
		case "refund_status":
			if in.Order != nil {
				delete(r.Meta, "order")
				r.Meta["refund_order"] = in.Order
			}
			r.Meta["link"] = "refunds"
		case "cancel":
			switch orderFinal(in.Order) {
			case "delivered":
				r.Body = botText(lang, "cancel_delivered")
				delete(r.Meta, "order")
				r.Meta["refund_order"] = in.Order
			case "cancelled":
				r.Body = botText(lang, "cancel_cancelled")
				r.Meta["link"] = "refunds"
			default:
				r.Meta["offer_handoff"] = true
			}
		case "offer_handoff":
			r.Meta["offer_handoff"] = true
		case "handoff":
			// Asked straight away: find out what it's about first, so
			// the bot gets a chance; asking again hands it over.
			if !in.Tried {
				return reply{Body: botText(lang, "human_first"), TopicID: t.ID,
					Meta: map[string]any{"suggestions": suggestionList(d.Suggestions, topics, lang)}}
			}
			r.HandOff = true
		}
		return r
	case assist.Suggest:
		return reply{Body: botText(lang, "suggest"), Misses: in.Misses,
			Meta: map[string]any{"suggestions": suggestionList(d.Suggestions, topics, lang)}}
	}
	// Fallback: say so, offer the commonest topics and a person. A second
	// miss in a row offers a person more plainly; it never hands off unasked.
	key := "fallback"
	if in.Misses >= 1 {
		key = "fallback_again"
	}
	return reply{Body: botText(lang, key), Misses: in.Misses + 1,
		Meta: map[string]any{"offer_handoff": true, "suggestions": suggestionList(d.Suggestions, topics, lang)}}
}

// confirmOrderReply asks whether the order the message named is the one;
// pending is the topic to answer once it is.
func confirmOrderReply(lang string, order map[string]any, pending string) reply {
	return reply{Body: botText(lang, "confirm_order"),
		Meta: map[string]any{"confirm_order": order, "pending_topic": pending}}
}

// chooseOrderReply lists orders to pick from.
func chooseOrderReply(lang string, orders []map[string]any, pending string) reply {
	if len(orders) == 0 {
		return reply{Body: botText(lang, "no_orders"), Meta: map[string]any{}}
	}
	return reply{Body: botText(lang, "choose_order"),
		Meta: map[string]any{"order_choices": orders, "pending_topic": pending}}
}

// orderHelpReply: an order was picked with no question yet; offer the
// order topics.
func orderHelpReply(lang string, order map[string]any, topics []repository.HelpTopic) reply {
	ids := []string{}
	byID := map[string]repository.HelpTopic{}
	for _, t := range topics {
		byID[t.ID] = t
		if t.AboutOrder && !(t.Action == "order_status" && orderFinal(order) != "") {
			ids = append(ids, t.ID)
		}
	}
	return reply{Body: botText(lang, "order_help"),
		Meta: map[string]any{"order": order, "suggestions": suggestionList(ids, byID, lang)}}
}

func orderByID(orders []map[string]any, id string) map[string]any {
	for _, o := range orders {
		if strings.TrimSpace(fmt.Sprint(o["id"])) == strings.TrimSpace(id) {
			return o
		}
	}
	return nil
}

// matchTopics is what a message is matched against: each topic's titles
// and examples.
func matchTopics(topics []repository.HelpTopic) []assist.Topic {
	list := make([]assist.Topic, 0, len(topics))
	for _, t := range topics {
		list = append(list, assist.Topic{ID: t.ID, Examples: append([]string{t.TitleEn, t.TitleAr}, t.Examples...)})
	}
	return list
}

// WarmAssist prepares a matcher that keeps work per example (the embedding
// model), so the first customer after a deploy isn't kept waiting.
func (c *SupportController) WarmAssist(ctx context.Context) error {
	w, ok := c.matcher.(interface{ Warm([]assist.Topic) error })
	if !ok {
		return nil
	}
	topics, err := c.helpTopics(ctx)
	if err != nil {
		return fmt.Errorf("load help topics: %w", err)
	}
	if err := w.Warm(matchTopics(topics)); err != nil {
		return fmt.Errorf("warm assist: %w", err)
	}
	return nil
}

// helpTopics caches the topics for a minute, so edits show up quickly
// without a query per message.
func (c *SupportController) helpTopics(ctx context.Context) ([]repository.HelpTopic, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.topics != nil && time.Since(c.loadedAt) < time.Minute {
		return c.topics, nil
	}
	t, err := c.repo.HelpTopics(ctx)
	if err != nil {
		return nil, err
	}
	c.topics, c.loadedAt = t, time.Now()
	return t, nil
}

func quickTopics(topics []repository.HelpTopic, lang string) []map[string]string {
	ids := []string{}
	for _, t := range topics {
		if t.SortOrder < 900 && len(ids) < 4 { // greeting and thanks aren't shortcuts
			ids = append(ids, t.ID)
		}
	}
	byID := map[string]repository.HelpTopic{}
	for _, t := range topics {
		byID[t.ID] = t
	}
	return suggestionList(ids, byID, lang)
}

// ─── Customer ────────────────────────────────────────────────────────────────

// GET /support/chat: the customer's open chat (started if none), its
// messages and the shortcut topics.
func (c *SupportController) GetChat(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "")
	}
	conv, err := c.repo.OpenConversation(ctx.Context(), uid)
	if err != nil {
		log.Printf("support: open chat: %v", err)
		return response.InternalError(ctx, "Could not open the chat")
	}
	msgs, err := c.repo.Messages(ctx.Context(), conv.ID, "")
	if err != nil {
		return response.InternalError(ctx, "Could not load the chat")
	}
	topics, _ := c.helpTopics(ctx.Context())
	return response.Success(ctx, fiber.Map{"conversation": conv, "messages": msgs,
		"topics": quickTopics(topics, languageOf(ctx.Get(fiber.HeaderAcceptLanguage)))})
}

// GET /support/chat/messages?after=<message id>: new messages for polling
// (agent replies arrive this way).
func (c *SupportController) GetChatMessages(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "")
	}
	after := ctx.Query("after")
	// Follow the chat that holds the last message the app has, even after it
	// was resolved (the app must still get "resolved"); else the open chat.
	var conv *repository.SupportConversation
	var err error
	if after != "" {
		conv, err = c.repo.ConversationOfMessage(ctx.Context(), uid, after)
	}
	if after == "" || errors.Is(err, repository.ErrConversationNotFound) {
		after = ""
		conv, err = c.repo.OpenConversation(ctx.Context(), uid)
	}
	if err != nil {
		return response.InternalError(ctx, "Could not load the chat")
	}
	msgs, err := c.repo.Messages(ctx.Context(), conv.ID, after)
	if err != nil {
		return response.InternalError(ctx, "Could not load the chat")
	}
	return response.Success(ctx, fiber.Map{"conversation": conv, "messages": msgs})
}

// POST /support/chat/messages {text, topic_id?}: stores the customer's
// message and, while the assistant has the chat, its reply. topic_id is a
// tapped suggestion or shortcut.
func (c *SupportController) PostChatMessage(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "")
	}
	var body struct {
		Text    string `json:"text"`
		TopicID string `json:"topic_id"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	text := strings.TrimSpace(body.Text)
	if text == "" || len([]rune(text)) > 1000 {
		return response.BadRequest(ctx, "Write a message of up to 1000 characters")
	}
	lang := languageOf(ctx.Get(fiber.HeaderAcceptLanguage))
	conv, err := c.repo.OpenConversation(ctx.Context(), uid)
	if err != nil {
		return response.InternalError(ctx, "Could not send the message")
	}
	first, err := c.repo.AddMessage(ctx.Context(), repository.SupportMessage{
		ConversationID: conv.ID, Sender: "customer", SenderID: uid, Body: text})
	if err != nil {
		return response.InternalError(ctx, "Could not send the message")
	}
	out := []repository.SupportMessage{first}
	// A person has the chat (or it's waiting for one): they answer.
	if conv.Status != "bot" {
		return response.Success(ctx, fiber.Map{"conversation": conv, "messages": out})
	}

	topics, err := c.helpTopics(ctx.Context())
	if err != nil {
		return response.InternalError(ctx, "Could not answer right now")
	}
	byID := map[string]repository.HelpTopic{}
	for _, t := range topics {
		byID[t.ID] = t
	}
	list := matchTopics(topics)
	var d assist.Decision
	if _, ok := byID[body.TopicID]; ok {
		d = assist.Decision{Kind: assist.Answer, TopicID: body.TopicID}
	} else {
		scored := c.matcher.Match(text, list)
		d = assist.Decide(scored, c.matcher.Thresholds())
	}
	topic := byID[d.TopicID]
	// Nothing close, or "talk to a person" before it has tried: offer the
	// main shortcuts rather than weak guesses.
	if d.Kind == assist.Fallback || (d.Kind == assist.Answer && topic.Action == "handoff") {
		for _, q := range quickTopics(topics, lang) {
			d.Suggestions = append(d.Suggestions, q["id"])
		}
	}

	in := botInput{Lang: lang, Misses: conv.Misses, Tapped: body.TopicID != ""}
	last, err := c.repo.LastBotMessage(ctx.Context(), conv.ID)
	if err != nil {
		log.Printf("support: last bot message: %v", err)
	}
	if last != nil {
		in.LastTopic = last.TopicID
	}
	// It has tried once it has said anything beyond hello / you're welcome.
	in.Tried = conv.Misses > 0 || (last != nil && byID[in.LastTopic].SortOrder < 900)

	r, err := c.answerAboutOrders(ctx.Context(), uid, conv, text, d, byID, in)
	if err != nil {
		log.Printf("support: orders: %v", err)
		r = botReply(d, byID, in)
	}
	if r.Misses != conv.Misses {
		_ = c.repo.SetMisses(ctx.Context(), conv.ID, r.Misses)
	}
	bot, err := c.repo.AddMessage(ctx.Context(), repository.SupportMessage{
		ConversationID: conv.ID, Sender: "bot", Body: r.Body, TopicID: r.TopicID, Meta: r.Meta})
	if err != nil {
		return response.InternalError(ctx, "Could not answer right now")
	}
	out = append(out, bot)
	if r.HandOff {
		if err := c.repo.HandOff(ctx.Context(), conv.ID); err != nil {
			return response.InternalError(ctx, "Could not reach the support team")
		}
		conv.Status = "waiting_agent"
	}
	return response.Success(ctx, fiber.Map{"conversation": conv, "messages": out})
}

// answerAboutOrders works out which order the message is about before
// answering: one it names (by item, store or number) is confirmed first;
// several are listed to pick from; an order question with none named uses
// the chat's order, or the only recent one, or asks which.
func (c *SupportController) answerAboutOrders(ctx context.Context, uid string, conv *repository.SupportConversation,
	text string, d assist.Decision, byID map[string]repository.HelpTopic, in botInput) (reply, error) {
	topic := byID[d.TopicID]
	orderQuestion := d.Kind == assist.Answer && topic.AboutOrder
	if !orderQuestion && (d.Kind == assist.Answer || in.Tapped) {
		return botReply(d, byID, in), nil
	}
	orders, err := c.repo.RecentOrders(ctx, uid, 10)
	if err != nil {
		return reply{}, err
	}
	pending := ""
	if orderQuestion {
		pending = topic.ID
	}
	var named []string
	if !in.Tapped {
		refs := make([]assist.OrderRef, 0, len(orders))
		for _, o := range orders {
			names := []string{fmt.Sprint(o["store"])}
			if items, ok := o["items"].([]string); ok {
				names = append(names, items...)
			}
			refs = append(refs, assist.OrderRef{ID: fmt.Sprint(o["id"]), Names: names})
		}
		named = assist.MatchOrders(text, refs)
	}
	// Naming the order the chat is already about needs no confirming.
	for _, id := range named {
		if id == strings.TrimSpace(conv.OrderID) {
			named = nil
			break
		}
	}
	switch {
	case len(named) == 1:
		return confirmOrderReply(in.Lang, orderByID(orders, named[0]), pending), nil
	case len(named) > 1:
		picks := []map[string]any{}
		for _, id := range named {
			picks = append(picks, orderByID(orders, id))
		}
		return chooseOrderReply(in.Lang, picks, pending), nil
	case !orderQuestion:
		return botReply(d, byID, in), nil
	}

	order := orderByID(orders, conv.OrderID)
	if order == nil && conv.OrderID != "" {
		// Linked but older than the recent list.
		if order, err = c.repo.CustomerOrder(ctx, uid, conv.OrderID); err != nil {
			return reply{}, err
		}
	}
	if order == nil && !repeats(d, byID, in) {
		switch {
		case topic.Action == "order_status":
			if order, err = c.repo.LatestActiveOrder(ctx, uid); err != nil {
				return reply{}, err
			}
		case len(orders) == 1:
			order = orders[0]
		case len(orders) > 1:
			if len(orders) > 5 {
				orders = orders[:5]
			}
			return chooseOrderReply(in.Lang, orders, pending), nil
		}
	}
	if order != nil && strings.TrimSpace(conv.OrderID) != fmt.Sprint(order["id"]) {
		if err := c.repo.SetOrder(ctx, conv.ID, fmt.Sprint(order["id"])); err != nil {
			return reply{}, err
		}
	}
	in.Order = order
	return botReply(d, byID, in), nil
}

// POST /support/chat/order {order_id}: the customer confirmed or picked an
// order (or opened the chat from one). The chat is then about it, and the
// assistant answers what it was waiting to (or asks what's wrong). An empty
// order_id ("Another order") lists their recent orders.
func (c *SupportController) PostChatOrder(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "")
	}
	var body struct {
		OrderID string `json:"order_id"`
	}
	if err := ctx.BodyParser(&body); err != nil {
		return response.BadRequest(ctx, "invalid input")
	}
	lang := languageOf(ctx.Get(fiber.HeaderAcceptLanguage))
	conv, err := c.repo.OpenConversation(ctx.Context(), uid)
	if err != nil {
		return response.InternalError(ctx, "Could not open the chat")
	}
	topics, err := c.helpTopics(ctx.Context())
	if err != nil {
		return response.InternalError(ctx, "Could not answer right now")
	}
	byID := map[string]repository.HelpTopic{}
	for _, t := range topics {
		byID[t.ID] = t
	}
	last, err := c.repo.LastBotMessage(ctx.Context(), conv.ID)
	if err != nil {
		log.Printf("support: last bot message: %v", err)
	}
	pending := ""
	if last != nil {
		pending, _ = last.Meta["pending_topic"].(string)
	}
	out := []repository.SupportMessage{}
	add := func(m repository.SupportMessage) error {
		saved, err := c.repo.AddMessage(ctx.Context(), m)
		if err == nil {
			out = append(out, saved)
		}
		return err
	}

	var r reply
	if strings.TrimSpace(body.OrderID) == "" {
		orders, err := c.repo.RecentOrders(ctx.Context(), uid, 5)
		if err != nil {
			return response.InternalError(ctx, "Could not load your orders")
		}
		r = chooseOrderReply(lang, orders, pending)
	} else {
		order, err := c.repo.CustomerOrder(ctx.Context(), uid, body.OrderID)
		if err != nil {
			return response.InternalError(ctx, "Could not load the order")
		}
		if order == nil {
			return response.NotFound(ctx, "Order not found")
		}
		id := fmt.Sprint(order["id"])
		if err := c.repo.SetOrder(ctx.Context(), conv.ID, id); err != nil {
			return response.InternalError(ctx, "Could not link the order")
		}
		conv.OrderID = id
		short := id
		if len(short) > 6 {
			short = short[len(short)-6:]
		}
		label := "#" + short
		if store := fmt.Sprint(order["store"]); store != "" {
			label += " · " + store
		}
		if err := add(repository.SupportMessage{ConversationID: conv.ID, Sender: "customer", SenderID: uid,
			Body: label}); err != nil {
			return response.InternalError(ctx, "Could not send the message")
		}
		if conv.Status != "bot" { // a person has the chat; they see the order
			return response.Success(ctx, fiber.Map{"conversation": conv, "messages": out})
		}
		if t, ok := byID[pending]; ok && t.AboutOrder {
			r = botReply(assist.Decision{Kind: assist.Answer, TopicID: pending}, byID,
				botInput{Lang: lang, Order: order, Tapped: true, Tried: true})
		} else {
			r = orderHelpReply(lang, order, topics)
		}
	}
	if conv.Status != "bot" {
		return response.Success(ctx, fiber.Map{"conversation": conv, "messages": out})
	}
	if r.Misses != conv.Misses {
		if err := c.repo.SetMisses(ctx.Context(), conv.ID, r.Misses); err != nil {
			log.Printf("support: misses: %v", err)
		}
	}
	if err := add(repository.SupportMessage{ConversationID: conv.ID, Sender: "bot", Body: r.Body,
		TopicID: r.TopicID, Meta: r.Meta}); err != nil {
		return response.InternalError(ctx, "Could not answer right now")
	}
	if r.HandOff {
		if err := c.repo.HandOff(ctx.Context(), conv.ID); err != nil {
			return response.InternalError(ctx, "Could not reach the support team")
		}
		conv.Status = "waiting_agent"
	}
	return response.Success(ctx, fiber.Map{"conversation": conv, "messages": out})
}

// POST /support/chat/handoff: "Talk to a person".
func (c *SupportController) PostHandOff(ctx *fiber.Ctx) error {
	uid := userID(ctx)
	if uid == "" {
		return response.Unauthorized(ctx, "")
	}
	conv, err := c.repo.OpenConversation(ctx.Context(), uid)
	if err != nil {
		return response.InternalError(ctx, "Could not reach the support team")
	}
	out := []repository.SupportMessage{}
	if conv.Status == "bot" {
		m, err := c.repo.AddMessage(ctx.Context(), repository.SupportMessage{ConversationID: conv.ID, Sender: "bot",
			Body: botText(languageOf(ctx.Get(fiber.HeaderAcceptLanguage)), "handoff")})
		if err != nil {
			return response.InternalError(ctx, "Could not reach the support team")
		}
		if err := c.repo.HandOff(ctx.Context(), conv.ID); err != nil {
			return response.InternalError(ctx, "Could not reach the support team")
		}
		conv.Status = "waiting_agent"
		out = append(out, m)
	}
	return response.Success(ctx, fiber.Map{"conversation": conv, "messages": out})
}

// ─── Agents (admin) ──────────────────────────────────────────────────────────

// GET /admin/support/chats?status=waiting_agent|with_agent|resolved&mine=true
func (c *SupportController) AgentQueue(ctx *fiber.Ctx) error {
	status := ctx.Query("status", "waiting_agent")
	if status != "waiting_agent" && status != "with_agent" && status != "resolved" && status != "bot" {
		return response.BadRequest(ctx, "status must be waiting_agent, with_agent, resolved or bot")
	}
	agent := ""
	if ctx.QueryBool("mine") {
		agent = userID(ctx)
	}
	list, err := c.repo.Queue(ctx.Context(), status, agent)
	if err != nil {
		log.Printf("support: queue: %v", err)
		return response.InternalError(ctx, "Could not load chats")
	}
	return response.Success(ctx, list)
}

// GET /admin/support/chats/:id: the chat and all its messages.
func (c *SupportController) AgentChat(ctx *fiber.Ctx) error {
	conv, err := c.repo.Conversation(ctx.Context(), ctx.Params("id"))
	if errors.Is(err, repository.ErrConversationNotFound) {
		return response.NotFound(ctx, "Chat not found")
	}
	if err != nil {
		return response.InternalError(ctx, "Could not load the chat")
	}
	msgs, err := c.repo.Messages(ctx.Context(), conv.ID, ctx.Query("after"))
	if err != nil {
		return response.InternalError(ctx, "Could not load the chat")
	}
	return response.Success(ctx, fiber.Map{"conversation": conv, "messages": msgs})
}

func (c *SupportController) claimErr(ctx *fiber.Ctx, err error) error {
	switch {
	case errors.Is(err, repository.ErrConversationNotFound):
		return response.NotFound(ctx, "Chat not found")
	case errors.Is(err, repository.ErrConversationTaken):
		return response.Error(ctx, fiber.StatusConflict, "CHAT_TAKEN", "Another agent has this chat, or it is closed")
	}
	log.Printf("support: %v", err)
	return response.InternalError(ctx, "Could not update the chat")
}

// adminChat answers 403 when a chat sent to Trdin admin is touched by
// someone else: agents could take and close it, so admin never saw it.
func (c *SupportController) adminChat(ctx *fiber.Ctx, id string) (bool, error) {
	if t, _ := ctx.Locals("user_type").(string); t == "admin" {
		return false, nil
	}
	conv, err := c.repo.Conversation(ctx.Context(), id)
	if err != nil {
		return true, c.claimErr(ctx, err)
	}
	if conv.NeedsAdmin {
		return true, response.Error(ctx, fiber.StatusForbidden, "WITH_ADMIN", "This chat was sent to Trdin admin")
	}
	return false, nil
}

// POST /admin/support/chats/:id/claim
func (c *SupportController) AgentClaim(ctx *fiber.Ctx) error {
	if stop, err := c.adminChat(ctx, ctx.Params("id")); stop {
		return err
	}
	if err := c.repo.Claim(ctx.Context(), ctx.Params("id"), userID(ctx)); err != nil {
		return c.claimErr(ctx, err)
	}
	return response.SuccessWithMessage(ctx, "claimed", nil)
}

// POST /admin/support/chats/:id/messages {text}: replying takes the chat if
// it was still waiting.
func (c *SupportController) AgentReply(ctx *fiber.Ctx) error {
	var body struct {
		Text string `json:"text"`
	}
	if err := ctx.BodyParser(&body); err != nil || strings.TrimSpace(body.Text) == "" {
		return response.BadRequest(ctx, "text is required")
	}
	if len([]rune(strings.TrimSpace(body.Text))) > 1000 {
		return response.BadRequest(ctx, "Write a message of up to 1000 characters")
	}
	id, agent := ctx.Params("id"), userID(ctx)
	if stop, err := c.adminChat(ctx, id); stop {
		return err
	}
	if err := c.repo.Claim(ctx.Context(), id, agent); err != nil {
		return c.claimErr(ctx, err)
	}
	m, err := c.repo.AddMessage(ctx.Context(), repository.SupportMessage{
		ConversationID: id, Sender: "agent", SenderID: agent, Body: strings.TrimSpace(body.Text)})
	if err != nil {
		return response.InternalError(ctx, "Could not send the reply")
	}
	return response.Created(ctx, m)
}

// POST /admin/support/chats/:id/resolve {note?}: closes the chat and tells
// the customer.
func (c *SupportController) AgentResolve(ctx *fiber.Ctx) error {
	var body struct {
		Note string `json:"note"`
		Lang string `json:"lang"`
	}
	_ = ctx.BodyParser(&body)
	id, agent := ctx.Params("id"), userID(ctx)
	if stop, err := c.adminChat(ctx, id); stop {
		return err
	}
	if err := c.repo.Resolve(ctx.Context(), id, agent, strings.TrimSpace(body.Note)); err != nil {
		return c.claimErr(ctx, err)
	}
	lang := body.Lang
	if lang != "ar" {
		lang = "en"
	}
	if _, err := c.repo.AddMessage(ctx.Context(), repository.SupportMessage{
		ConversationID: id, Sender: "bot", Body: botText(lang, "resolved")}); err != nil {
		log.Printf("support: resolved note: %v", err)
	}
	return response.SuccessWithMessage(ctx, "resolved", nil)
}
