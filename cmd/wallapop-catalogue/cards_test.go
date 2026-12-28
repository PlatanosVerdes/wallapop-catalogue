package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

func (d *desk) says(t *testing.T, chat string, list ...string) shown {
	t.Helper()
	return d.notice(t, 0, d.newIn(chat, list...))
}

func (d *desk) newIn(chat string, list ...string) inbox.Notice {
	messages := texts(list...)
	for i := range messages {
		messages[i].At = time.Now()
	}
	return inbox.Notice{Kind: inbox.Message, Chat: talkOf(chat), Messages: messages, Before: d.shops[0].say(chat, messages...)}
}

// expectChat checks how many messages are left and which of the owner's were deleted.
func (d *desk) expectChat(t *testing.T, left int, erased ...int64) {
	t.Helper()
	if d.phone.count() != left || !slices.Equal(d.phone.erased(), erased) {
		t.Errorf("%d messages left, want %d, and erased %v, want %v:\n%+v", d.phone.count(), left, d.phone.erased(), erased, d.phone.alive())
	}
}

func TestAnAnsweredMessageIsOneCard(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	card := d.says(t, "c", "Is it free?")
	asking := d.tap(t, card.id, "Responder")
	if !asking.has("Cancelar") || asking.has("Responder") {
		t.Errorf("while asking it offers %+v", asking.keys)
	}
	d.shops[0].sending = make(chan struct{})
	d.write(7, d.phone.last(t).id, "Yes & <no>", time.Now())
	for deadline := time.Now().Add(5 * time.Second); !strings.Contains(d.phone.message(card.id).text, "⏳ Enviando"); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it never said that it is sending")
		}
	}
	close(d.shops[0].sending)
	d.lanes.Wait()
	after := d.phone.message(card.id)
	wants(t, after.text, "Ana &lt;3", "Is it free?\n\n↩️ <b>Tú</b>\nYes &amp; &lt;no&gt;\n✅ Enviado")
	if !after.has("Responder") || after.has("Cancelar") {
		t.Errorf("once answered it offers %+v", after.keys)
	}
	d.expectChat(t, 1, 7)
}

func TestTheOwnersWordsAreOnlyDeletedOnceInTheCard(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		text   string
		change func(*phone)
		apart  bool
	}{
		"telegram down":    {"hello", func(p *phone) { p.status = http.StatusBadGateway }, false},
		"the card refused": {"hello", func(p *phone) { p.refuses = "Tú" }, true},
		"too long":         {strings.Repeat("😀", 1900), func(*phone) {}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t)
			card := d.says(t, "c", strings.Repeat("x", 500))
			d.shops[0].fail["send"] = errors.New("boom")
			d.phone.set(tc.change)
			d.reply(7, card.id, tc.text)
			if got := d.phone.erased(); len(got) != 0 {
				t.Fatalf("erased %v", got)
			}
			if !tc.apart {
				return
			}
			d.expectChat(t, 2)
			apart := d.phone.last(t)
			wants(t, apart.text, "No se ha enviado a", "boom")
			wants(t, apart.replyTo, `"message_id":7,`)
			delete(d.shops[0].fail, "send")
			wants(t, d.tap(t, apart.id, "Enviar ahora").text, "✅ Enviado a <b>Ana &lt;3</b> desde <b>north</b>")
			d.expectChat(t, 2)
		})
	}
}

func TestACardTheOwnerDeletedIsSentAgain(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	card := d.says(t, "c", "hi")
	d.phone.set(func(p *phone) { p.chat[card.id-1000].gone = true })
	d.reply(7, card.id, "hello")
	wants(t, d.phone.last(t).text, "hi", "hello\n✅ Enviado")
	d.expectChat(t, 1, 7)
}

func TestThereIsOnePrompt(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	a, b := d.says(t, "a", "one"), d.says(t, "b", "two")
	d.tap(t, a.id, "Responder")
	first := d.phone.last(t)
	d.tap(t, b.id, "Responder")
	second := d.phone.last(t)
	d.press(b.id, pressAnswer)
	d.lanes.Wait()
	third := d.phone.last(t)
	if !d.phone.message(first.id).gone || !d.phone.message(second.id).gone || !third.asks {
		t.Errorf("the chat is %+v", d.phone.alive())
	}
	if d.phone.message(a.id).has("Cancelar") || !d.phone.message(b.id).has("Cancelar") {
		t.Error("the wrong card is being answered")
	}
	if left := d.tap(t, b.id, "Cancelar"); !left.has("Responder") {
		t.Errorf("after cancelling it offers %+v", left.keys)
	}
	d.expectChat(t, 2)

	// Writing straight to the card closes its prompt, and not the one of another.
	d.tap(t, a.id, "Responder")
	d.reply(7, b.id, "hello")
	if !d.phone.message(a.id).has("Cancelar") {
		t.Error("answering one closed the prompt of the other")
	}
	d.reply(8, a.id, "hello")
	d.expectChat(t, 2, 7, 8)
}

