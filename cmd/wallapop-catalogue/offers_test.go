package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const (
	offerID   = "0b2f3c4d-1111-2222-3333-444455556666"
	offerText = "Ana <3 ha hecho una oferta de 90,00€."
	offerLink = "https://wallapop.com/app/chat/offer/" + offerID
)

func openOffer() wallapop.Offer {
	return wallapop.Offer{ID: offerID, Price: wallapop.Price{Amount: 90, Currency: "EUR"}, Asking: wallapop.Price{Amount: 160, Currency: "EUR"},
		Items: 1, Status: "Pendiente de respuesta", Accept: true, Decline: true, Counter: true}
}

func (d *desk) offerSays(t *testing.T, text string) {
	t.Helper()
	d.offerNotice(t, talkOf("c"), wallapop.ChatMessage{ID: "1", Kind: "delivery_generic", Text: text, OfferURL: offerLink})
}

func (d *desk) offerNotice(t *testing.T, chat wallapop.Conversation, m wallapop.ChatMessage) {
	t.Helper()
	if told, err := d.tell(t.Context(), 1, inbox.Notice{Kind: inbox.Offer, Chat: chat, Messages: []wallapop.ChatMessage{m}}); err != nil || told != 1 {
		t.Fatalf("told %d: %v", told, err)
	}
	d.lanes.Wait()
}

func (d *desk) set(change func(*wallapop.Offer)) { d.shops[1].changeOffer(offerID, change) }

func withOffer(t *testing.T) (*desk, shown) {
	t.Helper()
	d := newDesk(t)
	d.shops[1].offers = map[string]wallapop.Offer{offerID: openOffer()}
	d.offerSays(t, offerText)
	return d, d.phone.last(t)
}

// hit presses a button that may no longer be there.
func (d *desk) hit(message int64, data string) {
	d.press(message, data)
	d.lanes.Wait()
}

func (d *desk) expectDone(t *testing.T, want ...string) {
	t.Helper()
	if got := d.shops[1].done(); !slices.Equal(got, want) {
		t.Errorf("did %q, want %q", got, want)
	}
}

func expectButtons(t *testing.T, m shown, accept, counter, decline bool) {
	t.Helper()
	if m.has("Aceptar") != accept || m.has("Contraofertar") != counter || m.has("Rechazar") != decline || !m.has("Abrir en Wallapop") {
		t.Errorf("the buttons are %+v", m.keys)
	}
}

// proposes goes as far as the question about a counter-offer.
func (d *desk) proposes(t *testing.T, card int64, reply int64, text string) shown {
	t.Helper()
	d.tap(t, card, "Contraofertar")
	ask := d.phone.last(t)
	if !ask.asks {
		t.Fatalf("it did not ask for a price: %+v", ask)
	}
	d.reply(reply, ask.id, text)
	return d.phone.message(card)
}

func TestAnOfferShowsWhatCanBeDone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change                    func(*wallapop.Offer)
		text                      string
		want                      []string
		accept, counter, declines bool
	}{
		"to answer": {want: []string{"💶", "90 € de 160 €", "Ana &lt;3", "Desk &amp; lamp", "Cuenta: south", "Ana &lt;3 ha hecho una oferta"},
			accept: true, counter: true, declines: true},
		"only to decline":  {change: func(o *wallapop.Offer) { o.Accept, o.Counter = false, false }, declines: true},
		"asking from chat": {change: func(o *wallapop.Offer) { o.Asking = wallapop.Price{} }, want: []string{"90 € de 160 €"}, accept: true, counter: true, declines: true},
		"several listings": {change: func(o *wallapop.Offer) { o.Items = 3 }, want: []string{"Es por 3 anuncios"}, accept: true, counter: true, declines: true},
		"a buyer's own":    {change: func(o *wallapop.Offer) { o.Accept, o.Decline = false, false }, want: []string{"Wallapop dice: Pendiente de respuesta"}},
		"a status nobody knows": {change: func(o *wallapop.Offer) { o.Accept, o.Decline, o.Counter, o.Status = false, false, false, "<New>" },
			want: []string{"Wallapop dice: &lt;New&gt;"}},
		"accepted by its status": {change: func(o *wallapop.Offer) {
			o.Accept, o.Decline, o.Counter, o.Status = false, false, false, "Oferta aceptada"
		},
			want: []string{"🤝", "iene 24 horas para comprar", "no queda reservado"}},
		"accepted by the chat": {change: func(o *wallapop.Offer) { o.Accept, o.Decline, o.Counter = false, false, false },
			text: "¡Oferta aceptada! El comprador tiene 24h para comprar", want: []string{"🤝", "iene 24 horas para comprar"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t)
			d.shops[1].offers = map[string]wallapop.Offer{offerID: openOffer()}
			if tc.change != nil {
				d.set(tc.change)
			}
			if tc.text == "" {
				tc.text = offerText
			}
			d.offerSays(t, tc.text)
			m := d.phone.last(t)
			wants(t, m.text, tc.want...)
			expectButtons(t, m, tc.accept, tc.counter, tc.declines)
			if raw, _ := json.Marshal(m.keys); !strings.Contains(string(raw), offerLink) {
				t.Errorf("no link to the offer in %s", raw)
			}
			for _, verb := range []string{pressAcceptYes + " forged", pressDeclineYes + " forged", pressCounterYes + " forged 9500"} {
				if canPress(d.shops[1].offers[offerID], strings.Fields(verb)[0]) {
					continue
				}
				d.hit(m.id, verb)
			}
			d.expectDone(t)
		})
	}
}

