package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

func TestAYesDoesNotCountAtFirst(t *testing.T) {
	t.Parallel()
	offer := func(t *testing.T) (*desk, int64) {
		d, m := withOffer(t)
		return d, m.id
	}
	// Each one ends with its question on the screen.
	for name, tc := range map[string]struct {
		ask  func(*testing.T) (*desk, int64)
		path []string
		did  string
	}{
		"accept":  {offer, []string{"Aceptar"}, "accept " + offerID},
		"decline": {offer, []string{"Rechazar"}, "decline " + offerID},
		"counter": {func(t *testing.T) (*desk, int64) {
			d, id := offer(t)
			d.tap(t, id, "Proponer")
			return d, id
		}, nil, "counter " + offerID + " 95 €"},
		"late answer": {func(t *testing.T) (*desk, int64) {
			d := newDesk(t)
			m := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
			d.write(2, m.id, "hours", time.Now().Add(-3*time.Hour))
			d.lanes.Wait()
			return d, d.phone.last(t).id
		}, []string{"Reintentar"}, "send c: hours"},
		"delete": {func(t *testing.T) (*desk, int64) { return withItems(t, 1) }, []string{"Thing", "Borrar"}, "delete item0"},
		"delete several": {func(t *testing.T) (*desk, int64) { return withItems(t, 2) },
			[]string{"Borrar varios", "Thing <1>", "Borrar 1"}, "delete item1"},
		"activate": {func(t *testing.T) (*desk, int64) {
			d, id := withItems(t, 1)
			d.shops[1].items[0].LimitStatus = "listing_limit_exceeded"
			d.reload(id)
			return d, id
		}, []string{"Thing", "Activar"}, "activate item0"},
		"holidays": {openMenu, []string{"Cuentas", "Vacaciones", "south", "7 días"}, "set vacation " + time.Now().AddDate(0, 0, 7).Format(dayLayout)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, id := tc.ask(t)
			now := time.Now()
			d.readFirst = time.Second
			d.now, d.l.Now = func() time.Time { return now }, func() time.Time { return now }
			for _, label := range tc.path {
				d.tap(t, id, label)
			}
			if name == "counter" {
				d.reply(9, d.phone.last(t).id, "95")
			}
			before := d.shops[1].done()
			question := d.phone.message(id)
			for _, wait := range []time.Duration{0, 999 * time.Millisecond} {
				now = now.Add(wait)
				d.tap(t, id, "Sí")
				if d.phone.toast() != readItFirst || !slices.Equal(d.shops[1].done(), before) {
					t.Fatalf("after %s it says %q and did %v", wait, d.phone.toast(), d.shops[1].done())
				}
				if left := d.phone.message(id); left.text != question.text || !left.has("Sí") {
					t.Fatalf("the question is now %+v", left)
				}
			}
			now = now.Add(time.Millisecond)
			d.tap(t, id, "Sí")
			if got := d.shops[1].done(); len(got) != len(before)+1 || got[len(got)-1] != tc.did {
				t.Errorf("did %v, want %q", got, tc.did)
			}
		})
	}
}

func TestAYesOfTheAccountsDoesNotCountAtFirst(t *testing.T) {
	t.Parallel()
	d, id, _ := keyDesk(t)
	now := time.Now()
	d.readFirst = time.Second
	d.now, d.l.Now = func() time.Time { return now }, func() time.Time { return now }
	counts := func(yes string, want int) {
		t.Helper()
		if d.tap(t, id, yes); d.phone.toast() != readItFirst {
			t.Errorf("%s says %q", yes, d.phone.toast())
		}
		now = now.Add(time.Second)
		if d.tap(t, id, yes); len(d.accounts.List()) != want {
			t.Errorf("after %s there are %d accounts", yes, len(d.accounts.List()))
		}
	}
	d.tap(t, id, "Añadir")
	d.paste(t, 5, pasted("9"))
	counts("Sí, añadir", 3)
	d.tap(t, id, "Quitar")
	counts("Sí, quitar", 2)
}