func TestAnotherMessageMovesTheCardDown(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	first := d.says(t, "c", "one")
	other := d.says(t, "d", "hi")
	d.tap(t, first.id, "Responder")
	prompt := d.phone.last(t)
	second := d.says(t, "c", "two", "three")
	wants(t, second.text, "one\ntwo\nthree")
	if !second.has("Cancelar") {
		t.Error("the open prompt was forgotten")
	}
	if !d.phone.message(first.id).gone || d.phone.message(other.id).gone {
		t.Errorf("the chat is %+v", d.phone.alive())
	}
	d.reply(7, prompt.id, "hello")
	wants(t, d.phone.message(second.id).text, "three\n\n↩️ <b>Tú</b>\nhello\n✅ Enviado")

	third := d.says(t, "c", "four")
	wants(t, third.text, "one\ntwo\nthree\n\n↩️ <b>Tú</b>\nhello\n\n💬 <b>Ana &lt;3</b>\nfour")
	if !d.phone.message(second.id).gone || strings.Contains(third.text, "Enviado") {
		t.Errorf("the chat is %+v", d.phone.alive())
	}
	d.expectChat(t, 2, 7)
}

func TestACardIsNotLostWhenItCannotMove(t *testing.T) {
	t.Parallel()
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		card := d.says(t, "c", "one")
		d.phone.set(func(p *phone) { p.refuses = "poison" })
		d.says(t, "c", "poison")
		if d.phone.message(card.id).gone || d.phone.count() != 2 {
			t.Errorf("the chat is %+v", d.phone.alive())
		}
	})
	t.Run("telegram down", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		card := d.says(t, "c", "one")
		d.phone.set(func(p *phone) { p.status = http.StatusBadGateway })
		notice := d.newIn("c", "two")
		if told, err := d.tell(t.Context(), 0, notice); err == nil || told != 0 {
			t.Errorf("told %d, %v", told, err)
		}
		d.phone.set(func(p *phone) { p.status = 0 })
		if d.phone.message(card.id).gone {
			t.Error("the card was deleted")
		}
		wants(t, d.notice(t, 0, notice).text, "one\ntwo")
	})
	t.Run("too long", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		for range 3 {
			d.says(t, "c", strings.Repeat("&", 2990))
		}
		wants(t, d.phone.last(t).text, "Hay mensajes anteriores", strings.Repeat("&amp;", 2990))
		d.expectChat(t, 1)
	})
	t.Run("too old to delete", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		card := d.says(t, "c", "one")
		d.phone.set(func(p *phone) { p.stuck = true })
		moved := d.says(t, "c", "two")
		if old := d.phone.message(card.id); len(old.keys.Rows) != 0 {
			t.Errorf("the old card offers %+v", old.keys)
		}
		d.reply(7, card.id, "hello")
		wants(t, d.phone.message(moved.id).text, "hello\n✅ Enviado")
	})
}

func TestACardDoesNotGrow(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	card := d.says(t, "c", "hi")
	d.shops[0].fail["c: first"] = errors.New("boom")
	d.shops[0].fail["c: second"] = errors.New("boom")
	d.reply(1, card.id, "first")
	d.reply(2, card.id, "second")
	for i := range 6 {
		d.reply(int64(10+i), card.id, fmt.Sprint("answer ", i))
	}
	m := d.phone.message(card.id)
	wants(t, m.text, "first\n⚠️", "second\n⚠️", "answer 3", "answer 4", "answer 5")
	if strings.Contains(m.text, "answer 1") {
		t.Errorf("it keeps growing:\n%s", m.text)
	}
	delete(d.shops[0].fail, "c: second")
	m = d.tap(t, card.id, "second")
	wants(t, m.text, "second\n✅ Enviado", "first\n⚠️")
	if got := d.shops[0].done(); got[len(got)-1] != "send c: second" {
		t.Errorf("did %v", got)
	}

	for i := range 10 {
		d.reply(int64(20+i), card.id, strings.Repeat("y", 900))
	}
	if size := visibleSize(d.phone.message(card.id).text); size > telegram.TextLimit {
		t.Errorf("a card of %d", size)
	}
	wants(t, d.phone.message(card.id).text, "first\n⚠️")
	d.expectChat(t, 1, d.phone.erased()...)
}

