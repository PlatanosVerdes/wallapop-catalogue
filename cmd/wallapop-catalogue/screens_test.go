package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

var update = flag.Bool("update", false, "write testdata/screens.txt again")

// film writes down the screens as the owner sees them.
type film struct {
	*testing.T
	strings.Builder
}

var (
	boldTags  = regexp.MustCompile(`</?b>`)
	years     = regexp.MustCompile(`\d{2}/\d{2}/\d{4}`)
	dates     = regexp.MustCompile(`\d{2}/\d{2}`)
	talkDays  = regexp.MustCompile(`\d{1,2}/\d{1,2}(/\d{2})?  `)
	hours     = regexp.MustCompile(`((hoy|ayer) )?\d{2}:\d{2}`)
	firstWord = regexp.MustCompile(`^[^\p{L}\p{N}]*(\p{Ll}+)`)
	afterStop = regexp.MustCompile(`[:.] +\p{Ll}`)
	colours   = map[string]string{green: "{green}", red: "{red}", blue: "{blue}"}
)

func (f *film) shot(name string, m shown) {
	f.Helper()
	if text := lowercase(m); text != "" {
		f.Errorf("%s has no capital in %q", name, text)
	}
	f.fits(name, m)
	text := html.UnescapeString(tags.ReplaceAllString(boldTags.ReplaceAllString(m.text, "**"), ""))
	for _, row := range m.keys.Rows {
		text += "\n"
		for i, b := range row {
			if i > 0 {
				text += " "
			}
			text += "[" + b.Text + "]" + colours[b.Style]
			if b.URL != "" {
				text += "{link}"
			}
		}
	}
	text = talkDays.ReplaceAllString(text, "d/m  ")
	text = dates.ReplaceAllString(years.ReplaceAllString(text, "dd/mm/yyyy"), "dd/mm")
	fmt.Fprintf(f, "== %s\n%s\n\n", name, hours.ReplaceAllString(text, "hh:mm"))
}

// thirdRow is how wide a label can be in a third of a row, see halfRow.
const thirdRow = 12

// fits checks that no label is cut on a phone, and that there is one blue button at most.
func (f *film) fits(name string, m shown) {
	f.Helper()
	blues := 0
	for _, row := range m.keys.Rows {
		for _, b := range row {
			if b.Style == blue {
				blues++
			}
			if limit := map[int]int{2: halfRow, 3: thirdRow}[len(row)]; len(row) > 1 && width(b.Text) > limit {
				f.Errorf("%s cuts %q", name, b.Text)
			}
		}
	}
	if blues > 1 {
		f.Errorf("%s has %d blue buttons", name, blues)
	}
}

// lowercase finds a sentence, a label or a toast that does not begin with a capital. The names of the test
// accounts are the owner's.
func lowercase(m shown) string {
	starts := []string{m.text}
	for _, row := range m.keys.Rows {
		for _, b := range row {
			starts = append(starts, b.Text)
		}
	}
	for i, text := range starts {
		starts[i] = html.UnescapeString(tags.ReplaceAllString(text, ""))
	}
	starts = append(starts, strings.Split(starts[0], "\n")...)
	for _, text := range starts {
		if first := firstWord.FindStringSubmatch(text); first != nil && !slices.Contains([]string{"north", "south"}, first[1]) {
			return text
		}
		if afterStop.MatchString(text) {
			return text
		}
	}
	return ""
}

func (f *film) toast(d *desk) {
	f.Helper()
	if text := lowercase(shown{text: d.phone.toast()}); text != "" {
		f.Errorf("the toast %q has no capital", text)
	}
	fmt.Fprintf(f, "(toast) %s\n\n", d.phone.toast())
}

// over presses a button of a message that hangs from another.
func (d *desk) over(t *testing.T, id int64, label string, theirs *telegram.Message) shown {
	t.Helper()
	m := d.phone.message(id)
	d.l.Handle(context.Background(), telegram.Update{CallbackQuery: &telegram.CallbackQuery{ID: "q", Data: m.button(t, label), Message: &telegram.Message{
		MessageID: id, Text: html.UnescapeString(tags.ReplaceAllString(m.text, "")), Chat: telegram.Chat{ID: 42}, ReplyTo: theirs,
	}}})
	d.lanes.Wait()
	return d.phone.message(id)
}