func TestAYesOfALooseTextDoesNotCountAtFirst(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	d.says(t, "c", "hi")
	now := time.Now()
	d.readFirst = time.Second
	d.now, d.l.Now = func() time.Time { return now }, func() time.Time { return now }
	theirs := &telegram.Message{MessageID: 7, Text: "at five"}
	d.reply(7, 0, theirs.Text)
	hint := d.phone.last(t).id
	d.over(t, hint, "Ana", theirs)
	if d.over(t, hint, "Sí", theirs); d.phone.toast() != readItFirst || len(d.shops[0].done()) > 0 {
		t.Errorf("says %q and did %v", d.phone.toast(), d.shops[0].done())
	}
	now = now.Add(time.Second)
	d.over(t, hint, "Sí", theirs)
	if got := d.shops[0].done(); !slices.Equal(got, []string{"send c: at five"}) {
		t.Errorf("did %v", got)
	}
}

func TestAQuestionOfBeforeTheRestartIsAnswered(t *testing.T) {
	t.Parallel()
	d, m := withOffer(t)
	yes := d.tap(t, m.id, "Aceptar").button(t, "Sí")
	again := openDesk(t, d.cfg.DataDir, d.phone)
	again.readFirst = time.Second
	again.shops = d.shops
	again.hit(m.id, yes)
	again.expectDone(t, "accept "+offerID)
}

func TestASaleRingsWithTheOffersOff(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	d.turn(t, 1, settings.Messages, false)
	d.turn(t, 1, settings.Offers, false)
	round := d.watched(t, 1)
	at := time.Now().Add(-time.Minute)
	before := said("1", at, "")
	round(before)
	sale := wallapop.ChatMessage{ID: "3", Kind: "delivery_generic", Text: "¡Has hecho una venta!", At: at.Add(2 * time.Second)}
	round(sale, said("2", at.Add(time.Second), offerID), before)
	d.expectChat(t, 1)
	wants(t, d.phone.last(t).text, "¡Has hecho una venta!")
}

func TestThePagesOfAnAccount(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 2*perPage+3)
	first := d.phone.message(id)
	wants(t, first.text, "23 anuncios activos, página 1 de 3")
	if first.has("Anteriores") || !first.has("Siguientes") || len(first.keys.Rows) != perPage+3 {
		t.Errorf("the first page has %q", rowsOf(first))
	}
	d.tap(t, id, "Siguientes")
	last := d.tap(t, id, "Siguientes")
	if last.has("Siguientes") || !last.has("Anteriores") || len(last.keys.Rows) != 3+3 {
		t.Errorf("the last page has %q", rowsOf(last))
	}
	d.tap(t, id, "Thing <21>")
	if back := d.tap(t, id, "Volver"); back.text != last.text || !back.has("Thing <21>") {
		t.Errorf("it comes back to %s", back.text)
	}
	d.hit(id, "a:"+refOf("south")+":99")
	wants(t, d.phone.message(id).text, "página 3 de 3")
	d.hit(id, pageView(d.at(1), "gone"))
	wants(t, d.phone.message(id).text, "página 1 de 3")
}

func TestTheTicksOutliveTheQuestion(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, perPage+2)
	d.tap(t, id, "Borrar varios")
	d.tap(t, id, "Thing <0>")
	d.tap(t, id, "Siguientes")
	d.tap(t, id, "Thing <11>")
	ask := d.tap(t, id, "Borrar 2")
	wants(t, ask.text, "Thing &lt;0&gt;", "Thing &lt;11&gt;")
	yes := ask.button(t, "Sí")
	if back := d.tap(t, id, "Volver"); !back.has("✅ Thing <0>") || !back.has("Borrar 2") {
		t.Errorf("it comes back to %q", rowsOf(back))
	}
	d.tap(t, id, "Thing <1>")
	// The yes was about two listings, and now there are three.
	d.hit(id, yes)
	if d.phone.toast() != pickAgain || len(d.shops[1].done()) > 0 {
		t.Errorf("an old yes says %q and did %v", d.phone.toast(), d.shops[1].done())
	}
}