func TestALateFailureRings(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	card := d.says(t, "c", "hi")
	d.write(7, card.id, "hours", time.Now().Add(-3*time.Hour))
	d.lanes.Wait()
	late := d.phone.last(t)
	if late.id == card.id {
		t.Error("it was told with an edit")
	}
	wants(t, late.text, "hi", "hours\n⏳ Me ha llegado tarde")
	d.expectChat(t, 1, 7)
}

func TestAnsweringFromTheMenu(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T) (*desk, int64) {
		d := newDesk(t)
		chat := talkOf("c")
		chat.Messages = texts("hi")
		d.shops[1].talks = []wallapop.Conversation{chat}
		id, err := d.fresh(t.Context(), "42", 0, d.talksHome())
		if err != nil {
			t.Fatal(err)
		}
		d.tap(t, id, "south")
		d.tap(t, id, "Ana")
		return d, id
	}
	t.Run("gets a card", func(t *testing.T) {
		t.Parallel()
		d, id := open(t)
		if !d.tap(t, id, "Responder").has("Cancelar") {
			t.Error("there is no way out")
		}
		d.reply(7, d.phone.last(t).id, "hello")
		wants(t, d.phone.last(t).text, "Ana &lt;3", "Cuenta: south", "hello\n✅ Enviado")
		if !d.phone.message(id).has("Responder") {
			t.Error("the menu still offers to cancel")
		}
		d.expectChat(t, 2, 7)
	})
	t.Run("takes the waiting card along", func(t *testing.T) {
		t.Parallel()
		d, id := open(t)
		card := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("waiting")})
		d.tap(t, id, "Responder")
		d.reply(7, d.phone.last(t).id, "hello")
		wants(t, d.phone.last(t).text, "waiting\n\n↩️ <b>Tú</b>\nhello\n✅ Enviado")
		if !d.phone.message(card.id).gone {
			t.Error("the waiting card is still there")
		}
		d.expectChat(t, 2, 7)
	})
	for _, way := range []string{"Cancelar", "Volver"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			d, id := open(t)
			d.tap(t, id, "Responder")
			if m := d.tap(t, id, way); m.has("Cancelar") {
				t.Errorf("it offers %+v", m.keys)
			}
			d.expectChat(t, 1)
		})
	}
}

func TestOffersSettleByThemselves(t *testing.T) {
	t.Parallel()
	t.Run("sold", func(t *testing.T) {
		t.Parallel()
		d, m := withOffers(t, pendingOffer())
		d.reply(7, m.id, "deal")
		d.shops[1].settle(requestID, "accepted")
		d.notice(t, 1, inbox.Notice{Kind: inbox.Sale, Chat: talkOf("c"), Messages: texts("Has vendido")})
		d.lanes.Wait()
		after := d.phone.message(m.id)
		wants(t, after.text, "Está aceptada", "140,50 €", "deal\n✅ Enviado")
		if after.has("Rechazar") || after.has("Abrir") {
			t.Errorf("it offers %+v", after.keys)
		}
	})
	t.Run("still pending", func(t *testing.T) {
		t.Parallel()
		d, m := withOffers(t, pendingOffer())
		d.notice(t, 1, inbox.Notice{Kind: inbox.Sale, Chat: talkOf("c"), Messages: texts("Has vendido")})
		d.lanes.Wait()
		if !d.phone.message(m.id).has("Rechazar") {
			t.Error("a pending offer cannot be rejected")
		}
	})
	t.Run("expired", func(t *testing.T) {
		t.Parallel()
		offer := pendingOffer()
		offer.ExpiresAt = time.Now().Add(time.Hour)
		d, m := withOffers(t, offer)
		d.expireOffers(t.Context(), time.Now())
		if !d.phone.message(m.id).has("Rechazar") {
			t.Error("it expired too soon")
		}
		d.expireOffers(t.Context(), time.Now().Add(2*time.Hour))
		after := d.phone.message(m.id)
		wants(t, after.text, "Ha caducado")
		if after.has("Rechazar") || len(d.shops[1].done()) != 0 {
			t.Errorf("it offers %+v", after.keys)
		}
	})
}