func person(chat, who, item string, price float64) wallapop.Conversation {
	c := talkOf(chat)
	c.With, c.Item, c.Price.Amount = who, item, price
	return c
}

func (d *desk) sessions(t *testing.T, days ...int) {
	t.Helper()
	for n, left := range days {
		sess := session.New("a.b.c.d.e")
		sess.Expires = time.Now().Add(time.Duration(left)*24*time.Hour + time.Hour)
		if err := d.at(n).Store.Save(sess); err != nil {
			t.Fatal(err)
		}
	}
}

func (d *desk) passed(t *testing.T, n int, res reactivate.Result) {
	t.Helper()
	if err := reactivate.SaveResult(d.at(n).Dir, res); err != nil {
		t.Fatal(err)
	}
}

// stocked has listings in every state in the north, and enough in the south for two pages.
func stocked(t *testing.T) *desk {
	t.Helper()
	d := newDesk(t)
	d.cfg.Inbox = true
	d.sessions(t, 41, 23)
	flag, euros := &wallapop.Flag{Flag: true}, func(n float64) wallapop.Price { return wallapop.Price{Amount: n, Currency: "EUR"} }
	d.shops[0].items = []wallapop.Item{
		{ID: "lamp", Title: "Lámpara", Price: euros(12)},
		{ID: "chair", Title: "Silla", Price: euros(15), Reserved: flag},
		{ID: "table", Title: "Mesa", Price: euros(40), Expired: flag},
		{ID: "shelf", Title: "Estantería", Price: euros(30), Expired: flag},
		{ID: "sofa", Title: "Sofá", Price: euros(90), LimitStatus: "listing_limit_exceeded"},
	}
	if err := d.at(0).LetGo.Set("shelf", true); err != nil {
		t.Fatal(err)
	}
	for i := range 23 {
		d.shops[1].items = append(d.shops[1].items, wallapop.Item{ID: fmt.Sprint("book", i+1), Title: fmt.Sprint("Libro ", i+1), Price: euros(5)})
	}
	yesterday := time.Now().Add(-24 * time.Hour)
	d.passed(t, 0, reactivate.Result{StartedAt: yesterday, Catalogue: 5, Inactive: 1, Expired: 3, Reactivated: []string{"a", "b"}, LetGo: 1})
	d.passed(t, 1, reactivate.Result{StartedAt: yesterday, Catalogue: 23})
	return d
}