func TestADeletedListingIsNotCountedInTheMenu(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 2)
	d.passed(t, 1, reactivate.Result{StartedAt: time.Now().Add(-time.Hour), Catalogue: 2, Expired: 1})
	d.shops[1].items[0].Expired = &wallapop.Flag{Flag: true}
	d.reload(id)
	m := d.through(t, id, "Thing <0>", "Borrar", "Sí", "Menú")
	if wants(t, m.text, "<b>south</b> 1 anuncio"); strings.Contains(m.text, "caducado") || m.has("Renovar") {
		t.Errorf("the menu shows %s\n%q", m.text, rowsOf(m))
	}
}

func TestAnAccountIsReadAgainAfterAWhile(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 1)
	enter := func() shown {
		d.tap(t, id, "Menú")
		return d.tap(t, id, "south")
	}
	d.shops[1].items = append(d.shops[1].items, wallapop.Item{ID: "new", Title: "New"})
	if enter().has("New") {
		t.Error("it did not trust a list just read")
	}
	d.mu.Lock()
	d.items[d.at(1)] = listing{d.items[d.at(1)].items, time.Now().Add(-2 * listedFor)}
	d.mu.Unlock()
	if !enter().has("New") {
		t.Error("it trusts an old list")
	}
}

func TestAPassDoesNotCoverAnotherScreen(t *testing.T) {
	b, l, c := newBot(t)
	press(l, viewHome)
	release := make(chan struct{})
	b.lanes.Do(lanePass, func() { <-release })
	l.Handle(t.Context(), telegram.Update{CallbackQuery: &telegram.CallbackQuery{ID: "1", Data: viewPass, Message: &telegram.Message{MessageID: 77, Chat: telegram.Chat{ID: 42}}}})
	eventually(t, func() string { text, _ := c.last(); return text }, "Renovando")
	if err := b.startPass(t.Context(), "42", byHand, nil); !errors.Is(err, errPassRunning) {
		t.Errorf("a second pass says %v", err)
	}
	if err := b.show(t.Context(), "42", 77, panel{text: "elsewhere"}); err != nil {
		t.Fatal(err)
	}
	close(release)
	l.Lanes.Wait()
	if text, _ := c.last(); text != "elsewhere" {
		t.Errorf("the pass covered it with %q", text)
	}
}

func TestAScreenElsewhereDoesNotLoseWhatIsAwaited(t *testing.T) {
	t.Parallel()
	for name, lane := range map[string]string{"conversations": laneTalks, "pass": lanePass} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, id := withItems(t, 1)
			other, err := d.bot.To("42").Send(t.Context(), "older", keyboard(menuRow()))
			if err != nil {
				t.Fatal(err)
			}
			release := make(chan struct{})
			d.lanes.Do(lane, func() { <-release })
			if lane == laneTalks {
				err = d.openTalks(t.Context(), "42", 0)
				id = d.panelID()
			} else {
				err = d.show(t.Context(), "42", id, loadingPanel)
				d.showLater(t.Context(), lane, "42", id, func() panel { return panel{text: "The outcome"} })
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := d.show(t.Context(), "42", other, panel{text: "Elsewhere"}); err != nil {
				t.Fatal(err)
			}
			close(release)
			d.lanes.Wait()
			if got := d.phone.message(id).text; got == loadingPanel.text {
				t.Errorf("it is left at %q", got)
			}
			if got := d.phone.message(other).text; got != "Elsewhere" {
				t.Errorf("the other one says %q", got)
			}
		})
	}
}

