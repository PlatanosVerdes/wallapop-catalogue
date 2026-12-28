package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

func TestLettingAListingExpire(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 2)
	d.tap(t, id, "Thing <1>")
	m := d.tap(t, id, "✅ Se renueva")
	wants(t, d.phone.toast(), "No se renovará")
	if !m.has("⬜ Se renueva") || !m.has("Reservar") || !m.has("Borrar") {
		t.Errorf("it offers %+v", m.keys)
	}
	list := d.tap(t, id, "‹ Volver")
	if wants(t, list.text, "2 anuncios"); !list.has("Thing <1>") {
		t.Errorf("the list is %+v", list.keys)
	}

	d.tap(t, id, "Thing <1>")
	off := m.button(t, "⬜ Se renueva")
	m = d.tap(t, id, "⬜ Se renueva")
	wants(t, d.phone.toast(), "Se renovará")
	// A second tap does not renew a listing that has not expired.
	d.hit(id, off)
	if !m.has("✅ Se renueva") || d.letGo(d.at(1))["item1"] || len(d.shops[1].done()) != 0 {
		t.Errorf("it offers %+v after %v", m.keys, d.shops[1].done())
	}
}

func TestAnExpiredListingLeftAlone(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 2)
	if err := d.at(1).LetGo.Set("item1", true); err != nil {
		t.Fatal(err)
	}
	d.reload(id)
	d.tap(t, id, "Thing <1>")
	// It expires while its page is open.
	d.shops[1].items[1].Expired = &wallapop.Flag{Flag: true}
	d.shops[1].fail["reactivate"] = errors.New("boom")
	d.tap(t, id, "⬜ Se renueva")
	if d.letGo(d.at(1))["item1"] {
		t.Error("it would not be renewed in the next pass")
	}
	if err := d.at(1).LetGo.Set("item1", true); err != nil {
		t.Fatal(err)
	}
	delete(d.shops[1].fail, "reactivate")
	list := d.tap(t, id, "Reintentar")
	wants(t, list.text, "1 anuncio activo, 1 caducado")
	if !list.has("💤 Thing <1>") {
		t.Errorf("the list is %+v", list.keys)
	}
	m := d.tap(t, id, "Thing <1>")
	wants(t, m.text, "10 €, caducado, no se renueva")
	if m.has("Se renueva") || strings.Contains(m.text, "límite") {
		t.Errorf("it offers %+v", m.keys)
	}
	d.tap(t, id, "Renovar")
	wants(t, d.phone.toast(), "Renovado")
	if got := d.shops[1].done(); !slices.Equal(got, []string{"reactivate item1", "reactivate item1"}) || d.letGo(d.at(1))["item1"] {
		t.Errorf("did %v", got)
	}
}

func TestALostListIsToldOnce(t *testing.T) {
	t.Parallel()
	d := newDesk(t)
	if err := os.WriteFile(filepath.Join(d.at(1).Dir, "let_expire.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.phone.set(func(p *phone) { p.status = 502 })
	d.tellLost(t.Context())
	d.phone.set(func(p *phone) { p.status = 0 })
	d.tellLost(t.Context())
	d.tellLost(t.Context())
	if d.phone.count() != 1 {
		t.Fatalf("told %d times", d.phone.count())
	}
	wants(t, d.phone.last(t).text, "He perdido la lista", "de <b>south</b>", "durante un día")
}

func TestThePassCountsTheOnesLeftAloneApart(t *testing.T) {
	t.Parallel()
	res := reactivate.Result{Catalogue: 6, LetGo: 2, Inactive: 1}
	wants(t, outcome(res), "nada renovado, 2 caducados se quedan así")
	if !res.OK() || strings.Contains(outcome(res), "fallido") {
		t.Error("they read as failures")
	}
	wants(t, outcome(reactivate.Result{Catalogue: 6, Expired: 1, Held: true}), "nada renovado")
	wants(t, outcome(reactivate.Result{Catalogue: 6, Expired: 2, Reactivated: []string{"a"}, Held: true}), "1 de 2", "he parado")
}

func TestADeletedListingIsForgotten(t *testing.T) {
	t.Parallel()
	d, id := withItems(t, 2)
	if err := d.at(1).LetGo.Set("item1", true); err != nil {
		t.Fatal(err)
	}
	d.tap(t, id, "Thing <1>")
	d.tap(t, id, "Borrar")
	d.tap(t, id, "Sí")
	if len(d.shops[1].items) != 1 || d.letGo(d.at(1))["item1"] {
		t.Errorf("%d listings left, and it is remembered: %v", len(d.shops[1].items), d.letGo(d.at(1)))
	}
}
