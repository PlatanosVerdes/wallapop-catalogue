package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

func (d *desk) isOn(t *testing.T, n int, which settings.Switch) bool {
	t.Helper()
	chosen, err := d.at(n).Settings.Load()
	if err != nil {
		t.Fatal(err)
	}
	return chosen.On(which)
}

func TestTheSwitchesOfAnAccount(t *testing.T) {
	t.Parallel()
	d, id := openMenu(t)
	d.cfg.Inbox = true
	sess := session.New("a.b.c.d.e")
	sess.Expires = time.Now().Add(23*24*time.Hour + time.Hour)
	if err := d.at(0).Store.Save(sess); err != nil {
		t.Fatal(err)
	}
	if err := reactivate.SaveResult(d.at(1).Dir, reactivate.Result{Error: "x", NeedsHuman: true}); err != nil {
		t.Fatal(err)
	}
	wants(t, d.tap(t, id, "Cuentas").text, "<b>north</b>\n🔑 Sesión: quedan 23 días", "<b>south</b>\n"+signInAgain)

	wants(t, d.tap(t, id, "north").text, "💬 Mensajes: sí\n💶 Ofertas y ventas: sí\n🔄 Renovar anuncios: sí")
	m := d.tap(t, id, "💬 Apagar")
	wants(t, m.text, "💬 Mensajes: no, los ves en la app\n💶 Ofertas y ventas: sí")
	if !m.has("💬 Encender") || d.isOn(t, 0, settings.Messages) || !d.isOn(t, 0, settings.Offers) || !d.isOn(t, 1, settings.Messages) {
		t.Errorf("the panel offers %+v", m.keys)
	}
	d.tap(t, id, "🔄 Apagar")
	wants(t, d.tap(t, id, "‹ Cuentas").text, "🔕 Apagado: mensajes, renovar anuncios")
	wants(t, d.tap(t, id, "‹ Menú").text, "🔕 Apagado: mensajes, renovar anuncios")
	d.tap(t, id, "Cuentas")
	d.tap(t, id, "north")
	if d.tap(t, id, "💬 Encender"); !d.isOn(t, 0, settings.Messages) {
		t.Error("it stayed off")
	}
	north := refOf("north")
	for _, forged := range []string{"set 0 messages off", "set 9", "set x messages off", "set " + north + " other off", "set " + north + " messages maybe", "set all"} {
		d.hit(id, forged)
	}
	if !d.isOn(t, 0, settings.Messages) {
		t.Error("a forged button changed it")
	}
}