func TestWhatIsAwaitedInAnOldMenuOutlivesANewOne(t *testing.T) {
	t.Parallel()
	d, _ := withItems(t, 1)
	old, err := d.bot.To("42").Send(t.Context(), "older", keyboard(menuRow()))
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	d.lanes.Do(lanePass, func() { <-release })
	d.showLater(t.Context(), lanePass, "42", old, func() panel { return panel{text: "The outcome"} })
	id, _ := d.menu(t)
	close(release)
	d.lanes.Wait()
	if got := d.phone.message(old).text; got != "The outcome" {
		t.Errorf("the old menu says %q", got)
	}
	if got := d.phone.message(id).text; got == "The outcome" {
		t.Error("it covers the new menu")
	}
}

func TestASecondYesWritesNothing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		open func(*testing.T) (*desk, int64)
		ask  []string
		back []string
		did  string
	}{
		"activate": {func(t *testing.T) (*desk, int64) {
			d, id := withItems(t, 1)
			d.shops[1].items[0].LimitStatus = "listing_limit_exceeded"
			d.shops[1].fail["activate"] = errors.New("boom")
			d.reload(id)
			d.tap(t, id, "Thing")
			return d, id
		}, []string{"Activar"}, nil, "activate item0"},
		"holidays": {func(t *testing.T) (*desk, int64) {
			d, id := openMenu(t)
			d.through(t, id, "Cuentas", "Vacaciones", "south")
			return d, id
		}, []string{"7 días"}, []string{"Cambiar"}, "set vacation " + time.Now().AddDate(0, 0, 7).Format(dayLayout)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, id := tc.open(t)
			yes := d.through(t, id, tc.ask...).button(t, "Sí")
			d.press(id, yes)
			d.press(id, yes)
			d.lanes.Wait()
			d.expectDone(t, tc.did)
			if got := d.phone.toast(); got != alreadyYes {
				t.Errorf("the second one says %q", got)
			}
			d.through(t, id, append(tc.back, tc.ask...)...)
			d.tap(t, id, "Sí")
			d.expectDone(t, tc.did, tc.did)
		})
	}
}

func TestASecondTapWithTheRenewalsOffPromisesNothing(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 1)
	d.turn(t, 1, settings.Renewals, false)
	again := d.tap(t, id, "Thing").button(t, "Se renueva")
	d.hit(id, again)
	back := d.phone.message(id).button(t, "Se renueva")
	for range 2 {
		d.hit(id, back)
		if got := d.phone.toast(); got != "Se renovará cuando enciendas Renovar" {
			t.Errorf("it says %q", got)
		}
	}
}

func TestTheConversationsOfEveryAccount(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	now := time.Now()
	talk := func(id, who string, ago time.Duration, mine bool) wallapop.Conversation {
		chat := person(id, who, "Desk", 10)
		chat.Messages = []wallapop.ChatMessage{{ID: "1", Kind: "text", Text: "hi", At: now.Add(-ago), Mine: mine}}
		return chat
	}
	d.shops[0].talks = []wallapop.Conversation{talk("1", "Old wait", 3*time.Hour, false), talk("2", "Answered", time.Minute, true)}
	d.shops[1].talks = []wallapop.Conversation{talk("3", "New wait", 2*time.Hour, false)}
	id, _ := d.menu(t)
	want := []string{
		day(now.Add(-time.Minute), now) + "  Answered, Desk, north",
		"🔵 " + day(now.Add(-2*time.Hour), now) + "  New wait, Desk, south",
		"🔵 " + day(now.Add(-3*time.Hour), now) + "  Old wait, Desk, north",
		"🔵 Pendientes", "☑️ Marcar todo leído", "‹ Menú",
	}
	if got := rowsOf(d.tap(t, id, "Mensajes")); !slices.Equal(got, want) {
		t.Errorf("it lists %q", got)
	}
	d.shops[0].fail["open"] = errors.New("boom")
	m := d.tap(t, id, "Menú")
	m = d.tap(t, id, "Mensajes")
	wants(t, m.text, "⚠️ <b>north</b>", "Boom")
	if !m.has("New wait") || !m.has("Reintentar") {
		t.Errorf("with one that fails it lists %q", rowsOf(m))
	}
}

