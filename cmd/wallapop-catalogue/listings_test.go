package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

func withItems(t *testing.T, n int) (*desk, int64) {
	t.Helper()
	d := newDesk(t)
	for i := range n {
		d.shops[1].items = append(d.shops[1].items, wallapop.Item{
			ID: fmt.Sprint("item", i), Title: fmt.Sprint("Thing <", i, ">"), Slug: fmt.Sprint("thing-", i), Price: wallapop.Price{Amount: 10},
		})
	}
	id, err := d.fresh(t.Context(), "42", 0, d.homePanel(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	d.tap(t, id, "south")
	return d, id
}

// reload reads the listings of the south again.
func (d *desk) reload(id int64) shown {
	d.hit(id, "u:"+refOf("south"))
	return d.phone.message(id)
}

func renewButton(n int) string { return []string{"⬜ Se renueva", "Renovar"}[n] }

func TestReserveAndUnreserve(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 2)
	d.tap(t, id, "Thing <1>")
	m := d.tap(t, id, "Reservar")
	wants(t, m.text, "10 €, reservado")
	m = d.tap(t, id, "Quitar reserva")
	if !strings.HasSuffix(m.text, "10 €") || !m.has("Reservar") {
		t.Errorf("it shows %+v", m)
	}
	if got := d.shops[1].done(); !slices.Equal(got, []string{"reserve item1 true", "reserve item1 false"}) {
		t.Errorf("did %v", got)
	}
}

func TestListingsWorkDuringAPass(t *testing.T) {
	d, id := withItems(t, 1)
	passing.Lock(t.Context())
	defer passing.Unlock()
	d.tap(t, id, "Thing <0>")
	d.tap(t, id, "Reservar")
	if got := d.shops[1].done(); len(got) != 1 {
		t.Errorf("did %v", got)
	}
}

func TestDeletingSeveralWithAPartialFailure(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 5)
	d.tap(t, id, "Borrar varios")
	for _, i := range []int{0, 1, 2, 4} {
		d.tap(t, id, fmt.Sprintf("Thing <%d>", i))
	}
	d.tap(t, id, "Thing <4>")
	ask := d.tap(t, id, "Borrar 3")
	wants(t, ask.text, "¿Borrar 3 anuncios de <b>south</b>?", "Thing &lt;0&gt;", "Thing &lt;1&gt;", "Thing &lt;2&gt;", "No se puede deshacer")
	if strings.Contains(ask.text, "&lt;4&gt;") || len(d.shops[1].done()) != 0 {
		t.Fatalf("asks %q after %v", ask.text, d.shops[1].done())
	}

	d.shops[1].fail["item1"] = errors.New("answered 500")
	yes := ask.button(t, "Sí")
	d.press(id, yes)
	d.press(id, yes)
	d.lanes.Wait()
	if got := d.shops[1].done(); !slices.Equal(got, []string{"delete item0", "delete item1", "delete item2"}) {
		t.Errorf("did %v", got)
	}
	d.shops[1].mu.Lock()
	left := len(d.shops[1].items)
	d.shops[1].mu.Unlock()
	if left != 3 {
		t.Errorf("%d listings left, want 3", left)
	}
}

func TestTheDeletionReport(t *testing.T) {
	t.Parallel()
	d, _ := withItems(t, 5)
	shop := d.shops[1]
	confirmed := slices.Clone(shop.items)
	shop.items = shop.items[1:]
	shop.items[0].Price.Amount = 99
	shop.fail["item2"] = errors.New("answered <500>")
	shop.fail["item3"] = wallapop.ErrUnauthorized
	id := d.phone.last(t).id
	if err := d.startDeletion(t.Context(), d.at(1), id, "x", confirmed); err != nil {
		t.Fatal(err)
	}
	d.lanes.Wait()
	wants(t, d.phone.message(id).text, "nada borrado",
		"Thing &lt;0&gt;, 10 €: Ya no estaba", "Thing &lt;1&gt;, 10 €: Ha cambiado",
		"Thing &lt;2&gt;, 10 €: Answered &lt;500&gt;", "Thing &lt;3&gt;, 10 €: La sesión no vale", "Thing &lt;4&gt;, 10 €: Sin intentar")
	if got := shop.done(); !slices.Equal(got, []string{"delete item2", "delete item3"}) {
		t.Errorf("did %v", got)
	}
}