func TestAnOfferThatCannotBeReadIsStillTold(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mine bool
		fail error
	}{"a failure": {true, errors.New("decoding it")}, "a purchase": {false, nil}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t)
			d.shops[1].offers = map[string]wallapop.Offer{offerID: openOffer()}
			d.shops[1].fail["offer"] = tc.fail
			chat := talkOf("c")
			chat.Mine = tc.mine
			d.offerNotice(t, chat, wallapop.ChatMessage{Text: offerText, OfferURL: offerLink})
			m := d.phone.last(t)
			wants(t, m.text, "Ana &lt;3 ha hecho una oferta de 90,00€.", "Mírala en Wallapop")
			expectButtons(t, m, false, false, false)
			d.hit(m.id, pressAcceptYes+" forged")
			d.expectDone(t)
			d.reply(7, m.id, "hello")
			wants(t, d.phone.message(m.id).text, "ha hecho una oferta", "hello\n✅ Enviado")
		})
	}
}

func TestAnsweringAnOffer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		button, did, toast string
		ask, want          []string
	}{
		"accept": {"Aceptar", "accept " + offerID, "Oferta aceptada",
			[]string{"¿Aceptar", "90 €", "24 horas para comprar", "no queda reservado"}, []string{"🤝", "24 horas para comprar", "La has aceptado"}},
		"decline": {"Rechazar", "decline " + offerID, "Oferta rechazada",
			[]string{"¿Rechazar", "90 €"}, []string{"Wallapop dice: Oferta rechazada", "La has rechazado"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, m := withOffer(t)
			wants(t, d.tap(t, m.id, tc.button).text, append(tc.ask, "Ana &lt;3", "Desk &amp; lamp")...)
			wants(t, d.tap(t, m.id, "Volver").text, "ha hecho una oferta")
			yes := d.tap(t, m.id, tc.button).button(t, "Sí")
			d.expectDone(t)
			d.hit(m.id, yes)
			wants(t, d.phone.toast(), tc.toast)
			d.hit(m.id, yes)
			d.expectDone(t, tc.did)
			after := d.phone.message(m.id)
			wants(t, after.text, tc.want...)
			expectButtons(t, after, false, false, false)

			// The chat then says what the owner already knows.
			d.offerSays(t, "¡Oferta aceptada!")
			d.expectChat(t, 1)
			wants(t, d.phone.message(m.id).text, tc.want...)
		})
	}
}

func TestACounterOffer(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{"95": "95 €", "95,50": "95,50 €", "95 €": "95 €", "160": "160 €"} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			d, m := withOffer(t)
			ask := d.proposes(t, m.id, 7, text)
			wants(t, ask.text, "¿Contraofertar <b>"+want, "Ofrece 90 € y pides 160 €")
			d.expectChat(t, 1, 7)
			d.expectDone(t)
			yes := ask.button(t, "Sí")
			d.press(m.id, yes)
			d.press(m.id, yes)
			d.lanes.Wait()
			d.expectDone(t, "counter "+offerID+" "+want)
			after := d.phone.message(m.id)
			wants(t, after.text, "Has propuesto "+want)
			expectButtons(t, after, false, false, false)
		})
	}
}

func TestAPriceThatCannotBeProposed(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	for i, tc := range []struct{ text, want string }{
		{"a lot <b>", "«a lot &lt;b&gt;» no es un precio"}, {"", "no es un precio"}, {"-95", "no es un precio"}, {"95 o 100", "no es un precio"},
		{"0", "no es más de lo que ya ofrece"}, {"90", "no es más de lo que ya ofrece"}, {"160,01", "es más de lo que pides"}, {"1.200", "es más de lo que pides"},
	} {
		got := d.proposes(t, m.id, int64(10+i), tc.text)
		wants(t, got.text, tc.want, "No he enviado nada")
		if got.has("Sí") {
			t.Errorf("%q can be sent", tc.text)
		}
		wants(t, d.tap(t, m.id, "Otra cantidad").text, "ha hecho una oferta")
		d.tap(t, m.id, "Cancelar")
	}
	// Nor does a forged button.
	for _, amount := range []string{" 20000", " 9000", " x", ""} {
		yes := d.proposes(t, m.id, 30, "95").button(t, "Sí")
		d.hit(m.id, yes[:strings.LastIndexByte(yes, ' ')]+amount)
		wants(t, d.phone.message(m.id).text, "No he enviado nada")
		d.tap(t, m.id, "Volver")
	}
	d.expectDone(t)
}

