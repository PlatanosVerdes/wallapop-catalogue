package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const (
	viewReserve     = "k:" // account:listing
	viewUnreserve   = "n:" // account:listing
	viewActivate    = "v:" // account:listing
	viewActivateYes = "c:" // account:listing
	viewLetGo       = "e:" // account:listing
	viewDeleteOne   = "b:" // account:listing

	viewPick       = "d:" // account
	viewTick       = "x:" // account:selection:position
	viewDeleteAsk  = "z:" // account:selection
	viewDeleteYes  = "y:" // account:selection
	deletesAtOnce  = 25
	titleLimit     = 60
	selectionValid = 10 * time.Minute
)

// selection is what is ticked to delete in one account. Its id is in the buttons, so those of an
// older panel, or of before a restart, are told apart.
type selection struct {
	id     string
	at     time.Time
	items  []wallapop.Item
	ticked map[string]bool
	// asked is set once the titles were shown and only yes or no is left.
	asked bool
}

func (s selection) chosen() []wallapop.Item {
	var out []wallapop.Item
	for _, item := range s.items {
		if s.ticked[item.ID] {
			out = append(out, item)
		}
	}
	return out
}

func newSelection(items []wallapop.Item) *selection {
	return &selection{id: rand.Text()[:8], at: time.Now(), items: items, ticked: map[string]bool{}}
}

func sameListing(a, b wallapop.Item) bool {
	return a.ID == b.ID && a.Title == b.Title && a.Price == b.Price && a.IsReserved() == b.IsReserved()
}

func listingLine(item wallapop.Item) string {
	return telegram.Escape(telegram.Cut(item.Title, titleLimit)) + ", " + telegram.Escape(euros(item.Price))
}

const pickAgain = "Los anuncios han cambiado, elige otra vez"

// onSelection takes the presses of the delete panels.
func (b *botState) onSelection(ctx context.Context, press commands.Press, verb string, n int, rest string) (string, error) {
	show := func(p panel) error { return b.show(ctx, press.Chat, press.Message.MessageID, p) }
	restart := func(notice string) (string, error) {
		items, err := b.load(ctx, n)
		if err != nil {
			return "", show(b.errorPanel(n, err))
		}
		sel := newSelection(items)
		b.mu.Lock()
		b.selections[n] = sel
		p := b.pickPanel(n, *sel)
		b.mu.Unlock()
		return notice, show(p)
	}
	id, position, _ := strings.Cut(rest, ":")
	b.mu.Lock()
	last := b.deleting[n]
	b.mu.Unlock()
	switch {
	case last.now:
		return "Ya se están borrando", nil
	case verb == viewPick:
		return restart("")
	case verb == viewDeleteYes && id == last.id:
		return "Ya está hecho", nil
	}

	switch verb {
	case viewTick:
		at, err := strconv.Atoi(position)
		p, notice, ok := b.tick(n, id, at)
		if !ok || err != nil {
			return restart(pickAgain)
		}
		if notice != "" {
			return notice, nil
		}
		return "", show(p)

	case viewDeleteAsk:
		sel, ok := b.takeSelection(n, id, false)
		if !ok {
			return restart(pickAgain)
		}
		chosen := sel.chosen()
		if len(chosen) == 0 {
			return restart("No has marcado ninguno")
		}
		now, err := b.load(ctx, n)
		if err != nil {
			return "", show(b.errorPanel(n, err))
		}
		for _, item := range chosen {
			if current, ok := find(now, item.ID); !ok || !sameListing(item, current) {
				return restart(pickAgain)
			}
		}
		return b.askDelete(n, chosen, show)

	case viewDeleteYes:
		sel, ok := b.takeSelection(n, id, true)
		if !ok {
			return restart(pickAgain)
		}
		return "", b.startDeletion(ctx, n, press.Message.MessageID, sel)
	}
	return "", nil
}

func (b *botState) askDelete(n int, chosen []wallapop.Item, show func(panel) error) (string, error) {
	asked := newSelection(chosen)
	asked.asked = true
	b.mu.Lock()
	busy := b.deleting[n].now
	if !busy {
		b.selections[n] = asked
	}
	b.mu.Unlock()
	if busy {
		return "Ya se están borrando", nil
	}
	return "", show(b.confirmDelete(n, *asked))
}

func (b *botState) tick(n int, id string, at int) (p panel, notice string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sel := b.selections[n]
	if sel == nil || sel.id != id || sel.asked || time.Since(sel.at) > selectionValid || at < 0 || at >= len(sel.items) {
		return panel{}, "", false
	}
	item := sel.items[at].ID
	if !sel.ticked[item] && len(sel.chosen()) == deletesAtOnce {
		return panel{}, fmt.Sprintf("Como mucho %d a la vez", deletesAtOnce), true
	}
	sel.ticked[item] = !sel.ticked[item]
	return b.pickPanel(n, *sel), "", true
}

// takeSelection removes the selection, so it can be used only once.
func (b *botState) takeSelection(n int, id string, asked bool) (selection, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sel := b.selections[n]
	if sel == nil || sel.id != id || sel.asked != asked {
		return selection{}, false
	}
	delete(b.selections, n)
	return *sel, time.Since(sel.at) <= selectionValid
}