func (d *desk) menu(t *testing.T) (int64, shown) {
	t.Helper()
	id, err := d.fresh(t.Context(), "42", 0, d.homePanel(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	return id, d.phone.message(id)
}

func filmMenu(t *testing.T, f *film) {
	d := stocked(t)
	id, m := d.menu(t)
	f.shot("Menu", m)
	f.shot("Account, listings", d.tap(t, id, "north"))
	f.shot("Listing, expired", d.tap(t, id, "Mesa"))
	d.tap(t, id, "Volver")
	f.shot("Listing, expired and let go", d.tap(t, id, "Estantería"))
	d.tap(t, id, "Volver")
	f.shot("Listing, over the limit", d.tap(t, id, "Sofá"))
	f.shot("Activate, question", d.tap(t, id, "Activar"))
	f.shot("Activated", d.tap(t, id, "Sí, activar"))
	f.toast(d)
	d.tap(t, id, "Volver")
	f.shot("Listing, reserved", d.tap(t, id, "Silla"))
	d.tap(t, id, "Volver")
	f.shot("Listing", d.tap(t, id, "Lámpara"))
	f.shot("Listing, not to be renewed", d.tap(t, id, "Se renueva"))
	f.toast(d)
	d.tap(t, id, "Se renueva")
	f.toast(d)
	f.shot("Delete one, question", d.tap(t, id, "Borrar"))
	d.tap(t, id, "Volver")
	d.tap(t, id, "Volver")
	d.shops[0].actions = wallapop.Actions{wallapop.ActionReserve: false, wallapop.ActionDelete: false}
	f.shot("Listing, locked", d.tap(t, id, "Lámpara"))
	d.shops[0].actions = nil
	d.tap(t, id, "Volver")
	d.tap(t, id, "Menú")
	f.shot("Listings, first page", d.tap(t, id, "south"))
	f.shot("Listings, second page", d.tap(t, id, "Siguientes"))
	f.shot("Delete several", d.tap(t, id, "Borrar varios"))
	d.tap(t, id, "Libro 1,")
	d.tap(t, id, "Siguientes")
	f.shot("Delete several, ticked in two pages", d.tap(t, id, "Libro 12"))
	f.shot("Delete several, question", d.tap(t, id, "Borrar 2"))
	d.shops[1].fail["book12"] = errors.New("answered 500")
	f.shot("Deleted", d.tap(t, id, "Sí, borrar 2"))
	d.shops[1].items = nil
	f.shot("Account without listings", d.reload(id))
	d.shops[1].fail["items"] = errors.New("answered 500")
	f.shot("Listings that cannot be read", d.reload(id))
}

func filmPass(t *testing.T, f *film) {
	b, l, c := newBot(t)
	if err := b.startPass(t.Context(), "42", daily, func(p panel) (int64, error) {
		f.shot("Renewing", shown{text: p.text, keys: *p.keys})
		return 77, nil
	}); err != nil {
		t.Fatal(err)
	}
	l.Lanes.Wait()
	m := shown{}
	m.text, _ = c.last()
	if err := json.Unmarshal([]byte(c.keys), &m.keys); err != nil {
		t.Fatal(err)
	}
	f.shot("Renewed", m)
}

func filmAccounts(t *testing.T, f *film) {
	d := stocked(t)
	id, _ := d.menu(t)
	f.shot("Accounts", d.tap(t, id, "Cuentas"))
	f.shot("Account", d.tap(t, id, "north"))
	for _, press := range []string{"✅ Mensajes", "✅ Ofertas", "✅ Renovar"} {
		m := d.tap(t, id, press)
		if press == "✅ Renovar" {
			f.shot("Account, everything off", m)
		}
		f.toast(d)
	}
	f.shot("New session", d.tap(t, id, "Nueva sesión"))
	f.shot("New session, prompt", d.phone.last(t))
	d.tap(t, id, "Volver")
	f.shot("Remove account, question", d.tap(t, id, "Quitar"))
	d.tap(t, id, "Volver")
	if err := d.book.SetAlert("south", 7); err != nil {
		t.Fatal(err)
	}
	d.tap(t, id, "Volver")
	f.shot("Accounts, a dead session", d.through(t, id, "Menú", "Cuentas"))
	f.shot("Account, a dead session", d.tap(t, id, "south"))
	f.shot("Menu, a dead session", d.through(t, id, "Volver", "Menú"))
}

func filmNewAccount(t *testing.T, f *film) {
	d, id, _ := keyDesk(t)
	d.cfg.Inbox = true
	f.shot("Add account", d.tap(t, id, "Añadir"))
	f.shot("Add account, prompt", d.phone.last(t))
	d.paste(t, 5, pasted("9"))
	f.shot("Add account, question", d.phone.message(id))
	f.shot("Account added", d.tap(t, id, "Sí, añadir"))
	f.toast(d)
	d.tap(t, id, "Nueva sesión")
	d.paste(t, 6, pasted("2"))
	f.shot("New session, of another user", d.phone.message(id))
	d.tap(t, id, "Reintentar")
	d.paste(t, 7, pasted("9"))
	f.shot("New session, changed", d.phone.message(id))
	d.through(t, id, "Volver", "Nueva sesión")
	d.paste(t, 8, pasted("dead"))
	f.shot("New session, refused by Wallapop", d.phone.message(id))
	d.tap(t, id, "Volver")
	d.tap(t, id, "Quitar")
	f.shot("Account removed", d.tap(t, id, "Sí, quitar"))
}

func filmHolidays(t *testing.T, f *film) {
	d := stocked(t)
	id, _ := d.menu(t)
	d.tap(t, id, "Cuentas")
	f.shot("Holidays", d.tap(t, id, "Vacaciones"))
	f.shot("Holidays, all the accounts", d.tap(t, id, "Todas"))
	d.tap(t, id, "Otra fecha")
	f.shot("Holidays, another date", d.phone.message(id))
	f.shot("Holidays, prompt", d.phone.last(t))
	d.tap(t, id, "Cancelar")
	d.tap(t, id, "Otra fecha")
	d.reply(8, d.phone.last(t).id, "32/1")
	f.shot("Holidays, a wrong date", d.phone.message(id))
	f.shot("Holidays, question", d.tap(t, id, "14 días"))
	f.shot("Holidays, set", d.tap(t, id, "Sí, poner"))
	f.shot("Menu, on holiday", d.tap(t, id, "Menú"))
	f.shot("Accounts, on holiday", d.tap(t, id, "Cuentas"))
	d.tap(t, id, "north")
	f.shot("Holidays, one account", d.tap(t, id, "Vacaciones"))
	f.shot("Holidays, over", d.tap(t, id, "Acabar ahora"))
	d.shops[0].fail["set vacation"] = errors.New("answered 500")
	f.shot("Holidays, not changed", d.through(t, id, "Cambiar", "7 días", "Sí"))
}

func filmMessages(t *testing.T, f *film) {
	d := stocked(t)
	now := time.Now()
	ana := person("c1", "Ana", "Mesa", 40)
	ana.Messages = []wallapop.ChatMessage{
		{ID: "2", Kind: "text", Text: "¿Sigue disponible?", At: now},
		{ID: "1", Kind: "text", Text: "Hola, son 40 €", At: now.Add(-time.Hour), Mine: true},
	}
	d.shops[0].talks = []wallapop.Conversation{ana}
	for i := range 12 {
		who := person(fmt.Sprint("t", i), fmt.Sprint("Luis ", i+1), "Libro 3", 5)
		who.Messages = []wallapop.ChatMessage{{ID: "1", Kind: "text", Text: "Vale", At: now.AddDate(0, 0, -i-2), Mine: i != 3}}
		d.shops[1].talks = append(d.shops[1].talks, who)
	}
	id, _ := d.menu(t)
	f.shot("Messages", d.tap(t, id, "Mensajes"))
	f.shot("Messages, second page", d.tap(t, id, "Antiguas"))
	f.shot("Messages without an answer", d.tap(t, id, "Sin responder"))
	d.tap(t, id, "Todas")
	d.shops[1].fail["open"] = errors.New("answered 500")
	f.shot("Messages, an account fails", d.through(t, id, "Menú", "Mensajes"))
	delete(d.shops[1].fail, "open")
	f.shot("Conversation", d.through(t, id, "Reintentar", "Ana"))
	f.shot("Conversation, answering", d.tap(t, id, "Responder"))
	f.shot("Conversation, prompt", d.phone.last(t))
	d.tap(t, id, "Cancelar")

	card := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: ana, Messages: texts("Hola", "¿Sigue disponible?")})
	f.shot("Message", card)
	f.shot("Message, answering", d.tap(t, card.id, "Responder"))
	f.shot("Message, prompt", d.phone.last(t))
	d.tap(t, card.id, "Cancelar")
	d.reply(1, card.id, "Sí, claro")
	f.shot("Message, answered", d.phone.message(card.id))
	d.shops[0].fail["send"] = errors.New("answered 500")
	d.reply(2, card.id, "¿Te viene bien hoy?")
	f.shot("Message, not sent", d.phone.last(t))
	d.reply(3, d.phone.last(t).id, "O mañana")
	f.shot("Message, two not sent", d.phone.last(t))
	delete(d.shops[0].fail, "send")

	late := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: person("c2", "Bea", "Libro 1", 5), Messages: texts("Hola")})
	d.write(4, late.id, "Te lo guardo", now.Add(-3*time.Hour))
	d.lanes.Wait()
	f.shot("Message, answered while the bot was off", d.phone.last(t))
	f.shot("Late answer, question", d.tap(t, d.phone.last(t).id, "Reintentar"))

	bought := person("c3", "Gema", "Bici", 120)
	bought.Mine = false
	card = d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: bought, Messages: texts("Es tuya"), Before: texts("Hola"), Full: true})
	f.shot("Message of a seller, with older ones", card)
	d.shops[0].fail["send"] = wallapop.ErrOutcomeUnknown
	d.reply(5, card.id, "Voy")
	f.shot("Message, in doubt", d.phone.last(t))
}

