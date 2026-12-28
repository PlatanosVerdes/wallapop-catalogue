package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const (
	requestID = "0b2f3c4d-1111-2222-3333-444455556666"
	offerText = "Ana <3 ha hecho una oferta de 140,50€."
	offerLink = "https://wallapop.com/app/chat/offer/another-id"
)

func pendingOffer() wallapop.Offer {
	return wallapop.Offer{ID: requestID, Status: "pending", Amount: wallapop.Price{Amount: 140.5, Currency: "EUR"}, BuyerID: "b", ItemID: "i"}
}

func withOffers(t *testing.T, offers ...wallapop.Offer) (*desk, shown) {
	t.Helper()
	d := newDesk(t)
	d.shops[1].offers = map[string]wallapop.Offer{}
	for _, o := range offers {
		d.shops[1].offers[o.ID] = o
	}
	return d, d.offerNotice(t, talkOf("c"))
}

func (d *desk) offerNotice(t *testing.T, chat wallapop.Conversation) shown {
	t.Helper()
	return d.notice(t, 1, inbox.Notice{Kind: inbox.Offer, Chat: chat, Messages: []wallapop.ChatMessage{
		{ID: "1", Kind: "delivery_generic", Text: offerText, OfferURL: offerLink},
	}})
}

func TestAnOfferIsRejectedAfterASecondYes(t *testing.T) {
	t.Parallel()
	d, m := withOffers(t, pendingOffer())
	wants(t, m.text, "Oferta de 140,50 €", "Ana &lt;3", "Desk &amp; lamp", "Cuenta: south", "Ana &lt;3 ha hecho una oferta de 140,50€.", "Para aceptarla, ábrela en Wallapop")
	if raw, _ := json.Marshal(m.keys); !strings.Contains(string(raw), offerLink) || m.has("Aceptar") {
		t.Errorf("the buttons are %s", raw)
	}
	ask := d.tap(t, m.id, "Rechazar")
	wants(t, ask.text, "¿Rechazar", "140,50 €", "Ana &lt;3", "Desk &amp; lamp")
	wants(t, d.tap(t, m.id, "Volver").text, offerText[7:])
	yes := d.tap(t, m.id, "Rechazar").button(t, "Sí")
	if len(d.shops[1].done()) != 0 {
		t.Fatal("it did not wait for the confirmation")
	}
	d.press(m.id, yes)
	d.press(m.id, yes)
	d.lanes.Wait()
	if got := d.shops[1].done(); !slices.Equal(got, []string{"reject " + requestID}) {
		t.Errorf("did %v", got)
	}
	after := d.phone.message(m.id)
	wants(t, after.text, "Ha quedado rechazada")
	if after.has("Sí") || after.has("Rechazar") {
		t.Errorf("the buttons are still there: %+v", after.keys)
	}
}

func TestOnlyTheOneOfferCanBeRejected(t *testing.T) {
	t.Parallel()
	with := func(change func(*wallapop.Offer)) wallapop.Offer {
		o := pendingOffer()
		o.ID = "other"
		change(&o)
		return o
	}
	same := with(func(*wallapop.Offer) {})
	for name, tc := range map[string]struct {
		offers []wallapop.Offer
		chat   func(*wallapop.Conversation)
		fail   error
		reject bool
	}{
		"one among others": {offers: []wallapop.Offer{pendingOffer(),
			with(func(o *wallapop.Offer) { o.Amount.Amount = 90 })}, reject: true},
		"none":            {},
		"two alike":       {offers: []wallapop.Offer{pendingOffer(), same}},
		"another amount":  {offers: []wallapop.Offer{with(func(o *wallapop.Offer) { o.Amount.Amount = 90 })}},
		"another buyer":   {offers: []wallapop.Offer{with(func(o *wallapop.Offer) { o.BuyerID = "x" })}},
		"another listing": {offers: []wallapop.Offer{with(func(o *wallapop.Offer) { o.ItemID = "x" })}},
		"not pending":     {offers: []wallapop.Offer{with(func(o *wallapop.Offer) { o.Status = "expired" })}},
		"a failure":       {offers: []wallapop.Offer{pendingOffer()}, fail: errors.New("answered 500")},
		"a purchase":      {offers: []wallapop.Offer{pendingOffer()}, chat: func(c *wallapop.Conversation) { c.Mine = false }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, _ := withOffers(t, tc.offers...)
			d.shops[1].fail["offers"] = tc.fail
			chat := talkOf("c")
			if tc.chat != nil {
				tc.chat(&chat)
			}
			m := d.offerNotice(t, chat)
			wants(t, m.text, "140,50", "en Wallapop.")
			if m.has("Rechazar") != tc.reject || !m.has("Abrir en Wallapop") {
				t.Errorf("the buttons are %+v", m.keys)
			}
			if !tc.reject {
				d.press(m.id, pressRejectYes)
				d.lanes.Wait()
				if got := d.shops[1].done(); len(got) != 0 {
					t.Errorf("did %v", got)
				}
			}
		})
	}
}