func TestASessionThatWorksAgainSettlesItsWarning(t *testing.T) {
	t.Parallel()
	dir, p := t.TempDir(), &phone{}
	d := openDesk(t, dir, p)
	if err := d.warn(t.Context(), 1, inbox.SessionRejected, nil); err != nil {
		t.Fatal(err)
	}
	d = openDesk(t, dir, p)
	for _, n := range []int{0, 1, 1} {
		if err := d.warn(t.Context(), n, inbox.SessionBack, nil); err != nil {
			t.Fatal(err)
		}
	}
	wants(t, p.last(t).text, "La sesión vuelve a valer", "Cuenta: south")
	d.expectChat(t, 1)
}

func TestHintsGoAway(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) (*desk, *phone, string, shown) {
		dir, p := t.TempDir(), &phone{}
		d := openDesk(t, dir, p)
		card := d.says(t, "c", "hi")
		d.reply(7, 0, "/nonsense")
		d.reply(8, 0, "/another@catapopbot")
		wants(t, p.last(t).text, "No conozco ese comando")
		d.expectChat(t, 3)
		return d, p, dir, card
	}
	t.Run("with the next press", func(t *testing.T) {
		t.Parallel()
		d, _, _, card := start(t)
		d.tap(t, card.id, "Responder")
		d.expectChat(t, 2, 7, 8)
	})
	t.Run("with the menu", func(t *testing.T) {
		t.Parallel()
		d, _, _, _ := start(t)
		if _, err := d.fresh(t.Context(), "42", 9, d.homePanel(t.Context())); err != nil {
			t.Fatal(err)
		}
		d.lanes.Wait()
		if d.phone.count() != 2 || len(d.phone.erased()) != 3 {
			t.Errorf("the chat is %+v", d.phone.alive())
		}
	})
	t.Run("in a while, even after a restart", func(t *testing.T) {
		t.Parallel()
		_, p, dir, _ := start(t)
		d := openDesk(t, dir, p)
		d.sweep(t.Context(), time.Now().Add(-litterFor))
		d.expectChat(t, 3)
		d.sweep(t.Context(), time.Now())
		d.expectChat(t, 1, 7, 8)
	})
	t.Run("once, even if they cannot be deleted", func(t *testing.T) {
		t.Parallel()
		d, p, _, _ := start(t)
		p.set(func(p *phone) { p.stuck = true })
		d.sweep(t.Context(), time.Now())
		p.set(func(p *phone) { p.stuck = false })
		d.sweep(t.Context(), time.Now())
		d.expectChat(t, 3)
	})
}

func TestTheOwnersWordsAreNeverTidied(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"loose": "Yes, come at five", "a photo": "", "a slash": "/ 20 euros", "a slash and a word": "/20 euros and it is yours", "a command and more": "/menu del dia",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t)
			card := d.says(t, "c", "hi")
			d.reply(7, 0, text)
			hint := d.phone.last(t)
			wants(t, hint.replyTo, `"message_id":7,`)
			if hint.has("Enviar a Ana <3 desde north, Desk & lamp") == (text == "") {
				t.Errorf("it offers %+v", hint.keys)
			}
			d.sweep(t.Context(), time.Now())
			d.tap(t, card.id, "Responder")
			d.tap(t, card.id, "Cancelar")
			d.expectChat(t, 2)
			d.tap(t, hint.id, "Mensajes")
			d.expectChat(t, 2)
			if len(d.shops[0].done()) != 0 {
				t.Errorf("did %v", d.shops[0].done())
			}
		})
	}
	t.Run("a slash to a card", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		card := d.says(t, "c", "hi")
		d.reply(7, card.id, "/20 euros")
		d.reply(8, card.id, "/20")
		if got := d.shops[0].done(); !slices.Equal(got, []string{"send c: /20 euros", "send c: /20"}) {
			t.Errorf("did %v", got)
		}
	})
}