func filmOffers(t *testing.T, f *film) {
	d := newDesk(t)
	offers := 0
	offer := func(who string) shown {
		offers++
		return d.offerIn(t, 0, who, who, "Mesa", fmt.Sprintf("0b2f3c4d-1111-2222-3333-%012d", offers))
	}
	m := offer("Ana")
	f.shot("Offer", m)
	f.shot("Accept, question", d.tap(t, m.id, "Aceptar"))
	f.shot("Accepted", d.tap(t, m.id, "Sí, aceptar"))
	m = offer("Bea")
	f.shot("Reject, question", d.tap(t, m.id, "Rechazar"))
	f.shot("Rejected", d.tap(t, m.id, "Sí, rechazar"))
	m = offer("Carla")
	f.shot("Counter-offer, asking the price", d.tap(t, m.id, "Proponer"))
	f.shot("Counter-offer, prompt", d.phone.last(t))
	d.reply(1, d.phone.last(t).id, "80")
	f.shot("Counter-offer, a wrong price", d.phone.message(m.id))
	d.tap(t, m.id, "Otro precio")
	d.reply(2, d.phone.last(t).id, "120")
	f.shot("Counter-offer, question", d.phone.message(m.id))
	f.shot("Counter-offer, sent", d.tap(t, m.id, "Sí, proponer"))

	filmOfferStates(t, f)

	p := pendingPurchase()
	p.ExpiresAt = time.Now().Add(50 * time.Hour)
	d.shops[1].purchases = []wallapop.Purchase{p}
	f.shot("Sale", d.notice(t, 1, inbox.Notice{Kind: inbox.Sale, Chat: person("s", "Dani", "Libro 2", 100), Messages: texts("¡Has hecho una venta!")}))
	d.shops[1].purchases = nil
	f.shot("Sale that cannot be found", d.notice(t, 1, inbox.Notice{Kind: inbox.Sale, Chat: person("s2", "Eva", "Libro 4", 5), Messages: texts("¡Has hecho una venta!")}))
	f.shot("Shipping", d.notice(t, 1, inbox.Notice{Kind: inbox.Shipping, Chat: person("s3", "Fran", "Libro 5", 5), Messages: texts("Ya puedes preparar el paquete")}))
}