// confirming gets to the last question for the first listing of the south.
func confirming(t *testing.T, listings int) (d *desk, id int64, yes string) {
	t.Helper()
	d, id = withItems(t, listings)
	d.tap(t, id, "Borrar varios")
	d.tap(t, id, "Thing <0>")
	return d, id, d.tap(t, id, "Borrar 1").button(t, "Sí")
}

func TestASecondYesChangesNothing(t *testing.T) {
	t.Parallel()
	d, id, yes := confirming(t, 2)
	d.shops[1].deleting = make(chan struct{})
	d.press(id, yes)
	d.press(id, yes)
	d.press(id, "d:"+refOf("south"))
	refused := func() (n int) {
		d.phone.set(func(p *phone) {
			for _, toast := range p.toasts {
				if toast == "Ya se están borrando" {
					n++
				}
			}
		})
		return n
	}
	for deadline := time.Now().Add(5 * time.Second); refused() < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the presses after the first yes were told %q", d.phone.toast())
		}
	}
	wants(t, d.phone.message(id).text, "Borrando 1 anuncio…")
	close(d.shops[1].deleting)
	d.lanes.Wait()
	d.press(id, yes)
	d.lanes.Wait()
	wants(t, d.phone.toast(), "Ya está hecho")
	wants(t, d.phone.message(id).text, "1 anuncio borrado")
	if got := d.shops[1].done(); !slices.Equal(got, []string{"delete item0"}) {
		t.Errorf("did %v", got)
	}
}

func TestTheDeletionReportArrives(t *testing.T) {
	t.Parallel()
	t.Run("in a new message", func(t *testing.T) {
		t.Parallel()
		d, id, yes := confirming(t, 1)
		d.phone.set(func(p *phone) { p.refuses = "borrado" })
		d.press(id, yes)
		d.lanes.Wait()
		if left := d.book.PendingDeletions(); len(left) != 1 {
			t.Fatalf("a report nobody got was forgotten: %+v", left)
		}
		d.phone.set(func(p *phone) { p.refuses, p.frozen = "", true })
		d.tellPending(t.Context())
		d.tellPending(t.Context())
		d.lanes.Wait()
		if last := d.phone.last(t); last.id == id || !strings.Contains(last.text, "1 anuncio borrado") || d.phone.count() != 2 {
			t.Errorf("the chat ends with %+v", last)
		}
		if got := d.shops[1].done(); len(got) != 1 {
			t.Errorf("did %v", got)
		}
	})
	t.Run("after a restart halfway", func(t *testing.T) {
		t.Parallel()
		dir, p := t.TempDir(), &phone{}
		d := openDesk(t, dir, p)
		if _, err := d.fresh(t.Context(), "42", 0, d.homePanel(t.Context())); err != nil {
			t.Fatal(err)
		}
		if err := d.book.AddDeletion(inbox.Deletion{ID: "x", Account: "south", Message: 1000, Items: []inbox.Deleted{
			{ID: "1", Title: "One", State: inbox.Gone}, {ID: "2", Title: "Two", State: inbox.Trying},
			{ID: "3", Title: "Three", State: inbox.Trying}, {ID: "4", Title: "Four"},
		}}); err != nil {
			t.Fatal(err)
		}
		d = openDesk(t, dir, p)
		d.shops[1].items = []wallapop.Item{{ID: "3", Title: "Three"}, {ID: "4", Title: "Four"}}
		d.settleUnfinished()
		d.tellPending(t.Context())
		d.lanes.Wait()
		m := p.message(1000)
		wants(t, m.text, "2 anuncios borrados", "reiniciado a medias", "Sin borrar:\nThree", "\nFour, 0 €: Sin intentar")
		if strings.Contains(m.text, "Two") || len(d.shops[1].done()) != 0 || len(d.book.PendingDeletions()) != 0 {
			t.Errorf("did %v and told:\n%s", d.shops[1].done(), m.text)
		}
	})
	t.Run("after a restart with all done", func(t *testing.T) {
		t.Parallel()
		dir, p := t.TempDir(), &phone{}
		d := openDesk(t, dir, p)
		if _, err := d.fresh(t.Context(), "42", 0, d.homePanel(t.Context())); err != nil {
			t.Fatal(err)
		}
		if err := d.book.AddDeletion(inbox.Deletion{ID: "x", Account: "south", Message: 1000, Items: []inbox.Deleted{
			{ID: "1", Title: "One", State: inbox.Gone}, {ID: "2", Title: "Two", State: inbox.Kept},
		}}); err != nil {
			t.Fatal(err)
		}
		d = openDesk(t, dir, p)
		d.settleUnfinished()
		d.tellPending(t.Context())
		d.lanes.Wait()
		report := p.last(t).text
		wants(t, report, "1 anuncio borrado", "Sin borrar:\nTwo")
		if strings.Contains(report, "reiniciado") {
			t.Errorf("a finished deletion reads as cut:\n%s", report)
		}
	})
	t.Run("without knowing", func(t *testing.T) {
		t.Parallel()
		d, id, yes := confirming(t, 1)
		d.shops[1].fail["item0"] = errors.New("cut")
		d.shops[1].onDelete = func() { d.shops[1].fail["items"] = errors.New("answered 502") }
		d.press(id, yes)
		d.lanes.Wait()
		wants(t, d.phone.message(id).text, "nada borrado", "Compruébalos en Wallapop", "Thing &lt;0&gt;")
	})
}