func TestALooseTextCanBeSent(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	for _, chat := range []string{"a", "b", "c", "e"} {
		d.says(t, chat, "from "+chat)
	}
	d.says(t, "a", "again")
	text := "Yes & <no>"
	d.reply(7, 0, text)
	hint := d.phone.last(t)
	if len(hint.keys.Rows) != looseShown+1 {
		t.Fatalf("it offers %+v", hint.keys)
	}
	// Telegram sends the question with the message it hangs from.
	press := func(data string) {
		d.l.Handle(context.Background(), telegram.Update{CallbackQuery: &telegram.CallbackQuery{ID: "q", Data: data, Message: &telegram.Message{
			MessageID: hint.id, Text: html.UnescapeString(tags.ReplaceAllString(d.phone.message(hint.id).text, "")), Chat: telegram.Chat{ID: 42}, ReplyTo: &telegram.Message{MessageID: 7, Text: text},
		}}})
		d.lanes.Wait()
	}
	first := hint.keys.Rows[0][0].Data
	press(first)
	ask := d.phone.message(hint.id)
	wants(t, ask.text, "¿Enviar esto a <b>Ana &lt;3</b>?", "Cuenta: north", "Yes &amp; &lt;no&gt;")
	press(ask.button(t, "No"))
	if again := d.phone.message(hint.id); !again.has("Enviar a Ana") || len(d.shops[0].done()) != 0 {
		t.Errorf("after a no it offers %+v and did %v", again.keys, d.shops[0].done())
	}
	press(first)
	text = "Yes, edited"
	press(ask.button(t, "Sí"))
	wants(t, d.phone.toast(), "ha cambiado")
	wants(t, d.phone.message(hint.id).text, "¿Enviar esto a", "Yes, edited")
	if len(d.shops[0].done()) != 0 {
		t.Fatalf("it sent what was not shown: %v", d.shops[0].done())
	}
	press(ask.button(t, "Sí"))
	press(ask.button(t, "Sí"))
	if got := d.shops[0].done(); !slices.Equal(got, []string{"send a: " + text}) {
		t.Errorf("did %v", got)
	}
	wants(t, d.phone.toast(), "ya lo tenía")
	wants(t, d.phone.last(t).text, "from a\nagain\n\n↩️ <b>Tú</b>\nYes, edited\n✅ Enviado")
	d.expectChat(t, 4, 7)

	d.reply(8, 0, "lost")
	hint = d.phone.last(t)
	d.press(hint.id, first)
	d.lanes.Wait()
	wants(t, d.phone.toast(), "Ya no encuentro tu mensaje")
}

// The offer was read before its card moved with an answer that failed.
func TestAnOfferSettlesInTheCardItHasNow(t *testing.T) {
	t.Parallel()
	d, card := withOffers(t, pendingOffer())
	stale, _ := d.book.Card(card.id)
	d.shops[1].fail["send"] = errors.New("boom")
	d.write(7, card.id, "my words", time.Now().Add(-3*time.Hour))
	d.lanes.Wait()
	moved := d.phone.last(t)
	if moved.id == card.id {
		t.Fatal("it did not move")
	}
	d.settleSeen(t.Context(), stale, "⏰", "Ha caducado.")
	wants(t, d.phone.message(moved.id).text, "Ha caducado.", "my words\n⏳ Me ha llegado tarde")
	// Whoever comes later finds it settled.
	d.coverOffer(t.Context(), card.id, requestID, func(link inbox.Link) panel { return d.confirmReject(1, link) })
	d.settleSeen(t.Context(), stale, "❌", "Ha quedado rechazada.")
	wants(t, d.phone.message(moved.id).text, "Ha caducado.", "my words")
	d.expectChat(t, 1, 7)
}

