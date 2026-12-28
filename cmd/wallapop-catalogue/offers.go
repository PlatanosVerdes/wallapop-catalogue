package main

import (
	"context"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const (
	pressOfferShow   = "offer"
	pressOfferAccept = "accept"
	pressOfferReject = "reject"
	pressAcceptYes   = "accept!"
	pressRejectYes   = "reject!"
)

var offerStates = map[string]string{
	"accepted":         "aceptada",
	"rejected":         "rechazada",
	"expired":          "caducada",
	"cancelled":        "cancelada",
	"failed":           "fallida",
	"payment required": "pendiente de que se pague",
}

func (b *botState) readOffer(ctx context.Context, n int, id string) (wallapop.Offer, error) {
	shop, err := b.shop(ctx, n)
	if err != nil {
		return wallapop.Offer{}, err
	}
	return shop.Offer(ctx, id)
}

// offerPanel reads the offer and leaves in the link what it shows.
func (b *botState) offerPanel(ctx context.Context, n int, link *inbox.Link, id string) panel {
	offer, err := b.readOffer(ctx, n, id)
	if err != nil {
		b.log.Error("could not read an offer", "err", err)
		link.Offer = &wallapop.Offer{ID: id}
		return panel{
			text: "💶 <b>Oferta</b> de " + bold(personOf(link.Chat)) + "\n" + b.about(n, link.Chat) +
				"\n\n⚠️ No la he podido leer: " + reason(err) + ".",
			keys: talkWith(link.Chat, []telegram.Button{nav("🔄 Volver a mirar", pressOfferShow)}),
		}
	}
	return b.shownOffer(n, link, offer)
}

func (b *botState) shownOffer(n int, link *inbox.Link, offer wallapop.Offer) panel {
	text := "💶 <b>Oferta de " + telegram.Escape(euros(offer.Amount)) + "</b>\n" + bold(personOf(link.Chat)) + "\n" + b.about(n, link.Chat)
	if offer.Status != wallapop.OfferPending {
		link.Offer = nil
		state, known := offerStates[offer.Status]
		if !known {
			state = offer.Status
		}
		return panel{text: text + "\n\nEstá " + telegram.Escape(state) + ".", keys: talkKeys(link.Chat)}
	}

	link.Offer = &offer
	if offer.ExpiresAt.After(time.Now()) {
		text += "\n⏰ Caduca " + when(offer.ExpiresAt, time.Now())
	}
	choices := []telegram.Button{{Text: "❌ Rechazar", Data: prefix + pressOfferReject, Style: "danger"}}
	if offer.Acceptable {
		choices = append([]telegram.Button{{Text: "✅ Aceptar", Data: prefix + pressOfferAccept, Style: "success"}}, choices...)
	} else if offer.Why != "" {
		text += "\n\n<i>" + telegram.Escape(offer.Why) + "</i>"
	}
	return panel{text: text, keys: talkWith(link.Chat, choices)}
}

func talkWith(chat wallapop.Conversation, first []telegram.Button) *telegram.Keyboard {
	keys := talkKeys(chat)
	keys.Rows = append([][]telegram.Button{first}, keys.Rows...)
	return keys
}

// onOffer always works on an offer read just now: the button may be days old.
func (b *botState) onOffer(ctx context.Context, n int, link inbox.Link, verb string) (string, error) {
	shown := link.Offer
	if shown == nil {
		return "Esa oferta ya está resuelta", nil
	}
	accept := verb == pressOfferAccept || verb == pressAcceptYes
	switch verb {
	case pressOfferShow, pressOfferAccept, pressOfferReject, pressAcceptYes, pressRejectYes:
	default:
		return "", nil
	}

	offer, err := b.readOffer(ctx, n, shown.ID)
	if err != nil {
		return "No he podido leer la oferta, prueba otra vez", nil
	}
	redraw := func(notice string, p panel) (string, error) {
		return notice, b.redraw(ctx, link.Message, p, link)
	}
	switch {
	case verb == pressOfferShow:
		return redraw("", b.shownOffer(n, &link, offer))
	case offer.Status != wallapop.OfferPending:
		return redraw("La oferta ya no está pendiente", b.shownOffer(n, &link, offer))
	case !sameOffer(*shown, offer):
		return redraw("La oferta ha cambiado, mírala otra vez", b.shownOffer(n, &link, offer))
	case accept && !offer.Acceptable:
		return redraw("Esta solo se puede aceptar en Wallapop", b.shownOffer(n, &link, offer))
	case verb == pressOfferAccept || verb == pressOfferReject:
		link.Offer = &offer
		return redraw("", b.confirmOffer(n, link, accept))
	}

	shop, err := b.shop(ctx, n)
	if err != nil {
		return "", err
	}
	done := "aceptada"
	if accept {
		err = shop.AcceptOffer(ctx, offer)
	} else {
		done = "rechazada"
		err = shop.RejectOffer(ctx, offer.ID)
	}
	text := "Oferta de <b>" + telegram.Escape(euros(offer.Amount)) + "</b> de " + bold(personOf(link.Chat)) + "\n" + b.about(n, link.Chat)
	ctx = context.WithoutCancel(ctx)
	if err != nil {
		b.log.Error("could not settle an offer", "accept", accept, "err", err)
		return redraw("", panel{
			text: "⚠️ " + text + "\n\nNo me consta que haya quedado " + done + ": " + reason(err) + ".",
			keys: talkWith(link.Chat, []telegram.Button{nav("🔄 Volver a mirar", pressOfferShow)}),
		})
	}
	link.Offer = nil
	icon := "✅ "
	if !accept {
		icon = "❌ "
	}
	return redraw("Oferta "+done, panel{text: icon + text + "\n\nHa quedado " + done + ".", keys: talkKeys(link.Chat)})
}

func sameOffer(a, b wallapop.Offer) bool {
	return a.ID == b.ID && a.Amount == b.Amount && a.BuyerID == b.BuyerID && a.ItemID == b.ItemID
}

func (b *botState) confirmOffer(n int, link inbox.Link, accept bool) panel {
	question, yes := "¿Rechazar", telegram.Button{Text: "❌ Sí, rechazar", Data: prefix + pressRejectYes, Style: "danger"}
	if accept {
		question, yes = "¿Aceptar", telegram.Button{Text: "✅ Sí, aceptar", Data: prefix + pressAcceptYes, Style: "success"}
	}
	return panel{
		text: question + " la oferta de <b>" + telegram.Escape(euros(link.Offer.Amount)) + "</b> de " +
			bold(personOf(link.Chat)) + "?\n" + b.about(n, link.Chat),
		keys: keyboard([]telegram.Button{yes, nav("‹ Volver", pressOfferShow)}),
	}
}