func TestAnOfferIsReadAgainBeforeAnswering(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*wallapop.Offer)
		fail   error
		toast  string
		stays  bool
	}{
		"another price":    {change: func(o *wallapop.Offer) { o.Price.Amount = 80 }, toast: "ha cambiado", stays: true},
		"more listings":    {change: func(o *wallapop.Offer) { o.Items = 3 }, toast: "ha cambiado", stays: true},
		"another listing":  {change: func(o *wallapop.Offer) { o.Listings = "other" }, toast: "ha cambiado", stays: true},
		"no longer theirs": {change: func(o *wallapop.Offer) { o.Accept, o.Decline, o.Counter = false, false, false }, toast: "ya no espera"},
		"expired": {change: func(o *wallapop.Offer) {
			*o = wallapop.Offer{ID: o.ID, Price: o.Price, Items: 1, Status: "Oferta caducada"}
		}, toast: "ya no espera"},
		"withdrawn": {fail: wallapop.ErrNotFound, toast: "ya no está"},
		"a failure": {fail: errors.New("answered 500"), toast: "prueba otra vez", stays: true},
	} {
		for _, button := range []string{"Aceptar", "Rechazar", "Contraofertar"} {
			t.Run(name+" "+button, func(t *testing.T) {
				t.Parallel()
				d, m := withOffer(t)
				var yes string
				if button == "Contraofertar" {
					yes = d.proposes(t, m.id, 7, "95").button(t, "Sí")
				} else {
					yes = d.tap(t, m.id, button).button(t, "Sí")
				}
				if tc.change != nil {
					d.set(tc.change)
				}
				d.shops[1].fail["offer"] = tc.fail
				d.hit(m.id, yes)
				wants(t, d.phone.toast(), tc.toast)
				d.expectDone(t)
				if after := d.phone.message(m.id); tc.fail == nil {
					expectButtons(t, after, tc.stays, tc.stays, tc.stays)
				}
				// The old question does not work with the new price.
				d.shops[1].fail["offer"] = nil
				if tc.change != nil {
					d.hit(m.id, yes)
					d.expectDone(t)
				}
			})
		}
	}
}

func TestAnAnswerThatFails(t *testing.T) {
	t.Parallel()
	doubt := fmt.Errorf("%w: answered 502", wallapop.ErrOutcomeUnknown)
	for name, tc := range map[string]struct {
		fail        error
		lands, deaf bool
		unread      bool
		want        string
		again       bool
	}{
		"refused":                  {fail: errors.New("answered <409>"), want: "Wallapop no lo ha hecho:</b> answered &lt;409&gt;", again: true},
		"refused and unread":       {fail: errors.New("answered 409"), unread: true, want: "Wallapop no lo ha hecho", again: true},
		"in doubt":                 {fail: doubt, want: "No sé si Wallapop ha recibido tu respuesta"},
		"in doubt and unread":      {fail: doubt, unread: true, want: "No sé si Wallapop ha recibido tu respuesta"},
		"done but not shown":       {deaf: true, want: "Wallapop no muestra lo que le he pedido"},
		"done but unread":          {unread: true, want: "no he podido ver cómo ha quedado"},
		"in doubt and it was done": {fail: doubt, lands: true, want: "La has rechazado"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, m := withOffer(t)
			s := d.shops[1]
			s.fail["decline"], s.lands, s.deaf = tc.fail, tc.lands, tc.deaf
			if tc.unread {
				s.onAnswer = func() { s.fail["offer"] = errors.New("answered 500") }
			}
			yes := d.tap(t, m.id, "Rechazar").button(t, "Sí")
			d.hit(m.id, yes)
			after := d.phone.message(m.id)
			wants(t, after.text, tc.want)
			expectButtons(t, after, tc.again, tc.again, tc.again)
			d.expectDone(t, "decline "+offerID)
			s.onAnswer = nil
			delete(s.fail, "offer")
			if tc.again {
				delete(s.fail, "decline")
				d.tap(t, m.id, "Rechazar")
				wants(t, d.tap(t, m.id, "Sí").text, "La has rechazado")
				return
			}
			d.hit(m.id, yes)
			d.tellPending(t.Context())
			d.lanes.Wait()
			d.expectDone(t, "decline "+offerID)
		})
	}
}

