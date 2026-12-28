package inbox

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

type Kind int

const (
	Silent Kind = iota
	Message
	// Offer is the last that happened to an offer, also when the owner did it.
	Offer
	// OfferNews talks about an offer without saying which, so it is told just as it came.
	OfferNews
	Sale
	// Shipping is the first delivery notice of a listing whose sale was not recognised.
	Shipping
)

// Notice is one thing to tell. Several messages of a person come together, oldest first.
type Notice struct {
	Kind     Kind
	Chat     wallapop.Conversation
	Messages []wallapop.ChatMessage
	// Before is, in a Message, what else both have written, oldest first.
	Before []wallapop.ChatMessage
	// Full means every message read was new, so there may be older ones that were not read.
	Full bool
	// Quiet means the owner turned it off: only what is already on the screen may change.
	Quiet bool
}

// quiet never holds for a sale, nor for a delivery notice that may be one: the buyer has paid, and there is
// a deadline.
func (k Kind) quiet(chosen settings.Settings, at time.Time) bool {
	switch k {
	case Message:
		return chosen.Muted(settings.Messages, at)
	case Offer, OfferNews:
		return chosen.Muted(settings.Offers, at)
	}
	return false
}

// systemKinds are the site's own notices in a conversation, none worth telling. A kind not listed is
// taken for a person's, so a new one is not missed.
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
	// The buyer has the parcel, days after the sale.
	"delivery_transaction_claim_period_started": true,
}

var (
	soldText      = regexp.MustCompile(`(?i)\b(ha comprado|han comprado|has vendido|vendid[oa]|ha pagado|hecho una venta|nueva venta|venta (realizada|confirmada|completada))\b`)
	offerText     = regexp.MustCompile(`(?i)\boferta`)
	ownOfferText  = regexp.MustCompile(`(?i)\btu oferta\b`)
	calledOffText = regexp.MustCompile(`(?i)(cancel|rechaz|caduc|expir|devol|reembols)`)
)

// OfferID is the offer a message links to, empty when there is none.
func OfferID(m wallapop.ChatMessage) string {
	_, rest, _ := strings.Cut(m.OfferURL, "/chat/offer/")
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

// spoken is what somebody wrote, and not the site.
func spoken(m wallapop.ChatMessage) bool {
	return !systemKinds[m.Kind] && !strings.HasPrefix(m.Kind, "delivery")
}

func kindOf(chat wallapop.Conversation, m wallapop.ChatMessage) Kind {
	switch {
	case systemKinds[m.Kind]:
		return Silent
	case spoken(m):
		if m.Mine {
			return Silent
		}
		return Message
	case !chat.Mine && OfferID(m) != "":
		return Offer
	case !chat.Mine && !m.Mine && ownOfferText.MatchString(m.Text):
		return OfferNews
	case !chat.Mine:
		return Silent
	// Before the rest: a sale can carry its offer's link, and warn that it may be cancelled.
	case soldText.MatchString(m.Text):
		return Sale
	case OfferID(m) != "":
		return Offer
	case calledOffText.MatchString(m.Text):
		return Silent
	case m.OfferURL != "", offerText.MatchString(m.Text):
		if m.Mine {
			return Silent
		}
		return OfferNews
	}
	return Shipping
}

// sift splits what is new in a conversation into the notices to send and the messages that need
// none, as those of a person while they are off. What was already there says whether the sale is known.
func sift(chat wallapop.Conversation, chosen settings.Settings, isNew func(wallapop.ChatMessage) bool) (tell []Notice, skip []wallapop.ChatMessage) {
	messages := slices.Clone(chat.Messages)
	slices.Reverse(messages)
	slices.SortStableFunc(messages, func(a, b wallapop.ChatMessage) int { return cmp.Compare(a.At.UnixMilli(), b.At.UnixMilli()) })
	full := len(messages) >= perChat && isNew(messages[0])
	chat.Messages = nil

	last := map[string]string{}
	for _, m := range messages {
		if kindOf(chat, m) == Offer {
			last[OfferID(m)] = m.ID
		}
	}
	sold, shipping := false, false
	var before []wallapop.ChatMessage
	talk := -1
	for _, m := range messages {
		kind := kindOf(chat, m)
		switch {
		case kind == Offer && last[OfferID(m)] != m.ID,
			kind == Sale && sold,
			kind == Shipping && (sold || shipping):
			kind = Silent
		}
		switch kind {
		case Sale:
			sold = true
		case Shipping:
			shipping = true
		}
		if kind == Message && kind.quiet(chosen, m.At) {
			kind = Silent
		}
		if spoken(m) && (kind == Silent || !isNew(m)) {
			before = append(before, m)
		}
		if !isNew(m) {
			continue
		}
		if kind == Silent {
			skip = append(skip, m)
			continue
		}
		if kind == Message {
			if talk >= 0 {
				tell[talk].Messages = append(tell[talk].Messages, m)
				continue
			}
			talk = len(tell)
		}
		tell = append(tell, Notice{Kind: kind, Chat: chat, Messages: []wallapop.ChatMessage{m}, Full: full})
	}
	if talk >= 0 {
		tell[talk].Before = before
	}
	return tell, skip
}