func TestTheBookOfTheVersionBefore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	raw, err := os.ReadFile(filepath.Join("testdata", "chat_2026.12.28.1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "chat.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	p := &phone{chat: []shown{{id: 1000, text: "old notice"}, {id: 1001, text: "old failure"}, {id: 1002, text: "old offer"}}}
	d := openDesk(t, dir, p)
	d.shops[1].offers = map[string]wallapop.Offer{requestID: pendingOffer()}
	d.settleUnfinished()
	d.tellPending(context.Background())
	d.lanes.Wait()
	wants(t, p.last(t).text, "✅ Enviado a <b>Ana</b>")
	wants(t, p.last(t).replyTo, `"message_id":6,`)

	d.press(1001, "again")
	d.lanes.Wait()
	wants(t, p.message(1001).text, "Es antiguo. ¿Enviarlo igual", "unsent")
	if left := d.tap(t, 1001, "Volver"); left.text == "" || !left.has("Enviar ahora") {
		t.Errorf("the old failure is now %+v", left)
	}
	d.tap(t, 1001, "Enviar ahora")
	wants(t, d.tap(t, 1001, "Sí").text, "✅ Enviado a")

	d.press(1000, pressAnswer)
	d.lanes.Wait()
	if m := p.message(1000); m.text != "old notice" || !m.has("Cancelar") {
		t.Errorf("the old notice is %+v", m)
	}
	d.reply(20, p.last(t).id, "hello")
	wants(t, p.last(t).text, "Ana", "hello\n✅ Enviado")
	if m := p.message(1000); m.text != "old notice" || m.gone || m.has("Cancelar") {
		t.Errorf("the old notice is %+v", m)
	}
	if got := d.shops[0].done(); !slices.Equal(got, []string{"send c: unsent", "send c: hello"}) {
		t.Errorf("did %v", got)
	}

	d.press(1002, pressOfferReject)
	d.lanes.Wait()
	wants(t, d.tap(t, 1002, "Sí").text, "Ha quedado rechazada")
}

func TestALongConversationIsOneCard(t *testing.T) {
	t.Parallel()
	dir, p := t.TempDir(), &phone{}
	d := openDesk(t, dir, p)
	var erased, cards []int64
	for i := range int64(10) {
		card := d.says(t, "c", fmt.Sprint("question ", i))
		cards = append(cards, card.id)
		d.expectChat(t, 1, erased...)
		d.reply(i+1, card.id, fmt.Sprint("answer ", i))
		erased = append(erased, i+1)
	}
	m := d.says(t, "c", "last")
	wants(t, m.text, "\n\n<i>Hay mensajes anteriores</i>\n\n↩️ <b>Tú</b>\nanswer 7\n\n💬 <b>Ana &lt;3</b>\nquestion 8\n\n↩️ <b>Tú</b>\nanswer 8\n\n",
		"question 9\n\n↩️ <b>Tú</b>\nanswer 9\n\n💬 <b>Ana &lt;3</b>\nlast")
	if strings.Contains(m.text, "question 7") || strings.Contains(m.text, "Enviado") {
		t.Errorf("it shows too much:\n%s", m.text)
	}

	// The owner was still answering a card that has just gone.
	d = openDesk(t, dir, p)
	d.reply(50, cards[9], "in time")
	wants(t, p.message(m.id).text, "last\n\n↩️ <b>Tú</b>\nin time\n✅ Enviado")
	for i, id := range cards {
		if _, ok := d.book.Find(id); ok != (i >= 8) {
			t.Errorf("card %d is remembered: %v", i, ok)
		}
	}
	if left := len(d.book.Cards()); left != 1 {
		t.Errorf("%d cards in the book", left)
	}
}

func TestEverythingNewIsShown(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	first := d.says(t, "c", "old")
	d.reply(9, first.id, "answered")
	d.says(t, "c", "0")
	m := d.says(t, "c", "1", "2", "3", "4", "5", "6", "7", "8")
	wants(t, m.text, "Hay mensajes anteriores", "0\n1\n2\n3\n4\n5\n6\n7\n8")
	if strings.Contains(m.text, "old") || strings.Contains(m.text, "answered") {
		t.Errorf("it shows %s", m.text)
	}
	d.reply(1, m.id, "hello")
	wants(t, d.phone.message(m.id).text, "0\n1\n2\n3", "hello\n✅ Enviado")

	// What is due gives way to what is new.
	for range 3 {
		m = d.says(t, "c", strings.Repeat("&", 900))
	}
	m = d.says(t, "c", strings.Repeat("x", 2900))
	wants(t, m.text, "Hay mensajes anteriores", strings.Repeat("x", 2900))
	if size := visibleSize(m.text); size > telegram.TextLimit {
		t.Errorf("a card of %d", size)
	}
	d.expectChat(t, 1, 9, 1)
}

func TestACardKeepsOnlyWhatItMayShow(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	for i := range 20 {
		d.shops[0].say("c", wallapop.ChatMessage{Mine: i%2 == 1, Kind: "text", Text: fmt.Sprint("old ", i), At: time.Now()})
	}
	m := d.says(t, "c", "new")
	link, _ := d.book.Card(m.id)
	if len(link.Talk) != cardMessages || !link.Earlier {
		t.Errorf("it keeps %+v", link.Talk)
	}
	wants(t, m.text, "Hay mensajes anteriores", "old 15", "new")
}

func TestAnAnswerNotSentGoesAlong(t *testing.T) {
	t.Parallel()
	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		card := d.says(t, "c", "one")
		d.shops[0].fail["c: lost"] = errors.New("boom")
		d.reply(1, card.id, "lost")
		for i := range 8 {
			d.says(t, "c", fmt.Sprint("more ", i))
		}
		m := d.phone.last(t)
		wants(t, m.text, "lost\n⚠️ No se ha enviado", "more 7")
		d.expectChat(t, 1, 1)
		delete(d.shops[0].fail, "c: lost")
		wants(t, d.tap(t, m.id, "Enviar ahora").text, "more 7\n\n↩️ <b>Tú</b>\nlost\n✅ Enviado")
	})
	t.Run("under way", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		card := d.says(t, "c", "one")
		d.shops[0].sending = make(chan struct{})
		d.write(1, card.id, "slow", time.Now())
		for deadline := time.Now().Add(5 * time.Second); !strings.Contains(d.phone.message(card.id).text, "⏳ Enviando"); time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("it never said that it is sending")
			}
		}
		if told, err := d.tell(t.Context(), 0, d.newIn("c", "two")); told != 1 || err != nil {
			t.Fatal(told, err)
		}
		moved := d.phone.last(t)
		wants(t, moved.text, "slow\n⏳ Enviando…", "two")
		close(d.shops[0].sending)
		d.lanes.Wait()
		wants(t, d.phone.message(moved.id).text, "slow\n✅ Enviado", "two")
		d.expectChat(t, 1, 1)
	})
	t.Run("in doubt", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		card := d.says(t, "c", "one")
		d.shops[0].fail["c: maybe"] = wallapop.ErrOutcomeUnknown
		d.reply(1, card.id, "maybe")
		wants(t, d.says(t, "c", "two").text, "maybe\n❓", "two")
		// Wallapop shows it, so it was sent.
		d.shops[0].say("c", wallapop.ChatMessage{Mine: true, Kind: "text", Text: "maybe", At: time.Now()})
		m := d.says(t, "c", "three")
		if strings.Count(m.text, "maybe") != 1 || strings.Contains(m.text, "❓") {
			t.Errorf("it shows %s", m.text)
		}
	})
	t.Run("in doubt, and written again", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		card := d.says(t, "c", "one")
		d.shops[0].fail["c: ok"] = wallapop.ErrOutcomeUnknown
		d.reply(1, card.id, "ok")
		delete(d.shops[0].fail, "c: ok")
		d.reply(2, card.id, "ok")
		for range 2 {
			wants(t, d.says(t, "c", "two").text, "ok\n❓", "ok\n\n💬")
		}
	})
	t.Run("without room", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		card := d.says(t, "c", "one")
		lost := strings.Repeat("y", 1500)
		d.shops[0].fail["send"] = errors.New("boom")
		d.reply(1, card.id, lost)
		m := d.says(t, "c", strings.Repeat("x", 2900))
		if strings.Contains(m.text, "yyy") {
			t.Fatal("it fits")
		}
		wants(t, d.phone.message(card.id).text, lost, "⚠️")
		d.expectChat(t, 2, 1)
		wants(t, d.says(t, "c", "short").text, lost, "⚠️", "short")
		d.expectChat(t, 1, 1)
	})
}