func TestDamagedSettingsInThePanel(t *testing.T) {
	t.Parallel()
	d, id := openMenu(t)
	if err := os.WriteFile(filepath.Join(d.at(0).Dir, "settings.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	wants(t, d.tap(t, id, "Cuentas").text, "No puedo leer sus ajustes")
	wants(t, d.tap(t, id, "north").text, "no renuevo hasta que lo guardes")
	m := d.tap(t, id, "Guardar así")
	if strings.Contains(m.text, "No puedo leer") || m.has("Guardar") || !d.isOn(t, 0, settings.Renewals) {
		t.Errorf("it shows %s", m.text)
	}
}

func TestASingleAccountIsNeverNamed(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	d.accounts = only(t, d.botState)
	id, err := d.fresh(t.Context(), "42", 0, d.homePanel(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	seen := d.phone.message(id).text + d.tap(t, id, "Cuentas").text
	for _, kind := range []inbox.Kind{inbox.Message, inbox.Sale} {
		seen += d.notice(t, 0, inbox.Notice{Kind: kind, Chat: talkOf("c"), Messages: texts("hi")}).text
	}
	if strings.Contains(seen, "north") || strings.Contains(seen, "para") {
		t.Errorf("it names the account:\n%s", seen)
	}
}

func TestQuietNews(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	if err := d.at(1).Settings.Set(settings.Offers, false); err != nil {
		t.Fatal(err)
	}
	quiet := func(kind inbox.Kind, m wallapop.ChatMessage) {
		t.Helper()
		if told, err := d.tell(t.Context(), d.at(1), inbox.Notice{Kind: kind, Chat: talkOf("c"), Messages: []wallapop.ChatMessage{m}, Quiet: true}); err != nil || told != 1 {
			t.Fatalf("told %d, %v", told, err)
		}
		d.lanes.Wait()
	}
	other := openOffer()
	other.ID = otherOffer
	d.shops[1].changeOffer(otherOffer, func(o *wallapop.Offer) { *o = other })
	quiet(inbox.Offer, wallapop.ChatMessage{Text: "other", OfferURL: "https://wallapop.com/app/chat/offer/" + otherOffer})
	quiet(inbox.Message, wallapop.ChatMessage{Text: "hi"})
	d.expectChat(t, 1)

	d.set(func(o *wallapop.Offer) { o.Price.Amount = 120 })
	quiet(inbox.Offer, wallapop.ChatMessage{Text: offerText, OfferURL: offerLink})
	wants(t, d.phone.message(m.id).text, "<b>120 €</b>")
	d.offerSays(t, "the same price once on again")
	d.expectChat(t, 1)
	if d.phone.last(t).id != m.id {
		t.Error("it rang")
	}

	// It cannot be edited for a while, and it is not sent anew.
	d.phone.set(func(p *phone) { p.frozen = true })
	d.set(func(o *wallapop.Offer) {
		*o = wallapop.Offer{ID: o.ID, Price: o.Price, Items: 1, Status: "Oferta canjeada"}
	})
	quiet(inbox.Sale, wallapop.ChatMessage{Text: "Has hecho una venta"})
	d.tellPending(t.Context())
	d.lanes.Wait()
	d.phone.set(func(p *phone) { p.frozen = false })
	d.tellPending(t.Context())
	d.lanes.Wait()
	wants(t, d.phone.message(m.id).text, "✅ Comprada")
	d.expectChat(t, 1)
}

func TestAnsweringWorksWithEverythingOff(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	for _, which := range []settings.Switch{settings.Messages, settings.Offers} {
		if err := d.at(1).Settings.Set(which, false); err != nil {
			t.Fatal(err)
		}
	}
	d.reply(7, m.id, "hello")
	wants(t, d.phone.message(m.id).text, "hello\n✅ Enviado")
	d.hit(m.id, d.question(t, m.id, "Aceptar"))
	wants(t, d.phone.message(m.id).text, "🤝 Aceptada")
	d.expectDone(t, "send c: hello", "accept "+offerID)
}

func rowsOf(m shown) []string {
	var rows []string
	for _, row := range m.keys.Rows {
		var labels []string
		for _, b := range row {
			labels = append(labels, b.Text)
		}
		rows = append(rows, strings.Join(labels, " | "))
	}
	return rows
}

func TestTheCardsAreCompact(t *testing.T) {
	t.Parallel()
	const one = "✏️ Responder | 📜 Chat | 🔗 Wallapop"
	d, m := withOffer(t)
	if got := rowsOf(m); !slices.Equal(got, []string{"✅ Aceptar | ❌ Rechazar", "💬 Contraofertar | ✏️ Responder", "📜 Chat | 🔗 Wallapop"}) {
		t.Errorf("an offer has %q", got)
	}
	ask := d.tap(t, m.id, "Contraofertar")
	if got := d.phone.last(t).text; got != "¿Cuánto propones? Entre 90 € y 160 €\nDesk &amp; lamp\nAna &lt;3, para south" {
		t.Errorf("asks %q", got)
	}
	d.reply(7, d.phone.last(t).id, "95")
	d.tap(t, ask.id, "Sí")
	m = d.phone.message(m.id)
	if m.text != "💶 <b>95 €</b> de 160 €\nDesk &amp; lamp\nAna &lt;3, para south\n⏳ Has propuesto 95 €" || !slices.Equal(rowsOf(m), []string{one}) {
		t.Errorf("it shows %q\n%s", rowsOf(m), m.text)
	}
	d.shops[1].fail["send"] = errors.New("boom")
	talk := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	raw, _ := json.Marshal(talk.keys)
	if wants(t, string(raw), itemURL("desk-1")); !slices.Equal(rowsOf(talk), []string{one}) {
		t.Errorf("a message has %q", rowsOf(talk))
	}
	d.reply(8, talk.id, "no")
	if got := rowsOf(d.phone.last(t)); !slices.Equal(got, []string{"🔁 Enviar ahora | ✖️ Descartar", one}) {
		t.Errorf("a failed answer has %q", got)
	}
}

func TestAClosedOfferLeavesWithTheNextNews(t *testing.T) {
	t.Parallel()
	closed := func(o *wallapop.Offer) {
		*o = wallapop.Offer{ID: o.ID, Price: o.Price, Asking: o.Asking, Items: 1, Status: "Oferta caducada"}
	}
	say := func(t *testing.T, d *desk, chat string) {
		d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf(chat), Messages: texts("hi")})
	}
	for name, tc := range map[string]struct {
		before func(*testing.T, *desk, int64)
		news   func(*testing.T, *desk)
		stays  bool
	}{
		"a message": {},
		"another offer": {news: func(t *testing.T, d *desk) {
			other := openOffer()
			other.ID = otherOffer
			d.shops[1].changeOffer(otherOffer, func(o *wallapop.Offer) { *o = other })
			d.offerNotice(t, talkOf("c"), wallapop.ChatMessage{Text: "other", OfferURL: "https://wallapop.com/app/chat/offer/" + otherOffer})
		}},
		"another conversation": {news: func(t *testing.T, d *desk) { say(t, d, "other") }, stays: true},
		"an answer sent":       {before: func(_ *testing.T, d *desk, card int64) { d.reply(7, card, "hello") }},
		"an answer not sent": {before: func(_ *testing.T, d *desk, card int64) {
			d.shops[1].fail["send"] = errors.New("boom")
			d.reply(7, card, "hello")
		}, stays: true},
		"an answer in doubt": {before: func(_ *testing.T, d *desk, card int64) {
			d.shops[1].fail["send"] = wallapop.ErrOutcomeUnknown
			d.reply(7, card, "hello")
		}, stays: true},
		"an answer refused": {before: func(t *testing.T, d *desk, card int64) {
			d.set(func(o *wallapop.Offer) { *o = openOffer() })
			yes := d.question(t, card, "Rechazar")
			d.shops[1].fail["decline"] = errors.New("boom")
			d.shops[1].onAnswer = func() { d.set(closed) }
			d.hit(card, yes)
		}, stays: true},
		"still open":       {before: func(_ *testing.T, d *desk, _ int64) { d.set(func(o *wallapop.Offer) { *o = openOffer() }) }, stays: true},
		"being written to": {before: func(t *testing.T, d *desk, card int64) { d.tap(t, card, "Responder") }, stays: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, m := withOffer(t)
			d.set(closed)
			if tc.before != nil {
				tc.before(t, d, m.id)
			}
			d.offerSays(t, "La oferta ha caducado")
			card, _ := d.book.Offer("south", offerID)
			if d.phone.message(card.Message).gone {
				t.Fatal("its own news removed it")
			}
			if tc.news == nil {
				say(t, d, "c")
			} else {
				tc.news(t, d)
			}
			if d.phone.message(card.Message).gone == tc.stays {
				t.Errorf("the chat is %+v", d.phone.alive())
			}
		})
	}
}

func TestADroppedCardCanStillBeAnswered(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	d.set(func(o *wallapop.Offer) {
		*o = wallapop.Offer{ID: o.ID, Price: o.Price, Items: 1, Status: "Oferta caducada"}
	})
	d.offerSays(t, "La oferta ha caducado")
	d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	d.reply(7, m.id, "hello")
	d.expectDone(t, "send c: hello")
	wants(t, d.phone.last(t).text, "hi", "hello\n✅ Enviado")
	d.expectChat(t, 1, 7)
}

func TestThePassSaysItCannotReadTheSettings(t *testing.T) {
	t.Parallel()
	wants(t, outcome(reactivate.Result{Catalogue: 6, Expired: 1, SettingsLost: true}), "Nada renovado: no puedo leer los ajustes")
	wants(t, outcome(reactivate.Result{Catalogue: 6, LetGo: 3}), "6 anuncios, 💤 3 caducados sin renovar")
}

// offerIn tells an offer of its own in a conversation of somebody else.
func (d *desk) offerIn(t *testing.T, n int, chat, who, item, id string) shown {
	t.Helper()
	talk, offer := talkOf(chat), openOffer()
	talk.With, talk.Item, offer.ID = who, item, id
	if d.shops[n].offers == nil {
		d.shops[n].offers = map[string]wallapop.Offer{}
	}
	d.shops[n].changeOffer(id, func(o *wallapop.Offer) { *o = offer })
	if _, err := d.tell(t.Context(), d.at(n), inbox.Notice{Kind: inbox.Offer, Chat: talk, Messages: []wallapop.ChatMessage{
		{Text: "offer", OfferURL: "https://wallapop.com/app/chat/offer/" + id},
	}}); err != nil {
		t.Fatal(err)
	}
	d.lanes.Wait()
	return d.phone.last(t)
}

func TestTheQuestionsSayWhoTheyAreAbout(t *testing.T) {
	t.Parallel()
	const one, two = "\nTable\nAna, para north", "\nBike\nBea, para south"
	for button, question := range map[string]string{
		"Aceptar":       "¿Aceptar <b>90 €</b>? Tendrá 24 h para comprar",
		"Rechazar":      "¿Rechazar <b>90 €</b>?",
		"Contraofertar": "¿Proponer <b>95 €</b>?",
	} {
		t.Run(button, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t)
			first := d.offerIn(t, 0, "c1", "Ana", "Table", offerID)
			second := d.offerIn(t, 1, "c2", "Bea", "Bike", otherOffer)
			d.question(t, first.id, button)
			if button == "Contraofertar" {
				d.proposes(t, second.id, 8, "95")
			} else {
				d.question(t, second.id, button)
			}
			if got := d.phone.message(first.id).text; got != question+one {
				t.Errorf("the first asks %q", got)
			}
			if got := d.phone.message(second.id).text; got != question+two {
				t.Errorf("the second asks %q", got)
			}
		})
	}

	d := newDesk(t)
	m := d.offerIn(t, 0, "c1", "Ana", "Table", offerID)
	if got := d.proposes(t, m.id, 7, "80").text; got != "⚠️ 80 € no es más de lo que ofrece. No he enviado nada."+one {
		t.Errorf("a low price answers %q", got)
	}
	d.tap(t, m.id, "Volver")
	wants(t, d.proposes(t, m.id, 8, "much").text, "no es un precio. No he enviado nada."+one)
	d.tap(t, m.id, "Volver")
	d.tap(t, m.id, "Responder")
	if got := d.phone.last(t).text; got != "¿Qué le digo a <b>Ana</b>?\nTable" {
		t.Errorf("it asks for the answer with %q", got)
	}
}

