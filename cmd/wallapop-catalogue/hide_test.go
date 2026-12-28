package main

import (
	"os"
	"path/filepath"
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

func TestAHiddenAccountIsOnlyInCuentas(t *testing.T) {
	t.Parallel()
	d, id := openMenu(t)
	for n := range d.shops {
		d.passed(t, n, reactivate.Result{Catalogue: 4, Expired: 2})
		d.shops[n].talks = []wallapop.Conversation{talkOf("c")}
	}
	d.turn(t, 1, settings.Offers, false)
	d.through(t, id, "Cuentas", "south", "Ocultar")
	if got := d.phone.toast(); got != "Cuenta oculta" || d.isOn(t, 1, settings.Shown) || !d.isOn(t, 0, settings.Shown) {
		t.Errorf("it says %q", got)
	}
	m := d.through(t, id, "Volver", "Menú")
	if want := []string{"♻️ Renovar 2 caducados", "📦 Anuncios", "💬 Mensajes | ⚙️ Cuentas"}; m.text != menuTitle+"<b>north</b> 2 anuncios activos, 2 caducados" || !slices.Equal(rowsOf(m), want) {
		t.Errorf("the menu has %q under\n%s", rowsOf(m), m.text)
	}
	if got := rowsOf(d.tap(t, id, "Mensajes")); !slices.Equal(got, []string{"Ana <3, Desk & lamp, north", "‹ Menú"}) {
		t.Errorf("Mensajes has %q", got)
	}

	m = d.through(t, id, "Menú", "Cuentas", "south", "Mostrar")
	if d.phone.toast() != "Cuenta visible" || !m.has("✅ Mensajes") || !m.has("⬜ Ofertas") || !m.has("✅ Renovar") {
		t.Errorf("shown again it says %q and has %q", d.phone.toast(), rowsOf(m))
	}
	wants(t, d.through(t, id, "Volver", "Menú").text, "<b>south</b>")
}

func TestWithEveryAccountHiddenTheMenuLeadsToCuentas(t *testing.T) {
	t.Parallel()
	d, _ := openMenu(t)
	d.turn(t, 0, settings.Shown, false)
	d.turn(t, 1, settings.Shown, false)
	d.command(t, "/mensajes")
	wants(t, d.phone.last(t).text, "Tus cuentas están ocultas")
	id, m := d.menu(t)
	wants(t, m.text, "Tus cuentas están ocultas")
	wants(t, d.tap(t, id, "Cuentas").text, "<b>north</b> oculta, ", "<b>south</b> oculta, ")

	d.through(t, id, "south", "Quitar", "Sí, quitar", "Volver")
	m = d.tap(t, id, "Mostrar")
	if d.phone.toast() != "Cuenta visible" || m.has("Ocultar") || m.has("Mostrar") {
		t.Errorf("the last one says %q and has %q", d.phone.toast(), rowsOf(m))
	}
	d.hit(id, settingsView(refOf("north"), settings.Shown, switchOff))
	if d.phone.toast() != "Es la única cuenta" || !d.isOn(t, 0, settings.Shown) {
		t.Errorf("hiding the only one says %q", d.phone.toast())
	}
}

func TestDamagedSettingsShowTheAccount(t *testing.T) {
	t.Parallel()
	d, _ := openMenu(t)
	d.turn(t, 1, settings.Shown, false)
	if err := os.WriteFile(filepath.Join(d.at(1).Dir, settings.File), []byte(`{"shown":{"off":tr`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, m := d.menu(t)
	wants(t, m.text, "<b>south</b>", settingsGone)
}

func TestWhatRingsWhileHidden(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	round := d.watched(t, 1)
	old := time.Now().Add(-time.Hour)
	round(said("0", old, ""))
	d.shops[1].offers = map[string]wallapop.Offer{offerID: openOffer()}
	round(said("1", old.Add(time.Minute), offerID))
	card := d.phone.last(t)

	d.turn(t, 1, settings.Shown, false)
	d.set(func(o *wallapop.Offer) { o.Price.Amount = 110 })
	round(said("3", old.Add(3*time.Minute), ""), said("2", old.Add(2*time.Minute), offerID))
	d.expectChat(t, 1)
	wants(t, d.phone.message(card.id).text, "110 €")
	d.reply(7, card.id, "hello")
	d.hit(card.id, d.question(t, card.id, "Aceptar"))
	d.expectDone(t, "send c: hello", "accept "+offerID)

	sale := wallapop.ChatMessage{ID: "4", Kind: "delivery_generic", Text: "¡Has hecho una venta!", At: time.Now()}
	round(sale)
	wants(t, d.phone.last(t).text, "¡Has hecho una venta!")

	before := d.phone.last(t).id
	d.turn(t, 1, settings.Shown, true)
	round(said("5", old.Add(4*time.Minute), ""))
	if got := d.phone.last(t); got.id != before {
		t.Errorf("what came while hidden rang: %s", got.text)
	}
	round(said("6", time.Now(), ""))
	wants(t, d.phone.last(t).text, "text 6")
}

func TestALooseTextIsNotForAHiddenAccount(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	card := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: person("c2", "Bea", "Bike", 5), Messages: texts("hi")})
	d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: person("c1", "Ana", "Desk", 5), Messages: texts("hi")})
	d.turn(t, 1, settings.Shown, false)
	d.reply(7, 0, "at five")
	if got := rowsOf(d.phone.last(t)); !slices.Equal(got, []string{"Ana, Desk, north", "🚫 Para nadie", "💬 Otra persona"}) {
		t.Errorf("it offers %q", got)
	}
	d.reply(8, card.id, "at six")
	d.expectDone(t, "send c2: at six")
}

func TestHolidaysOfAHiddenAccount(t *testing.T) {
	t.Parallel()
	d, id := openMenu(t)
	d.turn(t, 1, settings.Shown, false)
	if got := rowsOf(d.openHolidays(t, id)); !slices.Equal(got, []string{"north", "Todas", "‹ Volver"}) {
		t.Errorf("it offers %q", got)
	}
	wants(t, d.through(t, id, "Todas", "7 días").text, "en <b>north</b> y <b>south</b>")
	d.tap(t, id, "Sí")
	for n, shop := range d.shops {
		if len(shop.done()) != 1 {
			t.Errorf("the account %d did %v", n, shop.done())
		}
	}
}

func TestThePassesOfAHiddenAccount(t *testing.T) {
	b, l, c := newBot(t)
	a := b.at(0)
	if err := a.Settings.Set(settings.Shown, false); err != nil {
		t.Fatal(err)
	}
	press(l, viewRenew)
	if text, _ := c.last(); strings.Contains(text, "N O.") {
		t.Errorf("the button of the menu went over a hidden account: %s", text)
	}
	if res := onePass(t.Context(), b.cfg, b.accounts, a, b.log, daily); len(res.Reactivated) != 1 {
		t.Errorf("the daily pass came back as %+v", res)
	}
}

func (d *desk) command(t *testing.T, text string) {
	t.Helper()
	d.l.Handle(t.Context(), telegram.Update{Message: &telegram.Message{MessageID: 900, Text: text, Chat: telegram.Chat{ID: 42}, Date: time.Now().Unix()}})
	d.lanes.Wait()
}