func filmOfferStates(t *testing.T, f *film) {
	for _, state := range []struct {
		name   string
		change func(*wallapop.Offer)
	}{
		{"Offer, the other one has to answer", func(o *wallapop.Offer) { o.Accept, o.Decline, o.Counter = false, false, false }},
		{"Offer, expired", func(o *wallapop.Offer) {
			o.Status, o.Accept, o.Decline, o.Counter = "Oferta caducada", false, false, false
		}},
		{"Offer, bought", func(o *wallapop.Offer) {
			o.Status, o.Accept, o.Decline, o.Counter = "Oferta canjeada", false, false, false
		}},
		{"Offer, unknown status", func(o *wallapop.Offer) {
			o.Status, o.Accept, o.Decline, o.Counter = "En revisión", false, false, false
		}},
		{"Offer, several listings and no counter-offer", func(o *wallapop.Offer) { o.Items, o.Counter = 3, false }},
	} {
		d, _ := withOffer(t)
		d.set(state.change)
		d.offerSays(t, offerText)
		f.shot(state.name, d.phone.last(t))
	}
	d := newDesk(t)
	d.offerSays(t, offerText)
	f.shot("Offer that cannot be read", d.phone.last(t))
	for _, end := range []struct {
		name string
		fail error
	}{
		{"Rejection refused by Wallapop", errors.New("answered 409")}, {"Rejection in doubt", wallapop.ErrOutcomeUnknown},
	} {
		d, m := withOffer(t)
		d.shops[1].fail["decline"] = end.fail
		f.shot(end.name, d.through(t, m.id, "Rechazar", "Sí"))
	}
	d, m := withOffer(t)
	d.tap(t, m.id, "Aceptar")
	d.set(func(o *wallapop.Offer) { o.Price.Amount = 70 })
	d.tap(t, m.id, "Sí")
	f.shot("Offer changed before the yes", d.phone.last(t))
	f.toast(d)
	d, m = withOffer(t)
	d.shops[1].onAnswer = func() { d.set(func(o *wallapop.Offer) { o.Price.Amount = 70 }) }
	f.shot("Accepted at another price", d.through(t, m.id, "Aceptar", "Sí"))
}