func TestAnAnswerApartNamesThePerson(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	card := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	d.shops[1].fail["send"] = errors.New("boom")
	d.reply(7, card.id, strings.Repeat("word ", 800))
	apart := d.phone.last(t)
	wants(t, apart.text, "⚠️ No enviado a <b>Ana &lt;3</b>: ")
	d.shops[1].fail["send"] = wallapop.ErrOutcomeUnknown
	d.tap(t, apart.id, "Enviar")
	wants(t, d.phone.last(t).text, "❓ No sé si le ha llegado a <b>Ana &lt;3</b>, compruébalo")
}

func TestActivatingNamesTheAccount(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	item := wallapop.Item{ID: "x", Title: "Shop"}
	wants(t, d.confirmActivate(d.at(0), item).text, "¿Activar <b>Shop</b> de north?")
	d.accounts = only(t, d.botState)
	wants(t, d.confirmActivate(d.at(0), item).text, "¿Activar <b>Shop</b>?")
}

func said(id string, at time.Time, offer string) wallapop.ChatMessage {
	m := wallapop.ChatMessage{ID: id, Kind: "text", Text: "text " + id, At: at}
	if offer != "" {
		m.Kind, m.OfferURL = "delivery_generic", "https://wallapop.com/app/chat/offer/"+offer
	}
	return m
}

