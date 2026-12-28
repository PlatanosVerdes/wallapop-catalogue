package inbox

import (
	"cmp"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

type Kind int

const (
	Silent Kind = iota
	Message
	Offer
	Sale
	// Shipping is the first delivery notice of a listing whose sale was not recognised.
	Shipping
)

// Notice is one thing to tell. Several messages of a person come together, oldest first.
type Notice struct {
	Kind     Kind
	Chat     wallapop.Conversation
	Messages []wallapop.ChatMessage
	// Full means every message read was new, so there may be older ones that were not read.
	Full bool
}

// systemKinds are the site's own notices in a conversation, from its message types. A kind not
// listed is taken for a person's, so a new one is not missed.
var systemKinds = map[string]bool{
	"review":                                true,
	"shipping_keywords_in_message_detected": true,
	"no_action":                             true,
	"prompt_buyer_to_sell":                  true,
	"price_drop":                            true,
	"drop_price":                            true,
	"chatbot_seller_joined":                 true,
	"mechanical_protection_requested":       true,
	"mechanical_protection_added":           true,
}

var (
	soldText      = regexp.MustCompile(`(?i)\b(ha comprado|han comprado|has vendido|vendid[oa]|ha pagado|nueva venta|venta (realizada|confirmada|completada))\b`)
	offerText     = regexp.MustCompile(`(?i)\boferta`)
	calledOffText = regexp.MustCompile(`(?i)(cancel|rechaz|caduc|expir|devol|reembols)`)
)

// OfferID is empty when the message carries no offer.
func OfferID(m wallapop.ChatMessage) string {
	if m.OfferURL == "" {
		return ""
	}
	return path.Base(strings.TrimRight(m.OfferURL, "/"))
}

func kindOf(chat wallapop.Conversation, m wallapop.ChatMessage) Kind {
	switch {
	case systemKinds[m.Kind]:
		return Silent
	case !strings.HasPrefix(m.Kind, "delivery"):
		if m.Mine {
			return Silent
		}
		return Message
	case !chat.Mine:
		return Silent
	case OfferID(m) != "":
		if m.Mine {
			return Silent
		}
		return Offer
	case calledOffText.MatchString(m.Text):
		return Silent
	case soldText.MatchString(m.Text):
		return Sale
	case offerText.MatchString(m.Text):
		return Silent
	}
	return Shipping
}

// sift splits what is new in a conversation into the notices to send and the messages that need
// none. What was already there says which sale and offers are known.
func sift(chat wallapop.Conversation, isNew func(wallapop.ChatMessage) bool) (tell []Notice, skip []wallapop.ChatMessage) {
	messages := slices.Clone(chat.Messages)
	slices.Reverse(messages)
	slices.SortStableFunc(messages, func(a, b wallapop.ChatMessage) int { return cmp.Compare(a.At.UnixMilli(), b.At.UnixMilli()) })
	full := len(messages) >= perChat && isNew(messages[0])
	chat.Messages = nil

	offers := map[string]bool{}
	sold, shipping := false, false
	for _, m := range messages {
		kind := kindOf(chat, m)
		switch {
		case kind == Offer && offers[OfferID(m)],
			kind == Sale && sold,
			kind == Shipping && (sold || shipping):
			kind = Silent
		}
		switch kind {
		case Offer:
			offers[OfferID(m)] = true
		case Sale:
			sold = true
		case Shipping:
			shipping = true
		}
		if !isNew(m) {
			continue
		}
		if kind == Silent {
			skip = append(skip, m)
			continue
		}
		if last := len(tell) - 1; kind == Message && last >= 0 && tell[last].Kind == Message {
			tell[last].Messages = append(tell[last].Messages, m)
			continue
		}
		tell = append(tell, Notice{Kind: kind, Chat: chat, Messages: []wallapop.ChatMessage{m}, Full: full && len(tell) == 0})
	}
	return tell, skip
}
