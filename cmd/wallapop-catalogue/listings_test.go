package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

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
	id, err := d.fresh(t.Context(), "42", 0, d.homePanel())
	if err != nil {
		t.Fatal(err)
	}
	d.tap(t, id, "south")
	return d, id
}

func TestReserveAndUnreserve(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 2)
	d.tap(t, id, "Thing <1>")
	m := d.tap(t, id, "Reservar")
	wants(t, m.text, "Reservado")
	m = d.tap(t, id, "Quitar reserva")
	wants(t, m.text, "Activo")
	if got := d.shops[1].done(); !slices.Equal(got, []string{"reserve item1 true", "reserve item1 false"}) {
		t.Errorf("did %v", got)
	}
}

func TestListingsWorkDuringAPass(t *testing.T) {
	d, id := withItems(t, 1)
	passing.Lock()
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
	p := d.deleteAll(t.Context(), 1, confirmed)
	wants(t, p.text, "0 anuncios borrados",
		"Thing &lt;0&gt;, 10 €: ya no estaba", "Thing &lt;1&gt;, 10 €: ha cambiado",
		"Thing &lt;2&gt;, 10 €: answered &lt;500&gt;", "Thing &lt;3&gt;, 10 €: la sesión no vale", "Thing &lt;4&gt;, 10 €: sin intentar")
	if got := shop.done(); !slices.Equal(got, []string{"delete item2", "delete item3"}) {
		t.Errorf("did %v", got)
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
	for _, old := range []string{stale, strings.Replace(stale, viewDeleteAsk, viewDeleteYes, 1), "x:1:nothing:0", "x:1::99"} {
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
	d, id := withItems(t, listingsShown)
	for i := range d.shops[1].items {
		d.shops[1].items[i].Title += strings.Repeat("ñ", 300)
	}
	d.tap(t, id, "Actualizar")
	d.tap(t, id, "Borrar varios")
	for i := range deletesAtOnce + 1 {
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
	sel := newSelection(d.shops[1].items)
	sel.ticked["item0"] = true
	for name, p := range map[string]panel{
		"home": d.homePanel(), "talks": d.talksPanel(1, []wallapop.Conversation{chat}), "talk": d.talkPanel(1, chat, sel.at),
		"account": d.accountPanel(1, d.shops[1].items), "item": itemPanel(1, d.shops[1].items[0]),
		"pick": d.pickPanel(1, *sel), "confirm": d.confirmDelete(1, *sel),
	} {
		for _, row := range p.keys.Rows {
			for _, b := range row {
				if len(b.Data) > telegram.DataLimit || !strings.HasPrefix(b.Data, prefix) || (b.Data == "" && b.URL == "") {
					t.Errorf("%s: button %q carries %q", name, b.Text, b.Data)
				}
			}
		}
	}
}
