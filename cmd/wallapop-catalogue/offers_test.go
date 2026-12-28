package main

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const offerID = "0b2f3c4d-1111-2222-3333-444455556666"

func withOffer(t *testing.T, change func(*wallapop.Offer)) (*desk, shown) {
	t.Helper()
	d := newDesk(t)
	offer := wallapop.Offer{ID: offerID, Status: "pending", Amount: wallapop.Price{Amount: 140.5, Currency: "EUR"}, BuyerID: "b", ItemID: "i", Acceptable: true}
	if change != nil {
		change(&offer)
	}
	d.shops[1].offers = map[string]wallapop.Offer{offerID: offer}
	return d, d.notice(t, 1, inbox.Notice{Kind: inbox.Offer, Chat: talkOf("c"), Messages: []wallapop.ChatMessage{{
		ID: "1", Kind: "delivery_generic", OfferURL: "https://wallapop.com/app/chat/offer/" + offerID,
	}}})
}

func TestAnOfferIsSettledAfterASecondYes(t *testing.T) {
	t.Parallel()
	for label, want := range map[string]string{"Aceptar": "accept", "Rechazar": "reject"} {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			d, m := withOffer(t, nil)
			wants(t, m.text, "Oferta de 140,50 €", "Ana &lt;3", "Desk &amp; lamp", "Cuenta: south")
			ask := d.tap(t, m.id, label)
			wants(t, ask.text, "¿"+label, "140,50 €", "Ana &lt;3", "Desk &amp; lamp")
			if len(d.shops[1].done()) != 0 {
				t.Fatal("it did not wait for the confirmation")
			}
			yes := ask.button(t, "Sí")
			d.press(m.id, yes)
			d.press(m.id, yes)
			d.lanes.Wait()
			if got := d.shops[1].done(); !slices.Equal(got, []string{want + " " + offerID}) {
				t.Errorf("did %v", got)
			}
			after := d.phone.message(m.id)
			wants(t, after.text, "Ha quedado")
			if after.has("Sí") || after.has("Aceptar") || after.has("Rechazar") {
				t.Errorf("the buttons are still there: %+v", after.keys)
			}
		})
	}
}

func TestAnOfferIsReadAgainBeforeActing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*wallapop.Offer)
		toast  string
	}{
		"another amount":       {func(o *wallapop.Offer) { o.Amount.Amount = 14 }, "ha cambiado"},
		"another buyer":        {func(o *wallapop.Offer) { o.BuyerID = "x" }, "ha cambiado"},
		"expired":              {func(o *wallapop.Offer) { o.Status = "expired" }, "ya no está pendiente"},
		"no longer acceptable": {func(o *wallapop.Offer) { o.Acceptable = false }, "solo se puede aceptar en Wallapop"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, m := withOffer(t, nil)
			d.tap(t, m.id, "Aceptar")
			offer := d.shops[1].offers[offerID]
			tc.change(&offer)
			d.shops[1].offers[offerID] = offer
			d.tap(t, m.id, "Sí")
			if got := d.shops[1].done(); len(got) != 0 {
				t.Errorf("did %v", got)
			}
			wants(t, d.phone.toast(), tc.toast)
		})
	}
}

func TestAnOfferThatOnlyTheAppCanAccept(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t, func(o *wallapop.Offer) { o.Acceptable, o.Why = false, "Choose <how>" })
	wants(t, m.text, "Choose &lt;how&gt;")
	if m.has("Aceptar") || !m.has("Rechazar") {
		t.Errorf("the buttons are %+v", m.keys)
	}
	d.press(m.id, prefix+pressAcceptYes)
	d.lanes.Wait()
	if got := d.shops[1].done(); len(got) != 0 {
		t.Errorf("did %v", got)
	}
}

func TestAnOfferThatFails(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t, nil)
	d.shops[1].fail["reject"] = errors.New("answered 500")
	d.tap(t, m.id, "Rechazar")
	failed := d.tap(t, m.id, "Sí")
	wants(t, failed.text, "No me consta", "answered 500")
	back := d.tap(t, m.id, "Volver a mirar")
	if !back.has("Rechazar") {
		t.Errorf("a pending offer cannot be tried again: %+v", back.keys)
	}
}

func TestAnOfferThatCannotBeReadIsStillTold(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	d.shops[0].fail["offer"] = errors.New("answered 500")
	d.shops[0].offers = map[string]wallapop.Offer{offerID: {ID: offerID, Status: "pending", Amount: wallapop.Price{Amount: 9}}}
	m := d.notice(t, 0, inbox.Notice{Kind: inbox.Offer, Chat: talkOf("c"), Messages: []wallapop.ChatMessage{{OfferURL: "x/chat/offer/" + offerID}}})
	wants(t, m.text, "No la he podido leer")
	delete(d.shops[0].fail, "offer")
	if got := d.tap(t, m.id, "Volver a mirar").text; !strings.Contains(got, "Oferta de 9 €") {
		t.Errorf("reads %q", got)
	}
}