func filmBuying(t *testing.T, f *film) {
	d, talk := withSeller(t, t.TempDir(), &phone{})
	f.shot("Message of a seller", talk)
	d.tap(t, talk.id, makeBid)
	f.shot("Offer to make, prompt", d.phone.last(t))
	d.reply(1, d.phone.last(t).id, "6")
	f.shot("Offer to make, a wrong price", d.phone.message(talk.id))
	d.tap(t, talk.id, "Volver")
	ask := d.bids(t, talk.id, "7")
	f.shot("Offer to make, question", ask)
	d.sells(9)
	f.shot("Offer to make, the price changed", d.tap(t, ask.id, "Sí"))
	f.toast(d)
	f.shot("Offer made", d.tap(t, ask.id, "Sí"))
	f.toast(d)
	id := d.made()[0].ID
	d.sellerSays(t, id, "Contraoferta", func(o *wallapop.Offer) {
		o.Price, o.Status, o.Accept, o.Decline, o.Counter = inEuros(8), "", true, true, true
	})
	m := d.phone.last(t)
	f.shot("Offer made, the seller proposes", m)
	f.shot("Offer made, accept the counter-offer, question", d.tap(t, m.id, "Aceptar"))
	d.tap(t, m.id, "Volver")
	d.tap(t, m.id, "Proponer")
	f.shot("Offer made, counter-offer, prompt", d.phone.last(t))
	d.reply(2, d.phone.last(t).id, "7,50")
	f.shot("Offer made, counter-offer, question", d.phone.message(m.id))
	d.sellerSays(t, id, "Oferta aceptada", func(o *wallapop.Offer) {
		o.Status, o.Accept, o.Decline, o.Counter = "Oferta aceptada", false, false, false
	})
	f.shot("Offer made, accepted", d.phone.last(t))
	d.sellerSays(t, id, "Oferta rechazada", func(o *wallapop.Offer) { o.Status = "Oferta rechazada" })
	f.shot("Offer made, rejected", d.phone.last(t))

	for _, end := range []struct {
		name string
		fail error
	}{
		{"Offer to make, refused by Wallapop", errors.New("answered 409")}, {"Offer to make, in doubt", wallapop.ErrOutcomeUnknown},
	} {
		d, talk := withSeller(t, t.TempDir(), &phone{})
		d.shops[1].fail["bid"] = end.fail
		ask := d.bids(t, talk.id, "7")
		f.shot(end.name, d.tap(t, ask.id, "Sí"))
	}

	d = buying(t, t.TempDir(), &phone{})
	d.write(3, 0, bikeLink, time.Now())
	d.lanes.Wait()
	m = d.phone.last(t)
	f.shot("Pasted listing", m)
	d.tap(t, m.id, "Ofrecer con south")
	f.shot("Pasted listing, prompt", d.phone.last(t))
	d.reply(4, d.phone.last(t).id, "7")
	f.shot("Pasted listing, question", d.phone.message(m.id))
	f.shot("Pasted listing, offer made", d.tap(t, m.id, "Sí"))
	d.shops[0].terms = nil
	d.shops[1].terms = map[string]wallapop.Terms{"bike": {Price: inEuros(10), HasOffer: true}}
	d.write(7, 0, bikeLink, time.Now())
	d.lanes.Wait()
	f.shot("Pasted listing with an open offer", d.phone.last(t))
	d.shops[1].terms = nil
	d.write(5, 0, bikeLink, time.Now())
	d.lanes.Wait()
	f.shot("Pasted listing without offers", d.phone.last(t))
	d.write(6, 0, bikeLink+" https://wallapop.com/item/mesa-2", time.Now())
	d.lanes.Wait()
	f.shot("Two pasted listings", d.phone.last(t))
}

func filmLoose(t *testing.T, f *film) {
	d := newDesk(t)
	for n, chat := range []wallapop.Conversation{person("c1", "Ana", "Mesa", 40), person("c2", "Bea", "Libro 1", 5)} {
		d.notice(t, n, inbox.Notice{Kind: inbox.Message, Chat: chat, Messages: texts("Hola")})
	}
	theirs := &telegram.Message{MessageID: 7, Text: "Sí, a las cinco"}
	d.reply(7, 0, theirs.Text)
	hint := d.phone.last(t)
	f.shot("Text to nobody", hint)
	f.shot("Text to nobody, question", d.over(t, hint.id, "Ana", theirs))
	d.over(t, hint.id, "Sí, enviar", theirs)
	f.shot("Text to nobody, sent", d.phone.last(t))
	f.toast(d)
	d.reply(8, 0, "")
	f.shot("Photo", d.phone.last(t))
	d.reply(9, 0, "/nada")
	f.shot("Unknown command", d.phone.last(t))
}