// watched reads an inbox with one conversation, newest first, each time it is called.
func (d *desk) watched(t *testing.T, n int) func(...wallapop.ChatMessage) {
	t.Helper()
	d.cfg.InboxEvery = time.Minute
	w := newWatchers(d.cfg, d.botState).build(d.at(n))
	return func(messages ...wallapop.ChatMessage) {
		t.Helper()
		talk := talkOf("c")
		talk.Messages = messages
		d.shops[n].talks = []wallapop.Conversation{talk}
		if err := w.Round(t.Context()); err != nil {
			t.Fatal(err)
		}
		d.lanes.Wait()
	}
}

func (d *desk) turn(t *testing.T, n int, which settings.Switch, on bool) {
	t.Helper()
	if err := d.at(n).Settings.Set(which, on); err != nil {
		t.Fatal(err)
	}
}

func TestAClockAheadLosesNothing(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	round := d.watched(t, 0)
	old := time.Now().Add(-time.Hour)
	round(said("0", old, ""))
	d.turn(t, 0, settings.Messages, false)
	d.turn(t, 0, settings.Messages, true)
	// The first came long before, and the second just after by a clock half a minute behind.
	round(said("2", time.Now().Add(-30*time.Second), ""), said("1", old.Add(time.Minute), ""), said("0", old, ""))
	d.expectChat(t, 1)
	wants(t, d.phone.last(t).text, "text 2")
}