func TestAnAnswerCanBeDismissed(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]error{"failed": errors.New("boom"), "in doubt": wallapop.ErrOutcomeUnknown} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newDesk(t)
			card := d.says(t, "c", "hi")
			d.shops[0].fail["send"] = fail
			d.reply(7, card.id, "old words")
			m := d.tap(t, card.id, "Descartar")
			if strings.Contains(m.text, "old words") || m.has("Descartar") || !m.has("Responder") {
				t.Errorf("it is still there: %+v", m)
			}
			m = d.says(t, "c", "more")
			delete(d.shops[0].fail, "send")
			before := len(d.shops[0].done())
			for _, old := range []string{pressAgain, pressAgainYes, pressDrop} {
				d.press(m.id, old+" 7")
			}
			d.tellPending(t.Context())
			d.lanes.Wait()
			if got := d.shops[0].done(); len(got) != before || strings.Contains(d.phone.last(t).text, "old words") {
				t.Errorf("did %v and shows %s", got, d.phone.last(t).text)
			}
		})
	}
	t.Run("told apart", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		card := d.says(t, "c", "hi")
		d.phone.set(func(p *phone) { p.refuses = "Tú" })
		d.shops[0].fail["send"] = wallapop.ErrOutcomeUnknown
		d.reply(7, card.id, "old words")
		if m := d.tap(t, d.phone.last(t).id, "Descartar"); m.has("Descartar") {
			t.Errorf("it offers %+v", m.keys)
		}
	})
}

