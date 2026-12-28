package main

import (
	"encoding/json"
	"errors"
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
	chosen, err := d.accounts[n].Settings.Load()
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
	if err := d.accounts[0].Store.Save(sess); err != nil {
		t.Fatal(err)
	}
	if err := reactivate.SaveResult(d.accounts[1].Dir, reactivate.Result{Error: "x", NeedsHuman: true}); err != nil {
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
	for _, forged := range []string{"set 9", "set x messages off", "set 0 other off", "set 0 messages maybe", "set all"} {
		d.hit(id, forged)
	}
	if !d.isOn(t, 0, settings.Messages) {
		t.Error("a forged button changed it")
	}
}

func TestDamagedSettingsInThePanel(t *testing.T) {
	t.Parallel()
	d, id := openMenu(t)
	if err := os.WriteFile(filepath.Join(d.accounts[0].Dir, "settings.json"), []byte("{"), 0o600); err != nil {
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
	d.accounts = d.accounts[:1]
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
	if err := d.accounts[1].Settings.Set(settings.Offers, false); err != nil {
		t.Fatal(err)
	}
	quiet := func(kind inbox.Kind, m wallapop.ChatMessage) {
		t.Helper()
		if told, err := d.tell(t.Context(), 1, inbox.Notice{Kind: kind, Chat: talkOf("c"), Messages: []wallapop.ChatMessage{m}, Quiet: true}); err != nil || told != 1 {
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
		if err := d.accounts[1].Settings.Set(which, false); err != nil {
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
	if got := d.phone.last(t).text; got != "¿Cuánto propones? Entre 90 € y 160 €" {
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