func TestAPriceThatLandsWhileTurningOnRings(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	round := d.watched(t, 1)
	old := time.Now().Add(-time.Hour)
	round(said("0", old, ""))
	offer := openOffer()
	d.shops[1].offers = map[string]wallapop.Offer{offerID: offer}
	round(said("1", old.Add(time.Minute), offerID))
	first := d.phone.last(t)

	d.turn(t, 1, settings.Offers, false)
	d.turn(t, 1, settings.Offers, true)
	// The notice is from before, but by now Wallapop already shows the price of the next one.
	d.set(func(o *wallapop.Offer) { o.Price.Amount = 110 })
	round(said("2", old.Add(2*time.Minute), offerID))
	if d.phone.last(t).id != first.id {
		t.Fatal("what came while off rang")
	}
	round(said("3", time.Now(), offerID))
	if last := d.phone.last(t); last.id == first.id || !strings.Contains(last.text, "110 €") {
		t.Errorf("the new price did not ring: %s", last.text)
	}
}

func TestDamagedSettingsAreToldOnce(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	damage := func() {
		if err := os.WriteFile(filepath.Join(d.at(1).Dir, "settings.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	damage()
	d.phone.set(func(p *phone) { p.status = 502 })
	d.tellLost(t.Context())
	d.phone.set(func(p *phone) { p.status = 0 })
	d.tellLost(t.Context())
	again := openDesk(t, d.cfg.DataDir, d.phone)
	again.tellLost(t.Context())
	if d.phone.count() != 1 {
		t.Fatalf("told %d times", d.phone.count())
	}
	m := d.phone.last(t)
	wants(t, m.text, "No puedo leer los ajustes de south")

	again.tap(t, m.id, "Ajustes")
	again.tap(t, m.id, "Guardar así")
	again.tellLost(t.Context())
	damage()
	again.tellLost(t.Context())
	if d.phone.count() != 2 {
		t.Errorf("told %d times after breaking twice", d.phone.count())
	}
}

func TestDroppedOffersKeepTheOtherCardsAnswerable(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	first := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("one")})
	ids := []string{offerID, otherOffer, "third"}
	var cards []shown
	for _, id := range ids {
		cards = append(cards, d.offerIn(t, 0, "c", "Ana", "Table", id))
	}
	for _, id := range ids {
		card, _ := d.book.Offer("north", id)
		d.shops[0].changeOffer(id, func(o *wallapop.Offer) {
			*o = wallapop.Offer{ID: id, Price: o.Price, Items: 1, Status: "Oferta caducada"}
		})
		d.recheckOffer(t.Context(), d.at(0), card.Message)
	}
	d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("two")})
	d.expectChat(t, 1)
	d.reply(7, first.id, "hello")
	d.reply(8, cards[0].id, "bye")
	if got := d.shops[0].done(); !slices.Equal(got, []string{"send c: hello", "send c: bye"}) {
		t.Errorf("did %v", got)
	}
}