// An accepted offer in doubt is only taken for accepted when Wallapop says so.
func TestAnAcceptanceInDoubt(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	d.shops[1].fail["accept"], d.shops[1].lands = wallapop.ErrOutcomeUnknown, true
	d.tap(t, m.id, "Aceptar")
	after := d.tap(t, m.id, "Sí")
	wants(t, after.text, "No sé si Wallapop", "Wallapop dice: Pendiente de compra")
	d.offerSays(t, "¡Oferta aceptada! El comprador tiene 24h")
	wants(t, d.phone.last(t).text, "🤝")
	d.expectChat(t, 1)
}

func TestAnAnswerCutShortByAStop(t *testing.T) {
	t.Parallel()
	dir, p := t.TempDir(), &phone{}
	d := openDesk(t, dir, p)
	d.shops[1].offers = map[string]wallapop.Offer{offerID: openOffer()}
	d.offerSays(t, offerText)
	m := p.last(t)
	yes := d.tap(t, m.id, "Aceptar").button(t, "Sí")
	var saved []byte
	d.shops[1].onAnswer = func() { saved, _ = os.ReadFile(filepath.Join(dir, "chat.json")) }
	d.hit(m.id, yes)
	d.expectDone(t, "accept "+offerID)
	if err := os.WriteFile(filepath.Join(dir, "chat.json"), saved, 0o600); err != nil {
		t.Fatal(err)
	}

	d = openDesk(t, dir, p)
	d.shops[1].offers = map[string]wallapop.Offer{offerID: openOffer()}
	d.settleUnfinished()
	p.set(func(p *phone) { p.status = http.StatusBadGateway })
	d.tellPending(t.Context())
	d.lanes.Wait()
	p.set(func(p *phone) { p.status = 0 })
	d.hit(m.id, yes)
	for range 2 {
		d.tellPending(t.Context())
		d.lanes.Wait()
	}
	told := p.last(t)
	wants(t, told.text, "Me he reiniciado mientras contestaba", "Compruébalo en Wallapop")
	expectButtons(t, told, false, false, false)
	d.expectChat(t, 1)
	d.hit(told.id, yes)
	d.expectDone(t)
}

func TestAnAnswerThatCannotBeSavedIsNotSent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := openDesk(t, dir, &phone{})
	d.shops[1].offers = map[string]wallapop.Offer{offerID: openOffer()}
	d.offerSays(t, offerText)
	m := d.phone.last(t)
	yes := d.tap(t, m.id, "Aceptar").button(t, "Sí")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	d.hit(m.id, yes)
	wants(t, d.phone.toast(), "No lo puedo guardar")
	d.expectDone(t)
}

func TestAnAnswerIsToldOnceTelegramIsBack(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	yes := d.tap(t, m.id, "Aceptar").button(t, "Sí")
	d.phone.set(func(p *phone) { p.status = http.StatusBadGateway })
	d.hit(m.id, yes)
	d.phone.set(func(p *phone) { p.status = 0 })
	d.hit(m.id, yes)
	d.tellPending(t.Context())
	d.lanes.Wait()
	wants(t, d.phone.last(t).text, "La has aceptado")
	d.expectChat(t, 1)
	d.expectDone(t, "accept "+offerID)
}

func TestAnOfferKeepsOneCard(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	yes := d.tap(t, m.id, "Aceptar").button(t, "Sí")
	echo := wallapop.ChatMessage{Mine: true, Text: "Has hecho una contraoferta de 100,00€.", OfferURL: offerLink}
	d.set(func(o *wallapop.Offer) { o.Price.Amount, o.Accept, o.Decline, o.Counter = 100, false, false, false })
	d.offerNotice(t, talkOf("c"), echo)
	quiet := d.phone.message(m.id)
	wants(t, quiet.text, "100 € de 160 €")
	expectButtons(t, quiet, false, false, false)
	d.expectChat(t, 1)

	d.reply(7, m.id, "deal?")
	old := d.phone.message(m.id)
	d.set(func(o *wallapop.Offer) { o.Price.Amount, o.Accept, o.Decline = 95, true, true })
	d.offerSays(t, "Ana <3 ha hecho una contraoferta de 95,00€.")
	loud := d.phone.last(t)
	if loud.id == old.id {
		t.Error("a new price did not ring")
	}
	wants(t, loud.text, "95 € de 160 €", "deal?\n✅ Enviado")
	expectButtons(t, loud, true, false, true)
	d.expectChat(t, 1, 7)
	// A question about the price before may still be on the phone.
	d.hit(old.id, yes)
	wants(t, d.phone.toast(), "ya no vale")
	d.expectDone(t, "send c: deal?")

	d.set(func(o *wallapop.Offer) {
		*o = wallapop.Offer{ID: o.ID, Price: o.Price, Items: 1, Status: "Oferta caducada"}
	})
	d.offerSays(t, "La oferta ha caducado")
	wants(t, d.phone.message(loud.id).text, "Wallapop dice: Oferta caducada")
	d.expectChat(t, 1, 7)
}