func filmWarnings(t *testing.T, f *film) {
	d := newDesk(t)
	d.cfg.Inbox = true
	chat := person("c", "Ana", "Mesa", 40)
	warn := func(name string, trouble inbox.Trouble, chat *wallapop.Conversation) {
		if err := d.warn(t.Context(), d.at(1), trouble, chat); err != nil {
			t.Fatal(err)
		}
		f.shot(name, d.phone.last(t))
	}
	warn("Warning, a dead session", inbox.SessionRejected, nil)
	alert := d.phone.last(t).id
	d.sessionBack(t.Context(), d.at(1))
	d.lanes.Wait()
	f.shot("Warning, the session is back", d.phone.message(alert))
	warn("Warning, messages may be missing", inbox.MemoryLost, nil)
	warn("Warning, unreadable", inbox.NotReadable, nil)
	warn("Warning, unreadable in a conversation", inbox.NotReadable, &chat)
	for _, lost := range []struct{ file, name string }{{"let_expire.json", "Warning, the list was lost"}, {"settings.json", "Warning, the settings were lost"}} {
		if err := os.WriteFile(filepath.Join(d.at(1).Dir, lost.file), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		d.tellLost(t.Context())
		f.shot(lost.name, d.phone.last(t))
	}
	d.press(d.phone.last(t).id, settingsView(refOf("south")))
	d.lanes.Wait()
	f.shot("Account, damaged settings", d.phone.last(t))
}

func filmSingle(t *testing.T, f *film) {
	d := stocked(t)
	d.accounts = only(t, d.botState)
	id, m := d.menu(t)
	f.shot("One account, menu", m)
	f.shot("One account, settings", d.tap(t, id, "Cuenta"))
}

func filmHidden(t *testing.T, f *film) {
	d := stocked(t)
	id, _ := d.menu(t)
	d.through(t, id, "Cuentas", "south")
	f.shot("Account, hidden", d.tap(t, id, "Ocultar"))
	f.toast(d)
	f.shot("Accounts, one hidden", d.tap(t, id, "Volver"))
	f.shot("Holidays, one account hidden", d.tap(t, id, "Vacaciones"))
	f.shot("Menu, one account hidden", d.through(t, id, "Volver", "Menú"))
	d.through(t, id, "Cuentas", "north", "Ocultar", "Volver")
	f.shot("Menu, every account hidden", d.tap(t, id, "Menú"))
	d.through(t, id, "Cuentas", "north", "Mostrar")
	f.toast(d)
	d.turn(t, 0, settings.Shown, false)
	d.accounts = only(t, d.botState)
	_, m := d.menu(t)
	f.shot("One account, menu while hidden", m)
	f.shot("One account, hidden", d.tap(t, m.id, "Cuenta"))
}

// through presses one button after another.
func (d *desk) through(t *testing.T, id int64, labels ...string) shown {
	t.Helper()
	for _, label := range labels {
		d.tap(t, id, label)
	}
	return d.phone.message(id)
}

func TestTheScreens(t *testing.T) {
	f := &film{T: t}
	filmMenu(t, f)
	filmPass(t, f)
	filmAccounts(t, f)
	filmNewAccount(t, f)
	filmHolidays(t, f)
	filmMessages(t, f)
	filmOffers(t, f)
	filmBuying(t, f)
	filmLoose(t, f)
	filmWarnings(t, f)
	filmSingle(t, f)
	filmHidden(t, f)
	path := filepath.Join("testdata", "screens.txt")
	if *update {
		if err := os.WriteFile(path, []byte(f.Builder.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Builder.String() != string(want) {
		t.Errorf("the screens changed, see them with -update:\n%s", f)
	}
	for _, never := range []string{"·", "•"} {
		if strings.Contains(f.Builder.String(), never) {
			t.Errorf("a screen has %q", never)
		}
	}
}