func (b *botState) pickPanel(n int, sel selection) panel {
	text := "🗑 ¿Cuáles borro" + b.ofAccount(n) + "?"
	if len(sel.items) == 0 {
		text = "🗑 Sin anuncios"
	}
	if len(sel.items) > listingsShown {
		text += fmt.Sprintf("\nSalen los %d primeros", listingsShown)
	}
	keys, letGo := &telegram.Keyboard{}, b.letGo(n)
	for at, item := range sel.items[:min(len(sel.items), listingsShown)] {
		box := "⬜ "
		if sel.ticked[item.ID] {
			box = "✅ "
		}
		keys.Rows = append(keys.Rows, []telegram.Button{nav(box+itemLabel(item, letGo[item.ID]), fmt.Sprint(viewTick, n, ":", sel.id, ":", at))})
	}
	last := []telegram.Button{nav("‹ Volver", fmt.Sprint(viewAccount, n))}
	if chosen := len(sel.chosen()); chosen > 0 {
		last = append([]telegram.Button{{Text: fmt.Sprintf("🗑 Borrar %d", chosen), Data: fmt.Sprint(viewDeleteAsk, n, ":", sel.id), Style: "danger"}}, last...)
	}
	keys.Rows = append(keys.Rows, last)
	return panel{text: text, keys: keys}
}

func (b *botState) confirmDelete(n int, sel selection) panel {
	lines := make([]string, 0, len(sel.items))
	for _, item := range sel.items {
		lines = append(lines, "- "+listingLine(item))
	}
	return panel{
		text: fmt.Sprintf("🗑 ¿Borrar %s%s? <b>No se puede deshacer</b>\n\n%s",
			count(len(sel.items), "anuncio", "anuncios"), b.ofAccount(n), strings.Join(lines, "\n")),
		keys: keyboard([]telegram.Button{
			{Text: fmt.Sprintf("🗑 Sí, borrar %d", len(sel.items)), Data: fmt.Sprint(viewDeleteYes, n, ":", sel.id), Style: "danger"},
			nav("‹ Cancelar", fmt.Sprint(viewAccount, n)),
		}),
	}
}

// ofAccount is empty with a single account.
func (b *botState) ofAccount(n int) string {
	if label := b.label(n); label != "" {
		return " de " + telegram.Escape(label)
	}
	return ""
}

func (b *botState) forgetItems(n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.items, n)
}

func (b *botState) reserve(ctx context.Context, n int, id string, reserved bool) error {
	shop, err := b.shop(ctx, n)
	if err != nil {
		return err
	}
	return shop.Reserve(ctx, id, reserved)
}

// letGo is what the owner lets expire in an account.
func (b *botState) letGo(n int) map[string]bool { return b.accounts[n].LetGo.State().IDs }

// tellLost says once what of an account cannot be read: what to let expire, or its settings.
func (b *botState) tellLost(ctx context.Context) {
	for n, a := range b.accounts {
		b.tellDamaged(ctx, n)
		if !a.LetGo.State().Untold {
			continue
		}
		_, err := b.bot.To(b.cfg.TelegramChat).Send(ctx, "⚠️ He perdido la lista de los que dejas caducar"+b.ofAccount(n)+
			". Márcalos otra vez: no renuevo nada durante un día.", keyboard(menuRow()))
		if err == nil {
			err = a.LetGo.Told()
		}
		if err != nil {
			b.log.Error("could not tell that a list was lost", "err", err)
		}
	}
}

func (b *botState) tellDamaged(ctx context.Context, n int) {
	a := b.accounts[n]
	_, damaged := a.Settings.Load()
	if (damaged != nil) == b.book.Damaged(a.Name) {
		return
	}
	var err error
	if damaged != nil {
		_, err = b.bot.To(b.cfg.TelegramChat).Send(ctx, "⚠️ No puedo leer los ajustes"+b.ofAccount(n)+
			". Te aviso de todo y no renuevo nada hasta que los guardes.", keyboard([]telegram.Button{nav("⚙️ Ajustes", settingsView(n)), nav("‹ Menú", viewHome)}))
	}
	if err == nil {
		err = b.book.SetDamaged(a.Name, damaged != nil)
	}
	if err != nil {
		b.log.Error("could not tell that the settings cannot be read", "err", err)
	}
}

// itemActions answers nil when Wallapop does not say.
func (b *botState) itemActions(ctx context.Context, n int, id string) wallapop.Actions {
	actions, err := bounded(ctx, b, menuLimit, func(ctx context.Context) (wallapop.Actions, error) {
		shop, err := b.shop(ctx, n)
		if err != nil {
			return nil, err
		}
		return shop.ItemActions(ctx, id)
	})
	if err != nil {
		b.log.Error("could not read what a listing allows", "id", id, "err", err)
		return nil
	}
	return actions
}

func (b *botState) confirmActivate(n int, item wallapop.Item) panel {
	return panel{text: "¿Activar " + bold(item.Title) + b.ofAccount(n) + "?", keys: keyboard([]telegram.Button{
		nav("▶️ Sí, activar", fmt.Sprint(viewActivateYes, n, ":", item.ID)),
		nav("‹ Cancelar", fmt.Sprint(viewItem, n, ":", item.ID)),
	})}
}

// activate says what Wallapop shows afterwards, whatever the call answered.
func (b *botState) activate(ctx context.Context, n int, item wallapop.Item) (string, panel) {
	shop, err := b.shop(ctx, n)
	if err != nil {
		return "", b.errorPanel(n, err)
	}
	failed := shop.ActivateItem(ctx, item.ID)
	if failed != nil {
		b.log.Error("could not activate a listing", "id", item.ID, "err", failed)
	}
	items, err := b.load(ctx, n)
	if err != nil {
		return "", b.notReloaded(n, item, "No sé si se ha activado", err)
	}
	current, ok := find(items, item.ID)
	if !ok {
		return "Ese anuncio ya no está", b.accountPanel(n, items)
	}
	p := itemPanel(n, current, b.letGo(n)[item.ID], nil)
	if !current.Inactive() {
		return "▶️ Activado", p
	}
	p.text += "\n⚠️ Wallapop no lo ha activado"
	if failed != nil {
		p.text += ": " + reason(failed)
	}
	return "Sigue inactivo", p
}
