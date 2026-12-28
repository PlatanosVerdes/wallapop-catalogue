package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const (
	pressOfferShow   = "offer"
	pressOfferReject = "reject"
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

// findOffer answers the request behind a chat's notice, or nil unless exactly one can be it.
func (b *botState) findOffer(ctx context.Context, n int, chat wallapop.Conversation, text string) *wallapop.Offer {
	if !chat.Mine {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	shop, err := b.shop(ctx, n)
	if err != nil {
		b.log.Error("could not look for an offer", "err", err)
		return nil
	}
	offers, err := shop.Offers(ctx, chat.BuyerID, chat.ItemID)
	if err != nil {
		b.log.Error("could not look for an offer", "err", err)
		return nil
	}
	amounts := centsIn(text)
	offers = slices.DeleteFunc(offers, func(o wallapop.Offer) bool {
		return o.Status != wallapop.OfferPending || o.BuyerID != chat.BuyerID || o.ItemID != chat.ItemID ||
			(len(amounts) > 0 && !slices.Contains(amounts, cents(o.Amount.Amount)))
	})
	if len(offers) != 1 {
		b.log.Warn("no single request matches an offer, so it cannot be rejected from the bot", "matching", len(offers))
		return nil
	}
	return &offers[0]
}

var amountText = regexp.MustCompile(`(\d{1,3}(?:\.\d{3})+|\d+)(?:[.,](\d{1,2}))?\s*(?:€|EUR|euros?)`)

// centsIn reads the amounts of a text, like "1.200,50 €".
func centsIn(text string) []int64 {
	var out []int64
	for _, m := range amountText.FindAllStringSubmatch(text, -1) {
		amount, err := strconv.ParseFloat(strings.ReplaceAll(m[1], ".", "")+"."+m[2]+"0", 64)
		if err == nil {
			out = append(out, cents(amount))
		}
	}
	return out
}

func cents(amount float64) int64 { return int64(math.Round(amount * 100)) }

// offerURL only trusts a link to Wallapop: Telegram refuses the whole message over a bad one.
func offerURL(link string) string {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || (u.Host != "wallapop.com" && !strings.HasSuffix(u.Host, ".wallapop.com")) {
		return chatsURL
	}
	return u.String()
}

// offerPanel offers to reject only the request the link knows. Accepting needs choices that only the
// app has.
func (b *botState) offerPanel(n int, link inbox.Link) panel {
	title, hint := "💶 <b>Oferta</b>", "Acéptala o recházala en Wallapop."
	open := telegram.Button{Text: "🔗 Abrir en Wallapop", URL: link.URL}
	first := []telegram.Button{open}
	extra := ""
	if link.Offer != nil {
		title, hint = "💶 <b>Oferta de "+telegram.Escape(euros(link.Offer.Amount))+"</b>", "Para aceptarla, ábrela en Wallapop."
		first = []telegram.Button{{Text: "❌ Rechazar", Data: pressOfferReject, Style: "danger"}, open}
		if link.Offer.ExpiresAt.After(time.Now()) {
			extra = "\n⏰ Caduca " + when(link.Offer.ExpiresAt, time.Now())
		}
		extra += covers(*link.Offer)
	}
	text := title + "\n" + bold(personOf(link.Chat)) + "\n" + b.about(n, link.Chat) + extra
	if link.Notice != "" {
		text += "\n\n" + telegram.Escape(link.Notice)
	}
	return panel{text: text + "\n\n<i>" + hint + "</i>", keys: talkWith(link.Chat, first)}
}

// settledPanel is an offer with nothing left to do here.
func (b *botState) settledPanel(n int, link inbox.Link, icon string, offer wallapop.Offer, outcome string) panel {
	return panel{
		text: icon + " Oferta de <b>" + telegram.Escape(euros(offer.Amount)) + "</b> de " + bold(personOf(link.Chat)) +
			"\n" + b.about(n, link.Chat) + "\n\n" + outcome,
		keys: talkKeys(link.Chat),
	}
}

func talkWith(chat wallapop.Conversation, first []telegram.Button) *telegram.Keyboard {
	keys := talkKeys(chat)
	keys.Rows = append([][]telegram.Button{first}, keys.Rows...)
	return keys
}

// onOffer reads the offer again before each step: the button may be days old.
func (b *botState) onOffer(ctx context.Context, n int, link inbox.Link, verb string) (string, error) {
	switch verb {
	case pressOfferShow, pressOfferReject, pressRejectYes:
	default:
		return "", nil
	}
	if link.Offer == nil {
		return "Esa oferta ya está resuelta", nil
	}
	if verb == pressOfferShow {
		b.redraw(ctx, b.offerPanel(n, link), link)
		return "", nil
	}

	// A stop does not cut a rejection halfway.
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	shown := *link.Offer
	shop, err := b.shop(call, n)
	if err != nil {
		b.log.Error("could not read an offer", "err", err)
		return "No he podido leer la oferta, prueba otra vez", nil
	}
	offer, err := shop.Offer(call, shown.ID)
	switch {
	case errors.Is(err, wallapop.ErrNotFound):
		link.Offer = nil
		b.redraw(ctx, b.settledPanel(n, link, "💶", shown, "Ya no está."), link)
		return "La oferta ya no está", nil
	case err != nil:
		b.log.Error("could not read an offer", "err", err)
		return "No he podido leer la oferta, prueba otra vez", nil
	case !sameOffer(shown, offer):
		link.Offer = nil
		b.redraw(ctx, b.offerPanel(n, link), link)
		return "La oferta ha cambiado, mírala en Wallapop", nil
	case offer.Status != wallapop.OfferPending:
		link.Offer = nil
		state, known := offerStates[offer.Status]
		if !known {
			state = offer.Status
		}
		b.redraw(ctx, b.settledPanel(n, link, "💶", offer, "Está "+telegram.Escape(state)+"."), link)
		return "La oferta ya no está pendiente", nil
	case verb == pressOfferReject:
		b.redraw(ctx, b.confirmReject(n, link), link)
		return "", nil
	}

	if err := shop.RejectOffer(call, offer.ID); err != nil {
		b.log.Error("could not reject an offer", "err", err)
		p := b.offerPanel(n, link)
		p.text = "⚠️ <b>No me consta que se haya rechazado:</b> " + reason(err) + ".\n\n" + p.text
		b.redraw(ctx, p, link)
		return "No me consta que se haya rechazado", nil
	}
	link.Offer = nil
	b.redraw(ctx, b.settledPanel(n, link, "❌", offer, "Ha quedado rechazada."), link)
	return "Oferta rechazada", nil
}

func sameOffer(a, b wallapop.Offer) bool {
	return a.ID == b.ID && a.Amount == b.Amount && a.BuyerID == b.BuyerID && a.ItemID == b.ItemID &&
		covers(a) == covers(b)
}

// covers warns that an offer is for more than the listing of its conversation.
func covers(o wallapop.Offer) string {
	switch {
	case o.Items > 1:
		return fmt.Sprintf("\n📦 <b>Es por %d anuncios</b>, no solo por este.", o.Items)
	case o.Bundle:
		return "\n📦 <b>Es por varios anuncios</b>, no solo por este."
	}
	return ""
}

func (b *botState) confirmReject(n int, link inbox.Link) panel {
	return panel{
		text: "¿Rechazar la oferta de <b>" + telegram.Escape(euros(link.Offer.Amount)) + "</b> de " +
			bold(personOf(link.Chat)) + "?\n" + b.about(n, link.Chat) + covers(*link.Offer),
		keys: keyboard([]telegram.Button{
			{Text: "❌ Sí, rechazar", Data: pressRejectYes, Style: "danger"},
			nav("‹ Volver", pressOfferShow),
		}),
	}
}