func TestAStopLeavesTheRestUntouched(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 3)
	ctx, cancel := context.WithCancel(t.Context())
	d.shops[1].onDelete = func() {
		// Read as a restart would, had it been killed here.
		book, err := inbox.OpenBook(d.cfg.DataDir)
		if err != nil {
			t.Error(err)
		}
		if left := book.PendingDeletions(); len(left) != 1 || left[0].Items[0].State != inbox.Trying {
			t.Errorf("a kill during the call would leave %+v", left)
		}
		cancel()
	}
	if err := d.startDeletion(ctx, d.at(1), id, "x", d.shops[1].items); err != nil {
		t.Fatal(err)
	}
	d.lanes.Wait()
	if got := d.shops[1].done(); !slices.Equal(got, []string{"delete item0"}) {
		t.Errorf("did %v", got)
	}
	wants(t, d.phone.message(id).text, "1 anuncio borrado", "Thing &lt;1&gt;, 10 €: Sin intentar", "Thing &lt;2&gt;, 10 €: Sin intentar")
}

func TestWhatWasDoneIsToldWhenTheListFails(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 1)
	d.tap(t, id, "Thing <0>")
	d.shops[1].fail["items"] = errors.New("answered 502")
	m := d.tap(t, id, "Reservar")
	wants(t, m.text, "Reservado", "No he podido releer la lista")
	wants(t, d.phone.toast(), "Reservado")
	delete(d.shops[1].fail, "items")
	d.press(id, "a:"+refOf("south"))
	d.lanes.Wait()
	if !d.phone.message(id).has("🔖 Thing <0>") {
		t.Errorf("the old list is still shown: %+v", d.phone.message(id).keys)
	}
}