func TestAnOfferWithNoRoomForItsAnswers(t *testing.T) {
	t.Parallel()
	d, old := withOffer(t)
	d.shops[1].fail["send"] = errors.New("boom")
	d.reply(7, old.id, strings.Repeat("x", 3300))
	old = d.phone.last(t)
	d.set(func(o *wallapop.Offer) { o.Price.Amount = 95 })
	d.offerSays(t, strings.Repeat("y", 1500))
	m := d.phone.last(t)
	wants(t, m.text, "95 € de 160 €", "yyy")
	expectButtons(t, m, true, true, true)
	left := d.phone.message(old.id)
	wants(t, left.text, "xxx")
	expectButtons(t, left, false, false, false)
	if m.id == old.id || !left.has("Enviar ahora") {
		t.Errorf("the offer is in %d and the answer in %d with %+v", m.id, old.id, left.keys)
	}
	if card, _ := d.book.Offer("south", offerID); card.Message != m.id {
		t.Errorf("the offer is in %d, want %d", card.Message, m.id)
	}
	d.expectChat(t, 2, 7)
}

func TestWhatIsNotNewsAboutAnUnknownOffer(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	d.shops[1].offers = map[string]wallapop.Offer{offerID: openOffer()}
	d.offerNotice(t, talkOf("c"), wallapop.ChatMessage{Mine: true, Text: "Has hecho una contraoferta", OfferURL: offerLink})
	d.set(func(o *wallapop.Offer) { *o = wallapop.Offer{ID: o.ID, Price: o.Price, Status: "Oferta caducada"} })
	d.offerSays(t, "La oferta ha caducado")
	d.expectChat(t, 0)
}

// question goes as far as what asks for a yes, and answers the button.
func (d *desk) question(t *testing.T, card int64, button string) string {
	t.Helper()
	if button == "Contraofertar" {
		return d.proposes(t, card, 7, "95").button(t, "Sí")
	}
	return d.tap(t, card, button).button(t, "Sí")
}

func TestAQuestionIsAnsweredOnce(t *testing.T) {
	t.Parallel()
	for button, did := range map[string]string{
		"Aceptar": "accept " + offerID, "Rechazar": "decline " + offerID, "Contraofertar": "counter " + offerID + " 95 €",
	} {
		t.Run(button, func(t *testing.T) {
			t.Parallel()
			d, m := withOffer(t)
			for _, verb := range []string{"accept", "decline", "counter"} {
				d.shops[1].fail[verb] = errors.New("answered 409")
			}
			first := d.question(t, m.id, button)
			d.tap(t, m.id, "Volver")
			d.question(t, m.id, button)
			d.hit(m.id, first)
			wants(t, d.phone.toast(), "ya no vale")
			d.expectDone(t)
			second := d.question(t, m.id, button)
			d.press(m.id, second)
			d.press(m.id, second)
			d.lanes.Wait()
			d.expectDone(t, did)
			wants(t, d.phone.toast(), "ya no vale")
			after := d.phone.message(m.id)
			wants(t, after.text, "Wallapop no lo ha hecho")
			expectButtons(t, after, true, true, true)
			d.hit(m.id, d.question(t, m.id, button))
			d.expectDone(t, did, did)
		})
	}
}

func TestAQuestionOutlivesARestartButNotItsAnswer(t *testing.T) {
	t.Parallel()
	dir, p := t.TempDir(), &phone{}
	d := openDesk(t, dir, p)
	d.shops[1].offers = map[string]wallapop.Offer{offerID: openOffer()}
	d.offerSays(t, offerText)
	m := p.last(t)
	yes := d.question(t, m.id, "Rechazar")
	for i, want := range [][]string{{"decline " + offerID}, nil} {
		d = openDesk(t, dir, p)
		d.shops[1].offers = map[string]wallapop.Offer{offerID: openOffer()}
		d.shops[1].fail["decline"] = errors.New("answered 409")
		d.settleUnfinished()
		d.hit(m.id, yes)
		if got := d.shops[1].done(); !slices.Equal(got, want) {
			t.Errorf("start %d did %q, want %q", i, got, want)
		}
	}
}

func TestAnAnswerUnderWayIsShown(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	var during shown
	d.shops[1].onAnswer = func() { during = d.phone.message(m.id) }
	d.hit(m.id, d.question(t, m.id, "Aceptar"))
	wants(t, during.text, "Enviando…")
	expectButtons(t, during, false, false, false)
	if during.has("Sí") {
		t.Errorf("it can still be pressed: %+v", during.keys)
	}
}

const otherOffer = "ffffffff-1111-2222-3333-444455556666"