func TestAnOfferIsReadAgainBeforeActing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*wallapop.Offer)
		fail   error
		toast  string
		stays  bool
	}{
		"another amount":  {change: func(o *wallapop.Offer) { o.Amount.Amount = 14 }, toast: "ha cambiado"},
		"another buyer":   {change: func(o *wallapop.Offer) { o.BuyerID = "x" }, toast: "ha cambiado"},
		"another listing": {change: func(o *wallapop.Offer) { o.ItemID = "x" }, toast: "ha cambiado"},
		"more listings":   {change: func(o *wallapop.Offer) { o.Items = 3 }, toast: "ha cambiado"},
		"another id":      {change: func(o *wallapop.Offer) { o.ID = "x" }, toast: "ha cambiado"},
		"expired":         {change: func(o *wallapop.Offer) { o.Status = "expired" }, toast: "ya no está pendiente"},
		"withdrawn":       {fail: wallapop.ErrNotFound, toast: "ya no está"},
		"a failure":       {fail: errors.New("answered 500"), toast: "prueba otra vez", stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, m := withOffers(t, pendingOffer())
			d.tap(t, m.id, "Rechazar")
			if tc.change != nil {
				offer := pendingOffer()
				tc.change(&offer)
				d.shops[1].offers[requestID] = offer
			}
			d.shops[1].fail["offer"] = tc.fail
			after := d.tap(t, m.id, "Sí")
			if got := d.shops[1].done(); len(got) != 0 {
				t.Errorf("did %v", got)
			}
			wants(t, d.phone.toast(), tc.toast)
			if after.has("rechazar") != tc.stays {
				t.Errorf("the buttons are %+v", after.keys)
			}
		})
	}
}

func TestAnOfferForSeveralListingsSaysSo(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		items  int
		bundle bool
		want   string
	}{
		"one":                       {items: 1},
		"unknown":                   {},
		"several":                   {items: 3, want: "Es por 3 anuncios"},
		"a bundle":                  {items: 2, bundle: true, want: "Es por 2 anuncios"},
		"a bundle without its size": {items: 1, bundle: true, want: "Es por varios anuncios"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			offer := pendingOffer()
			offer.Items, offer.Bundle = tc.items, tc.bundle
			d, m := withOffers(t, offer)
			for _, text := range []string{m.text, d.tap(t, m.id, "Rechazar").text} {
				if tc.want == "" && strings.Contains(text, "Es por") {
					t.Errorf("one listing reads as several:\n%s", text)
				}
				wants(t, text, tc.want)
			}
		})
	}
}

func TestARejectionThatFails(t *testing.T) {
	t.Parallel()
	d, m := withOffers(t, pendingOffer())
	d.shops[1].fail["reject"] = errors.New("answered 500")
	d.tap(t, m.id, "Rechazar")
	failed := d.tap(t, m.id, "Sí")
	wants(t, failed.text, "No me consta que se haya rechazado", "answered 500", "ha hecho una oferta")
	delete(d.shops[1].fail, "reject")
	d.tap(t, m.id, "Rechazar")
	wants(t, d.tap(t, m.id, "Sí").text, "Ha quedado rechazada")
}

func TestARejectionIsToldWhateverTheEditDoes(t *testing.T) {
	t.Parallel()
	d, m := withOffers(t, pendingOffer())
	yes := d.tap(t, m.id, "Rechazar").button(t, "Sí")
	d.phone.set(func(p *phone) { p.refuses = "Ha quedado" })
	d.press(m.id, yes)
	d.lanes.Wait()
	wants(t, d.phone.toast(), "Oferta rechazada")
	d.press(m.id, yes)
	d.lanes.Wait()
	wants(t, d.phone.toast(), "ya está resuelta")
	if got := d.shops[1].done(); len(got) != 1 {
		t.Errorf("did %v", got)
	}
}

func TestAmounts(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]int64{
		"una oferta de 140,00€.":    {14000},
		"una oferta de 1.200,50 €":  {120050},
		"una oferta de 1.200 €":     {120000},
		"una oferta de 12.5 EUR":    {1250},
		"baja de 160 € a 140 €":     {16000, 14000},
		"una oferta por 2 lámparas": nil,
	} {
		if got := centsIn(text); !slices.Equal(got, want) {
			t.Errorf("%q reads %v, want %v", text, got, want)
		}
	}
}

func TestOfferLinks(t *testing.T) {
	t.Parallel()
	for link, want := range map[string]string{
		offerLink:                      offerLink,
		"https://es.wallapop.com/x":    "https://es.wallapop.com/x",
		"":                             chatsURL,
		"wallapop://chat/offer/1":      chatsURL,
		"https://evil.com/chat/offer/": chatsURL,
		"https://notwallapop.com/a":    chatsURL,
	} {
		if got := offerURL(link); got != want {
			t.Errorf("%q opens %q", link, got)
		}
	}
}