func TestAnOldSelectionAsksAgain(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 3)
	d.tap(t, id, "Borrar varios")
	picked := d.tap(t, id, "Thing <0>")
	stale := picked.button(t, "Borrar 1")

	d.shops[1].items[0].Title = "Renamed"
	m := d.tap(t, id, "Borrar 1")
	wants(t, d.phone.toast(), pickAgain)
	if m.has("Sí, borrar") || m.has("✅") || !m.has("Renamed") {
		t.Errorf("shows %+v", m.keys)
	}
	for _, old := range []string{stale, strings.Replace(stale, viewDeleteAsk, viewDeleteYes, 1), "x:" + refOf("south") + ":nothing:0", "x:" + refOf("south") + "::99"} {
		d.press(id, old)
		d.lanes.Wait()
		wants(t, d.phone.toast(), pickAgain)
	}

	// The titles have to have been shown for a yes to count.
	picked = d.tap(t, id, "Renamed")
	d.press(id, strings.Replace(picked.button(t, "Borrar 1"), viewDeleteAsk, viewDeleteYes, 1))
	d.lanes.Wait()
	if got := d.shops[1].done(); len(got) != 0 {
		t.Errorf("did %v", got)
	}
}

func TestADeletionFitsTelegram(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, deletesAtOnce+5)
	for i := range d.shops[1].items {
		d.shops[1].items[i].Title += strings.Repeat("ñ", 300)
	}
	d.reload(id)
	d.tap(t, id, "Borrar varios")
	for i := range deletesAtOnce + 1 {
		if i > 0 && i%perPage == 0 {
			d.tap(t, id, "Siguientes")
		}
		d.tap(t, id, fmt.Sprintf("Thing <%d>", i))
	}
	wants(t, d.phone.toast(), "Como mucho 25")
	ask := d.tap(t, id, "Borrar 25")
	if size := telegram.Size(ask.text); size > telegram.TextLimit {
		t.Errorf("the question takes %d", size)
	}
	for i := range d.shops[1].items {
		d.shops[1].fail[fmt.Sprint("item", i)] = errors.New(strings.Repeat("<", 500))
	}
	report := d.tap(t, id, "Sí, borrar 25")
	if size := telegram.Size(strings.ReplaceAll(report.text, "&lt;", "<")); size > telegram.TextLimit {
		t.Errorf("the report takes %d", size)
	}
}

func TestEveryButtonFits(t *testing.T) {
	t.Parallel()
	d, _ := withItems(t, 1)
	long := strings.Repeat("x", 200)
	chat := talkOf(long)
	d.shops[1].talks = []wallapop.Conversation{chat}
	sel := newSelection(d.shops[1].items)
	sel.ticked["item0"] = true
	deal := inbox.Deal{Offer: wallapop.Offer{ID: long, Price: wallapop.Price{Amount: 1e9}, Accept: true, Decline: true, Counter: true}, Question: rand.Text()}
	for name, p := range map[string]panel{
		"home": d.homePanel(t.Context()), "talks": d.talksPanel(t.Context(), 0, false), "talk": d.talkPanel(d.at(1), chat, 0, sel.at),
		"account": d.accountPanel(d.at(1), d.shops[1].items, 0), "item": itemPanel(d.at(1), d.shops[1].items[0], false, nil),
		"pick": d.pickPanel(d.at(1), *sel, 0), "confirm": d.confirmDelete(d.at(1), sel.items, sel.id, itemView(d.at(1), "item0")),
		"card": {keys: d.cardKeys(inbox.Link{Message: 1, Chat: chat, URL: chatsURL, Deal: deal},
			[]inbox.Reply{{Message: math.MaxInt64, State: inbox.Failed}})}, "accept": d.confirmDeal(d.at(1), inbox.Link{Chat: chat, Deal: deal}, pressAccept),
		"decline": d.confirmDeal(d.at(1), inbox.Link{Chat: chat, Deal: deal}, pressDecline),
		"counter": d.confirmCounter(d.at(1), inbox.Link{Chat: chat, Deal: deal}, wallapop.Price{Amount: 1e9}),
	} {
		for _, row := range p.keys.Rows {
			for _, b := range row {
				if len(b.Data) > telegram.DataLimit || (b.Data == "" && b.URL == "") {
					t.Errorf("%s: button %q carries %q", name, b.Text, b.Data)
				}
			}
		}
	}
}