func TestANewPriceRings(t *testing.T) {
	t.Parallel()
	dearer := func(o *wallapop.Offer) { o.Price.Amount = 120 }
	for name, seen := range map[string]func(*testing.T, *desk){
		"unseen":            func(*testing.T, *desk) {},
		"seen by a recheck": func(t *testing.T, d *desk) { d.recheckOffers(t.Context(), 1, "c", "") },
		"with an offer beside it": func(t *testing.T, d *desk) {
			d.offerNotice(t, talkOf("c"), wallapop.ChatMessage{ID: "8", Text: "other", OfferURL: "https://wallapop.com/app/chat/offer/" + otherOffer})
		},
		"seen while telegram is down": func(t *testing.T, d *desk) {
			d.phone.set(func(p *phone) { p.status = http.StatusBadGateway })
			d.recheckOffers(t.Context(), 1, "c", "")
			d.phone.set(func(p *phone) { p.status = 0 })
		},
		"seen by a press": func(t *testing.T, d *desk) {
			card, _ := d.book.Offer("south", offerID)
			d.hit(card.Message, pressAccept)
		},
		"without actions": func(_ *testing.T, d *desk) {
			d.set(func(o *wallapop.Offer) { o.Accept, o.Decline, o.Counter = false, false, false })
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, m := withOffer(t)
			other := openOffer()
			other.ID = otherOffer
			d.shops[1].changeOffer(otherOffer, func(o *wallapop.Offer) { *o = other })
			d.set(dearer)
			seen(t, d)
			d.offerSays(t, "Ana <3 now says 120")
			card, _ := d.book.Offer("south", offerID)
			if card.Message == m.id {
				t.Fatal("it did not ring")
			}
			wants(t, d.phone.message(card.Message).text, "120 € de 160 €", "Ana &lt;3 now says 120")

			d.offerSays(t, "again")
			if again, _ := d.book.Offer("south", offerID); again.Message != card.Message {
				t.Error("the same price rang twice")
			}
		})
	}
}

func TestTheOwnersPriceDoesNotRing(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	d.hit(m.id, d.question(t, m.id, "Contraofertar"))
	d.offerNotice(t, talkOf("c"), wallapop.ChatMessage{Mine: true, Text: "Has hecho una contraoferta", OfferURL: offerLink})
	d.offerSays(t, "Ana <3 is thinking")
	wants(t, d.phone.message(m.id).text, "Has propuesto 95 €")
	d.offerSays(t, "¡Oferta aceptada!")
	if card, _ := d.book.Offer("south", offerID); card.Message == m.id || !card.Deal.Accepted {
		t.Errorf("the acceptance did not ring: %+v", card.Deal)
	}
}

func TestNewsWithoutChangeKeepAnOpenQuestion(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	d.question(t, m.id, "Rechazar")
	d.offerSays(t, "Ana <3 is waiting")
	d.recheckOffers(t.Context(), 1, "c", "")
	d.tellPending(t.Context())
	d.lanes.Wait()
	d.tap(t, m.id, "Sí")
	d.expectDone(t, "decline "+offerID)
}

func TestAQuietChangeIsShownOnceTelegramIsBack(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	d.set(func(o *wallapop.Offer) { o.Price.Amount = 120 })
	d.phone.set(func(p *phone) { p.frozen = true })
	d.recheckOffers(t.Context(), 1, "c", "")
	d.phone.set(func(p *phone) { p.frozen = false })
	wants(t, d.phone.message(m.id).text, "90 € de 160 €")
	d.tellPending(t.Context())
	d.lanes.Wait()
	wants(t, d.phone.message(m.id).text, "120 € de 160 €")
	d.expectChat(t, 1)
}

func TestAQuietChangeDoesNotBringBackADeletedCard(t *testing.T) {
	t.Parallel()
	d, _ := withOffer(t)
	d.phone.set(func(p *phone) { p.chat[0].gone = true })
	d.set(func(o *wallapop.Offer) { o.Price.Amount = 120 })
	d.recheckOffers(t.Context(), 1, "c", "")
	d.tellPending(t.Context())
	d.lanes.Wait()
	d.expectChat(t, 0)
	d.offerSays(t, "now 120")
	wants(t, d.phone.last(t).text, "120 € de 160 €")
}

func TestAnAcceptanceAtAnotherPrice(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]error{"done": nil, "in doubt": wallapop.ErrOutcomeUnknown} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, m := withOffer(t)
			yes := d.question(t, m.id, "Aceptar")
			d.shops[1].fail["accept"], d.shops[1].lands = fail, true
			d.shops[1].onAnswer = func() { d.set(func(o *wallapop.Offer) { o.Price.Amount = 50 }) }
			d.hit(m.id, yes)
			wants(t, d.phone.message(m.id).text, "has dicho que sí a 90 € y Wallapop muestra 50 €", "Compruébalo en Wallapop")
			d.expectDone(t, "accept "+offerID)
		})
	}
}

