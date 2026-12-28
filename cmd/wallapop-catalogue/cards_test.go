package main

import (
	"context"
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
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

func (d *desk) says(t *testing.T, chat string, list ...string) shown {
	t.Helper()
	return d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf(chat), Messages: texts(list...)})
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
	if strings.Contains(third.text, "one") || d.phone.message(second.id).gone {
		t.Errorf("an answered card moved: %s", third.text)
	}
	d.expectChat(t, 3, 7)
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
		if told, err := d.tell(t.Context(), 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("two")}); err == nil || told != 0 {
			t.Errorf("told %d, %v", told, err)
		}
		d.phone.set(func(p *phone) { p.status = 0 })
		if d.phone.message(card.id).gone {
			t.Error("the card was deleted")
		}
		wants(t, d.says(t, "c", "two").text, "one\ntwo")
	})
	t.Run("too long", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		d.says(t, "c", strings.Repeat("&", 2000))
		d.says(t, "c", strings.Repeat("&", 2000))
		d.expectChat(t, 2)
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
		d.reply(7, 0, "loose")
		d.l.Handle(t.Context(), telegram.Update{Message: &telegram.Message{MessageID: 8, Text: "/nonsense", Chat: telegram.Chat{ID: 42}}})
		d.lanes.Wait()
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
		d.sweep(t.Context(), time.Now().Add(-litterFor), 0)
		d.expectChat(t, 3)
		d.sweep(t.Context(), time.Now(), 0)
		d.expectChat(t, 1, 7, 8)
	})
	t.Run("once, even if they cannot be deleted", func(t *testing.T) {
		t.Parallel()
		d, p, _, _ := start(t)
		p.set(func(p *phone) { p.stuck = true })
		d.sweep(t.Context(), time.Now(), 0)
		p.set(func(p *phone) { p.stuck = false })
		d.sweep(t.Context(), time.Now(), 0)
		d.expectChat(t, 3)
	})
	t.Run("the pressed one becomes the menu", func(t *testing.T) {
		t.Parallel()
		d := newDesk(t)
		old, err := d.fresh(t.Context(), "42", 0, d.homePanel(t.Context()))
		if err != nil {
			t.Fatal(err)
		}
		d.reply(7, 0, "loose")
		hint := d.phone.last(t)
		wants(t, d.tap(t, hint.id, "Mensajes").text, "¿De qué cuenta?")
		if !d.phone.message(old).gone || d.panelID() != hint.id {
			t.Errorf("the chat is %+v", d.phone.alive())
		}
	})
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
	wants(t, p.message(1001).text, "✅ Enviado a")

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