// The card moved between taking the answer and telling it.
func TestAnAnswerIsDrawnInTheCardThatTookOver(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	old := d.says(t, "c", "hi")
	card := d.says(t, "c", "more")
	r := inbox.Reply{Message: 7, Account: "north", Chat: talkOf("c"), Text: "words", State: inbox.Failed, Outcome: "⚠️ No", Card: old.id, At: time.Now()}
	if _, err := d.book.Take(r); err != nil {
		t.Fatal(err)
	}
	d.tellReply(t.Context(), 7, firmly)
	wants(t, d.phone.message(card.id).text, "words\n⚠️ No")
	d.expectChat(t, 1, 7)
}

func TestTheQuestionAboutALooseTextIsTriedAgain(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	d.phone.set(func(p *phone) { p.status = http.StatusBadGateway })
	d.reply(7, 0, "loose")
	d.phone.set(func(p *phone) { p.status = 0 })
	for range 2 {
		d.tellPending(t.Context())
		d.lanes.Wait()
	}
	d.expectChat(t, 1)
	wants(t, d.phone.last(t).text, "No he enviado nada a nadie")
}

func TestOfferCardsAreApart(t *testing.T) {
	t.Parallel()
	d, offer := withOffers(t, pendingOffer())
	d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("well?")})
	if !d.phone.message(offer.id).has("Rechazar") {
		t.Error("the offer cannot be rejected")
	}
	d.expectChat(t, 2)
}

func TestOpeningTheConversationOfACard(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	card := d.says(t, "c", "hi")
	menu, err := d.fresh(t.Context(), "42", 0, d.homePanel(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	d.tap(t, card.id, "Ver conversación")
	wants(t, d.phone.toast(), "Ya no está entre las últimas")
	d.shops[0].fail["inbox"] = errors.New("boom")
	d.tap(t, card.id, "Ver conversación")
	wants(t, d.phone.toast(), "No he podido leer")
	delete(d.shops[0].fail, "inbox")

	chat := talkOf("c")
	long := strings.Repeat("q", 5000)
	for i := range 29 {
		chat.Messages = append(chat.Messages, wallapop.ChatMessage{ID: fmt.Sprint(i), Kind: "text", Text: fmt.Sprintf("<%d>", i), Mine: i%2 == 0, At: time.Now()})
	}
	chat.Messages = append(chat.Messages, wallapop.ChatMessage{ID: "x", Kind: "text", Text: long, At: time.Now()})
	d.shops[0].talks = []wallapop.Conversation{chat}
	d.tap(t, card.id, "Ver conversación")
	view := d.phone.last(t)
	if !d.phone.message(menu).gone || d.panelID() != view.id || d.phone.message(card.id).text != card.text {
		t.Errorf("the chat is %+v", d.phone.alive())
	}
	if view.has("Siguientes") || view.has("Abrir en Wallapop") || !strings.HasSuffix(view.text, "&lt;0&gt;") {
		t.Errorf("the newest page is %+v", view)
	}
	seen := view.text
	for view.has("Anteriores") {
		view = d.tap(t, view.id, "Anteriores")
		if size := visibleSize(view.text); size > telegram.TextLimit {
			t.Errorf("a page of %d", size)
		}
		seen = view.text + seen
	}
	if !view.has("Abrir en Wallapop") || strings.Count(seen, "q") != 5000 {
		t.Errorf("the oldest page offers %+v, and %d of the long text were seen", view.keys, strings.Count(seen, "q"))
	}
	for i := range 29 {
		if strings.Count(seen, fmt.Sprintf("&lt;%d&gt;", i)) != 1 {
			t.Errorf("message %d is not there once", i)
		}
	}
	before := view.text
	if d.tap(t, view.id, "Siguientes"); d.phone.message(view.id).text == before {
		t.Error("it did not go back")
	}
	d.tap(t, view.id, "Responder")
	if d.phone.message(view.id).has("Anteriores") || !d.phone.last(t).asks {
		t.Error("it does not ask")
	}
}