func TestAnUnreadOfferGetsItsButtonsLater(t *testing.T) {
	t.Parallel()
	for name, retry := range map[string]func(*testing.T, *desk){
		"by itself":         func(t *testing.T, d *desk) { d.tellPending(t.Context()) },
		"with other news":   func(t *testing.T, d *desk) { d.recheckOffers(t.Context(), 1, "c", "") },
		"with its own news": func(t *testing.T, d *desk) { d.offerSays(t, offerText) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t)
			d.shops[1].offers = map[string]wallapop.Offer{offerID: openOffer()}
			d.shops[1].fail["offer"] = errors.New("answered 500")
			d.offerSays(t, offerText)
			for range 2 {
				d.tellPending(t.Context())
				d.lanes.Wait()
			}
			m := d.phone.last(t)
			wants(t, m.text, "ha hecho una oferta", "Mírala en Wallapop")
			expectButtons(t, m, false, false, false)
			delete(d.shops[1].fail, "offer")
			retry(t, d)
			d.lanes.Wait()
			m = d.phone.last(t)
			wants(t, m.text, "90 € de 160 €", "ha hecho una oferta")
			expectButtons(t, m, true, true, true)
			d.expectChat(t, 1)
		})
	}
}

func TestAFailedReadKeepsHowAnAnswerWent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fail    error
		price   float64
		want    string
		buttons bool
	}{
		"done":                   {price: 90, want: "La has aceptado"},
		"in doubt":               {fail: wallapop.ErrOutcomeUnknown, price: 90, want: "No sé si Wallapop"},
		"in doubt, dearer since": {fail: wallapop.ErrOutcomeUnknown, price: 120, want: "120 € de 160 €", buttons: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, m := withOffer(t)
			d.shops[1].fail["accept"] = tc.fail
			d.hit(m.id, d.question(t, m.id, "Aceptar"))
			d.shops[1].fail["offer"] = errors.New("answered 500")
			d.set(func(o *wallapop.Offer) { o.Price.Amount = tc.price })
			d.offerSays(t, "news")
			if !tc.buttons {
				wants(t, d.phone.last(t).text, "news", tc.want)
			}
			delete(d.shops[1].fail, "offer")
			d.tellPending(t.Context())
			d.lanes.Wait()
			after := d.phone.last(t)
			wants(t, after.text, tc.want)
			expectButtons(t, after, tc.buttons, tc.buttons, tc.buttons)
			d.expectChat(t, 1)
		})
	}
}

func TestAnUnreadOfferIsNotTriedForever(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	d.offerSays(t, offerText)
	for range unreadTries + 5 {
		d.tellPending(t.Context())
		d.lanes.Wait()
	}
	if card, _ := d.book.Offer("south", offerID); card.Deal.Tries != unreadTries {
		t.Errorf("it was tried %d times", card.Deal.Tries)
	}
	d.expectChat(t, 1)
}

// slowShop holds the reading of an offer until it is told to go on.
type slowShop struct {
	*fakeShop
	in, hold chan struct{}
}

func (s slowShop) Offer(ctx context.Context, id string) (wallapop.Offer, error) {
	close(s.in)
	<-s.hold
	return s.fakeShop.Offer(ctx, id)
}

func TestAnAccountDoesNotWaitForTheOther(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	notice := inbox.Notice{Kind: inbox.Offer, Chat: talkOf("c"), Messages: []wallapop.ChatMessage{{Text: offerText, OfferURL: offerLink}}}
	for n, s := range d.shops {
		s.offers = map[string]wallapop.Offer{offerID: openOffer()}
		s.fail["offer"] = errors.New("answered 500")
		if _, err := d.tell(t.Context(), n, notice); err != nil {
			t.Fatal(err)
		}
		d.lanes.Wait()
		delete(s.fail, "offer")
	}
	slow := slowShop{d.shops[1], make(chan struct{}), make(chan struct{})}
	d.open = func(_ context.Context, n int) (shop, error) {
		if n == 1 {
			return slow, nil
		}
		return d.shops[n], nil
	}
	card, _ := d.book.Offer("north", offerID)
	d.lanes.Do(laneOffers(1), func() { d.tellDeals(t.Context(), 1) })
	<-slow.in
	d.tellPending(t.Context())
	screen := func() string { return d.phone.message(card.Message).text }
	eventually(t, screen, "90 € de 160 €")
	d.press(card.Message, pressAccept)
	eventually(t, screen, "¿Aceptar")
	close(slow.hold)
	d.lanes.Wait()
}

func pendingPurchase() wallapop.Purchase {
	return wallapop.Purchase{ID: "purchase-1", Status: "pending", Amount: wallapop.Price{Amount: 100, Currency: "EUR"}, BuyerID: "b", ItemID: "i", Items: 1}
}