func TestAnOfferDeclinedInTheOldVersion(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	link, _ := d.book.Card(m.id)
	link.Deal.Offer = wallapop.Offer{ID: offerID, Price: link.Deal.Offer.Price, Items: 1, Status: "Oferta rechazada"}
	link.Deal.Outcome = "❌ La has rechazado."
	d.tie(m.id, link)
	d.redraw(t.Context(), m.id)
	if got := d.phone.message(m.id).text; strings.Count(got, "❌") != 1 || !strings.HasSuffix(got, "\n❌ Rechazada") {
		t.Errorf("it says %q", got)
	}
	d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	if !d.phone.message(m.id).gone {
		t.Error("it stays")
	}
}

func TestRenewingAgainWithTheRenewalsOff(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 2)
	d.turn(t, 1, settings.Renewals, false)
	d.shops[1].items[1].Expired = &wallapop.Flag{Flag: true}
	for n, want := range []string{"🔕 Las renovaciones están apagadas en south", "♻️ Reactivado. 🔕 Las renovaciones están apagadas en south"} {
		item := fmt.Sprint("item", n)
		if err := d.at(1).LetGo.Set(item, true); err != nil {
			t.Fatal(err)
		}
		d.tap(t, id, "Actualizar")
		d.tap(t, id, fmt.Sprintf("Thing <%d>", n))
		d.tap(t, id, "Volver a renovar")
		if got := d.phone.toast(); got != want || d.letGo(d.at(1))[item] {
			t.Errorf("%s: says %q", item, got)
		}
		d.press(id, fmt.Sprint(viewAccount, refOf("south")))
		d.lanes.Wait()
	}
}

func TestTheMenuCountsLikeTheAccount(t *testing.T) {
	t.Parallel()
	d, _ := withItems(t, 4)
	items := d.shops[1].items
	items[0].Expired, items[1].Expired = &wallapop.Flag{Flag: true}, &wallapop.Flag{Flag: true}
	if err := d.at(1).LetGo.Set("item0", true); err != nil {
		t.Fatal(err)
	}
	const want = "4 anuncios, 2 caducados"
	wants(t, d.accountPanel(d.at(1), items).text, want)
	for name, res := range map[string]reactivate.Result{
		"renewals on, not yet renewed": {Catalogue: 4, Expired: 1, LetGo: 1},
		"renewals off":                 {Catalogue: 4, LetGo: 2},
	} {
		if got := totals(res); got != want {
			t.Errorf("%s: the menu says %q", name, got)
		}
	}
}

func TestAQuestionKeepsItsButtons(t *testing.T) {
	t.Parallel()
	for _, open := range []string{"Contraofertar", "Responder"} {
		t.Run(open, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t)
			first := d.offerIn(t, 0, "c1", "Ana", "Table", offerID)
			second := d.offerIn(t, 1, "c2", "Bea", "Bike", otherOffer)
			d.tap(t, first.id, open)
			d.tap(t, first.id, "Aceptar")
			d.expectChat(t, 2)
			d.tap(t, second.id, "Responder")
			m := d.phone.message(first.id)
			if got := rowsOf(m); !strings.HasPrefix(m.text, "¿Aceptar") || !slices.Equal(got, []string{"✅ Sí, aceptar | ‹ Volver"}) {
				t.Errorf("it has %q under\n%s", got, m.text)
			}
		})
	}
}