// Those of a card or an offer are the same as before, so they are tried by the tests of their own.
func TestTheButtonsOfTheMenuOfTheVersionBefore(t *testing.T) {
	d, id := withItems(t, 2)
	north, south := refOf("north"), refOf("south")
	for _, tc := range []struct{ data, text, toast string }{
		{"home", "<b>south</b> 2 anuncios", ""},
		{"state", "<b>Cuentas</b>", ""},
		{"a:" + south, "2 anuncios", ""},
		{"u:" + south, "2 anuncios", ""},
		{"i:" + south + ":item0", "Thing &lt;0&gt;", ""},
		{"e:" + south + ":item0", "Thing &lt;0&gt;", "No se renovará"},
		{"r:" + south + ":item0", "Thing &lt;0&gt;", "Se renovará"},
		{"b:" + south + ":item0", "¿Borrar <b>Thing &lt;0&gt;</b>", ""},
		{"d:" + south, "¿Cuáles borro", ""},
		{"x:" + south + ":ABCDEFGH:0", "¿Cuáles borro", pickAgain},
		{"z:" + south + ":ABCDEFGH", "¿Cuáles borro", pickAgain},
		{"y:" + south + ":ABCDEFGH", "¿Cuáles borro", pickAgain},
		{"m", "<b>Mensajes</b>", ""},
		{"l:" + south, "<b>Mensajes</b>", ""},
		{"set", "<b>Cuentas</b>", ""},
		{"set " + north, "<b>north</b>", ""},
		{"set " + north + " messages off", "<b>north</b>", "Sin avisos de mensajes"},
		{"set " + north + " messages on", "<b>north</b>", "Te aviso de los mensajes"},
		{"set " + north + " remove", "¿Quitar", ""},
		{"set new yes ABCDEFGH", "<b>Cuentas</b>", "Ya no vale, pégala otra vez"},
		{"vac", "Vacaciones", ""},
		{"vac " + north, "¿hasta cuándo?", ""},
		{"vac " + allOf(d.accounts.List()), "<b>Todas</b>", ""},
		{"vac " + north + " 2020-01-01 yes", "¿hasta cuándo?", "Esa fecha ya no vale, elige otra"},
		{"a:gone", "<b>south</b>", oldButton},
		{"set gone messages off", "<b>south</b>", oldButton},
		{"vac gone end", "<b>south</b>", oldButton},
	} {
		d.phone.set(func(p *phone) { p.toasts = nil })
		d.hit(id, tc.data)
		if m := d.phone.message(id); !strings.Contains(m.text, tc.text) || d.phone.toast() != tc.toast {
			t.Errorf("%s says %q and shows %q", tc.data, d.phone.toast(), m.text)
		}
	}
	for n, shop := range d.shops {
		if len(shop.done()) > 0 {
			t.Errorf("the account %d did %v", n, shop.done())
		}
	}
}

func TestTwoButtonsInARow(t *testing.T) {
	t.Parallel()
	for want, labels := range map[string][]string{
		"1":     {"north"},
		"2":     {"north", "south"},
		"2 1":   {"north", "south", "west"},
		"1 1 1": {"north", "a very long name", "south"},
		"1 2":   {"a very long name", "north", "south"},
		"1 1":   {"✅ north west 1", "south"},
	} {
		var buttons []telegram.Button
		for _, label := range labels {
			buttons = append(buttons, nav(label, "x"))
		}
		var sizes []string
		for _, row := range inPairs(buttons) {
			sizes = append(sizes, fmt.Sprint(len(row)))
		}
		if got := strings.Join(sizes, " "); got != want {
			t.Errorf("%q make rows of %s, want %s", labels, got, want)
		}
	}
}