func TestAPaidSale(t *testing.T) {
	t.Parallel()
	deadline := time.Now().Add(50 * time.Hour)
	with := func(change func(*wallapop.Purchase)) wallapop.Purchase {
		p := pendingPurchase()
		p.ID = "other"
		change(&p)
		return p
	}
	for name, tc := range map[string]struct {
		purchases []wallapop.Purchase
		fail      error
		paid      bool
		want      []string
	}{
		"pending":          {purchases: []wallapop.Purchase{pendingPurchase()}, paid: true},
		"with a deadline":  {purchases: []wallapop.Purchase{with(func(p *wallapop.Purchase) { p.ExpiresAt = deadline })}, paid: true, want: []string{"antes del " + deadline.Format("02/01 15:04")}},
		"several listings": {purchases: []wallapop.Purchase{with(func(p *wallapop.Purchase) { p.Items = 2 })}, paid: true, want: []string{"Es por 2 anuncios"}},
		"a bundle":         {purchases: []wallapop.Purchase{with(func(p *wallapop.Purchase) { p.Bundle = true })}, paid: true, want: []string{"Es por varios anuncios"}},
		"one among others": {purchases: []wallapop.Purchase{pendingPurchase(), with(func(p *wallapop.Purchase) { p.Status = "expired" })}, paid: true},
		"none":             {},
		"two alike":        {purchases: []wallapop.Purchase{pendingPurchase(), with(func(*wallapop.Purchase) {})}},
		"another buyer":    {purchases: []wallapop.Purchase{with(func(p *wallapop.Purchase) { p.BuyerID = "x" })}},
		"another listing":  {purchases: []wallapop.Purchase{with(func(p *wallapop.Purchase) { p.ItemID = "x" })}},
		"a failure":        {purchases: []wallapop.Purchase{pendingPurchase()}, fail: errors.New("answered 500")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t)
			d.shops[1].purchases, d.shops[1].fail["purchases"] = tc.purchases, tc.fail
			m := d.notice(t, 1, inbox.Notice{Kind: inbox.Sale, Chat: talkOf("c"), Messages: texts("¡Has hecho una venta!")})
			wants(t, m.text, append(tc.want, "Ana &lt;3", "Cuenta: south", "¡Has hecho una venta!")...)
			if tc.paid {
				wants(t, m.text, "🛒 <b>Venta de 100 €</b>, ya está pagada", "Elige el método de envío en Wallapop")
				expectButtons(t, m, false, false, false)
			} else if strings.Contains(m.text, "pagada") {
				t.Errorf("it reads as paid:\n%s", m.text)
			}
		})
	}
}

func TestASaleSettlesItsOffer(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	sale := inbox.Notice{Kind: inbox.Sale, Chat: talkOf("c"), Messages: texts("Has hecho una venta")}
	d.notice(t, 1, sale)
	expectButtons(t, d.phone.message(m.id), true, true, true)
	d.set(func(o *wallapop.Offer) {
		*o = wallapop.Offer{ID: o.ID, Price: o.Price, Items: 1, Status: "Oferta canjeada"}
	})
	d.notice(t, 1, sale)
	after := d.phone.message(m.id)
	wants(t, after.text, "Wallapop dice: Oferta canjeada")
	expectButtons(t, after, false, false, false)
}

func TestAMessageLeavesTheOfferCardAlone(t *testing.T) {
	t.Parallel()
	d, offer := withOffer(t)
	for _, text := range []string{"hi", "well?"} {
		d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts(text)})
	}
	expectButtons(t, d.phone.message(offer.id), true, true, true)
	d.expectChat(t, 2)
}

func TestTheOffersOfTheVersionBefore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	raw, err := os.ReadFile(filepath.Join("testdata", "chat_2026.12.28.2.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "chat.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	p := &phone{chat: []shown{{id: 1000, text: "old offer"}, {id: 1001, text: "settled"}, {id: 1002, text: "talk"}}}
	d := openDesk(t, dir, p)
	d.shops[1].offers = map[string]wallapop.Offer{offerID: openOffer()}
	d.shops[1].purchases = []wallapop.Purchase{pendingPurchase()}
	d.settleUnfinished()
	d.tellPending(t.Context())
	d.lanes.Wait()
	for _, message := range []int64{1000, 1001, 5555} {
		for _, old := range []string{"reject", "reject!", "offer"} {
			d.hit(message, old)
			wants(t, p.toast(), "míralo en Wallapop")
		}
	}
	d.expectDone(t)
	if m := p.message(1000); m.text != "old offer" {
		t.Errorf("the old card is %+v", m)
	}

	d.reply(7, 1000, "hello")
	m := p.message(1000)
	wants(t, m.text, "Una oferta de 140,50€", "hello\n✅ Enviado")
	expectButtons(t, m, false, false, false)
	d.expectDone(t, "send d: hello")
	d.expectChat(t, 3, 7)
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