func TestAnInactiveListing(t *testing.T) {
	t.Parallel()
	const refused = "Wallapop no lo ha activado"
	for name, tc := range map[string]struct {
		over  bool
		fail  error
		toast string
		want  []string
		still bool
	}{
		"works":          {toast: "Activado", want: []string{"10 €"}},
		"over the limit": {over: true, toast: "Sigue inactivo", want: []string{refused}, still: true},
		"refused":        {fail: errors.New("answered <409>"), toast: "Sigue inactivo", want: []string{refused, "Answered &lt;409&gt;"}, still: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, id := withItems(t, 3)
			d.shops[1].items[1].LimitStatus = "listing_limit_exceeded"
			d.shops[1].overLimit, d.shops[1].fail["activate"] = tc.over, tc.fail
			list := d.reload(id)
			wants(t, list.text, "2 anuncios activos, 1 inactivo")
			if !list.has("💤 Thing <1>") {
				t.Errorf("the list is %+v", list.keys)
			}
			m := d.tap(t, id, "Thing <1>")
			wants(t, m.text, "inactivo por el límite de anuncios")
			if m.has("Reserv") || m.has("renueva") || !m.has("Borrar") {
				t.Errorf("it offers %+v", m.keys)
			}
			wants(t, d.tap(t, id, "Activar").text, "¿Activar <b>")
			if len(d.shops[1].done()) != 0 {
				t.Fatal("it did not ask")
			}
			d.tap(t, id, "Volver")
			d.tap(t, id, "Activar")
			m = d.tap(t, id, "Sí")
			wants(t, m.text, tc.want...)
			wants(t, d.phone.toast(), tc.toast)
			if m.has("Activar") != tc.still {
				t.Errorf("it offers %+v", m.keys)
			}
			if got := d.shops[1].done(); !slices.Equal(got, []string{"activate item1"}) {
				t.Errorf("did %v", got)
			}
		})
	}
}

func TestWhatWallapopRefusesIsNotOffered(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		actions         wallapop.Actions
		fail            error
		reserve, remove bool
		locked          bool
	}{
		"unknown":      {fail: errors.New("answered 500"), reserve: true, remove: true},
		"not said":     {actions: wallapop.Actions{"edit": true}, reserve: true, remove: true},
		"no reserving": {actions: wallapop.Actions{"edit": true, "reserve": false, "delete": true}, remove: true},
		"no deleting":  {actions: wallapop.Actions{"edit": true, "reserve": true, "delete": false}, reserve: true},
		"nothing":      {actions: wallapop.Actions{"edit": false, "reserve": false, "delete": false, "share": true}, locked: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, id := withItems(t, 2)
			d.shops[1].actions, d.shops[1].fail["actions"] = tc.actions, tc.fail
			m := d.tap(t, id, "Thing <0>")
			if m.has("Reservar") != tc.reserve || m.has("Borrar") != tc.remove || strings.Contains(m.text, "no deja cambiarlo ahora") != tc.locked {
				t.Errorf("it offers %+v\n%s", m.keys, m.text)
			}
			if !slices.Equal(d.shops[1].asked, []string{"item0"}) {
				t.Errorf("asked about %v", d.shops[1].asked)
			}
		})
	}
}

func TestDeletingOneFromItsPage(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 2)
	d.tap(t, id, "Thing <1>")
	wants(t, d.tap(t, id, "Borrar").text, "¿Borrar <b>Thing &lt;1&gt;</b>, 10 €, de <b>south</b>?")
	if len(d.shops[1].done()) != 0 {
		t.Fatal("it did not ask")
	}
	wants(t, d.tap(t, id, "Sí").text, "1 anuncio borrado")
	if got := d.shops[1].done(); !slices.Equal(got, []string{"delete item1"}) {
		t.Errorf("did %v", got)
	}
}

func TestARefusedDeletionSaysSo(t *testing.T) {
	t.Parallel()
	d, id, yes := confirming(t, 1)
	d.shops[1].fail["delete"] = wallapop.ErrForbidden
	d.shops[1].actions = wallapop.Actions{"delete": false}
	d.press(id, yes)
	d.lanes.Wait()
	wants(t, d.phone.message(id).text, "nada borrado", "Thing &lt;0&gt;, 10 €: Wallapop no deja borrarlo")
}
