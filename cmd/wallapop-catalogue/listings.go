package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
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
	viewPickPage   = "g:" // account:selection:page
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
	sel := &selection{items: items, ticked: map[string]bool{}}
	sel.turn(false)
	return sel
}

// turn goes from ticking to asking or back. The new id leaves without effect the buttons of before.
func (s *selection) turn(asked bool) {
	s.id, s.at, s.asked = rand.Text()[:8], time.Now(), asked
}

func sameListing(a, b wallapop.Item) bool {
	return a.ID == b.ID && a.Title == b.Title && a.Price == b.Price && a.IsReserved() == b.IsReserved()
}

func listingLine(item wallapop.Item) string {
	return telegram.Escape(telegram.Cut(item.Title, titleLimit)) + ", " + telegram.Escape(euros(item.Price))
}

const pickAgain = "Los anuncios han cambiado, elige otra vez"

// onSelection takes the presses of the delete panels.
func (b *botState) onSelection(ctx context.Context, press commands.Press, verb string, a *account.Account, rest string) (string, error) {
	show := func(p panel) error { return b.show(ctx, press.Chat, press.Message.MessageID, p) }
	restart := func(notice string) (string, error) {
		items, err := b.load(ctx, a)
		if err != nil {
			return "", show(b.errorPanel(a, err, reloadView(a)))
		}
		sel := newSelection(inOrder(items, b.letGo(a)))
		b.mu.Lock()
		b.selections[a] = sel
		p := b.pickPanel(a, *sel, 0)
		b.mu.Unlock()
		return notice, show(p)
	}
	id, position, _ := strings.Cut(rest, ":")
	b.mu.Lock()
	last := b.deleting[a]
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
		p, notice, ok := b.tick(a, id, at)
		if !ok || err != nil {
			return restart(pickAgain)
		}
		if notice != "" {
			return notice, nil
		}
		return "", show(p)

	case viewPickPage:
		page, err := strconv.Atoi(position)
		p, ok := b.turnPick(a, id, page)
		if !ok || err != nil {
			return restart(pickAgain)
		}
		return "", show(p)

	case viewDeleteAsk:
		chosen, ok := b.chosenIn(a, id)
		if !ok {
			return restart(pickAgain)
		}
		if len(chosen) == 0 {
			return restart("No has marcado ninguno")
		}
		now, err := b.load(ctx, a)
		if err != nil {
			return "", show(b.errorPanel(a, err, reloadView(a)))
		}
		for _, item := range chosen {
			if current, ok := find(now, item.ID); !ok || !sameListing(item, current) {
				return restart(pickAgain)
			}
		}
		asked, ok := b.askSelection(a, id)
		if !ok {
			return restart(pickAgain)
		}
		return "", show(b.confirmDelete(a, chosen, asked, fmt.Sprint(viewPickPage, refOf(a.Name), ":", asked, ":0")))

	case viewDeleteYes:
		sel, ok := b.takeAsked(a, id)
		if !ok {
			return restart(pickAgain)
		}
		return "", b.startDeletion(ctx, a, press.Message.MessageID, sel.id, sel.chosen())
	}
	return "", nil
}

func (b *botState) askDeleteOne(a *account.Account, item wallapop.Item, show func(panel) error) (string, error) {
	sel := newSelection([]wallapop.Item{item})
	sel.ticked[item.ID] = true
	sel.turn(true)
	b.mu.Lock()
	busy := b.deleting[a].now
	if !busy {
		b.selections[a] = sel
	}
	b.mu.Unlock()
	if busy {
		return "Ya se están borrando", nil
	}
	return "", show(b.confirmDelete(a, sel.items, sel.id, itemView(a, item.ID)))
}

// selected is the selection a button is about, while it is good. The lock must be held.
func (b *botState) selected(a *account.Account, id string) (*selection, bool) {
	sel := b.selections[a]
	return sel, sel != nil && sel.id == id && time.Since(sel.at) <= selectionValid
}

// picking is the same while it can still be ticked.
func (b *botState) picking(a *account.Account, id string) (*selection, bool) {
	sel, ok := b.selected(a, id)
	return sel, ok && !sel.asked
}

func (b *botState) chosenIn(a *account.Account, id string) ([]wallapop.Item, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sel, ok := b.picking(a, id)
	if !ok {
		return nil, false
	}
	return sel.chosen(), true
}

func (b *botState) askSelection(a *account.Account, id string) (asked string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sel, ok := b.picking(a, id)
	if !ok {
		return "", false
	}
	sel.turn(true)
	return sel.id, true
}

// turnPick shows another page to tick, or comes back to it from the question.
func (b *botState) turnPick(a *account.Account, id string, page int) (panel, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sel, ok := b.selected(a, id)
	if !ok {
		return panel{}, false
	}
	if sel.asked {
		sel.turn(false)
	}
	return b.pickPanel(a, *sel, page), true
}

func (b *botState) tick(a *account.Account, id string, at int) (p panel, notice string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sel, ok := b.picking(a, id)
	if !ok || at < 0 || at >= len(sel.items) {
		return panel{}, "", false
	}
	item := sel.items[at].ID
	if !sel.ticked[item] && len(sel.chosen()) == deletesAtOnce {
		return panel{}, fmt.Sprintf("Como mucho %d a la vez", deletesAtOnce), true
	}
	sel.ticked[item] = !sel.ticked[item]
	return b.pickPanel(a, *sel, at/perPage), "", true
}

// takeAsked removes the selection confirmed, so it can be used only once.
func (b *botState) takeAsked(a *account.Account, id string) (selection, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	sel, ok := b.selected(a, id)
	if !ok || !sel.asked {
		return selection{}, false
	}
	delete(b.selections, a)
	return *sel, true
}

func (b *botState) pickPanel(a *account.Account, sel selection, page int) panel {
	at := pageOfList(len(sel.items), page, perPage)
	text := "¿Cuáles borro" + b.ofAccount(a) + "?"
	if note := at.note(); note != "" {
		text += "\n" + sentence(note)
	}
	if len(sel.items) == 0 {
		text = titled(b.label(a), tally{}.String())
	}
	var rows [][]telegram.Button
	letGo := b.letGo(a)
	for i := at.from; i < at.to; i++ {
		item := sel.items[i]
		rows = append(rows, []telegram.Button{nav(ticked(sel.ticked[item.ID], itemLabel(item, letGo[item.ID])), fmt.Sprint(viewTick, refOf(a.Name), ":", sel.id, ":", i))})
	}
	turns := at.turns(func(page int) string { return fmt.Sprint(viewPickPage, refOf(a.Name), ":", sel.id, ":", page) })
	last := []telegram.Button{backTo(fmt.Sprint(viewAccount, refOf(a.Name)))}
	if chosen := len(sel.chosen()); chosen > 0 {
		last = append(last, styled(fmt.Sprint(iconDelete, "Borrar ", chosen), fmt.Sprint(viewDeleteAsk, refOf(a.Name), ":", sel.id), red))
	}
	return panel{text: text, keys: keyboard(append(rows, turns, last)...)}
}

func (b *botState) confirmDelete(a *account.Account, chosen []wallapop.Item, id, back string) panel {
	const forGood = "\n<b>No se puede deshacer</b>"
	yes := styled("Sí, borrar", fmt.Sprint(viewDeleteYes, refOf(a.Name), ":", id), red)
	if len(chosen) == 1 {
		return question("¿Borrar "+b.listingOf(a, chosen[0])+"?"+forGood, back, yes)
	}
	text := "¿Borrar " + count(len(chosen), "anuncio", "anuncios") + b.ofAccount(a) + "?" + forGood + "\n"
	for _, item := range chosen {
		text += "\n" + listingLine(item)
	}
	yes.Text += fmt.Sprint(" ", len(chosen))
	return question(text, back, yes)
}

// listingOf names a listing in a question, with its price and its account.
func (b *botState) listingOf(a *account.Account, item wallapop.Item) string {
	name := bold(item.Title) + ", " + telegram.Escape(euros(item.Price))
	if whose := b.ofAccount(a); whose != "" {
		name += "," + whose
	}
	return name
}

// ofAccount is empty with a single account.
func (b *botState) ofAccount(a *account.Account) string {
	if label := b.label(a); label != "" {
		return " de " + bold(label)
	}
	return ""
}

func (b *botState) forgetItems(a *account.Account) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.items, a)
}

func (b *botState) reserve(ctx context.Context, a *account.Account, id string, reserved bool) error {
	shop, err := b.shop(ctx, a)
	if err != nil {
		return err
	}
	return shop.Reserve(ctx, id, reserved)
}

// letGo is what the owner lets expire in an account.
func (b *botState) letGo(a *account.Account) map[string]bool { return a.LetGo.State().IDs }

// tellLost says once what of an account cannot be read: what to let expire, or its settings.
func (b *botState) tellLost(ctx context.Context) {
	for _, a := range b.accounts.List() {
		done, ok := a.Use()
		if !ok {
			continue
		}
		b.tellLostOf(ctx, a)
		done()
	}
}

func (b *botState) tellLostOf(ctx context.Context, a *account.Account) {
	b.tellDamaged(ctx, a)
	if !a.LetGo.State().Untold {
		return
	}
	_, err := b.bot.To(b.cfg.TelegramChat).Send(ctx, "⚠️ He perdido la lista de los que dejas caducar"+b.ofAccount(a)+
		". Márcalos otra vez: No renuevo nada durante un día", keyboard(menuRow()))
	if err == nil {
		err = a.LetGo.Told()
	}
	if err != nil {
		b.log.Error("could not tell that a list was lost", "err", err)
	}
}

func (b *botState) tellDamaged(ctx context.Context, a *account.Account) {
	_, damaged := a.Settings.Load()
	if (damaged != nil) == b.book.Damaged(a.Name) {
		return
	}
	var err error
	if damaged != nil {
		_, err = b.bot.To(b.cfg.TelegramChat).Send(ctx, "⚠️ No puedo leer los ajustes"+b.ofAccount(a)+
			". Te aviso de todo y no renuevo nada hasta que los guardes", keyboard(append(menuRow(), styled(iconAccounts+"Ajustes", settingsView(refOf(a.Name)), blue))))
	}
	if err == nil {
		err = b.book.SetDamaged(a.Name, damaged != nil)
	}
	if err != nil {
		b.log.Error("could not tell that the settings cannot be read", "err", err)
	}
}

// itemActions answers nil when Wallapop does not say.
func (b *botState) itemActions(ctx context.Context, a *account.Account, id string) wallapop.Actions {
	actions, err := bounded(ctx, b, a, menuLimit, func(ctx context.Context) (wallapop.Actions, error) {
		shop, err := b.shop(ctx, a)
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

func (b *botState) confirmActivate(a *account.Account, item wallapop.Item) panel {
	return question("¿Activar "+b.listingOf(a, item)+"?", itemView(a, item.ID),
		styled("Sí, activar", fmt.Sprint(viewActivateYes, refOf(a.Name), ":", item.ID), blue))
}

// activate says what Wallapop shows afterwards, whatever the call answered.
func (b *botState) activate(ctx context.Context, a *account.Account, item wallapop.Item) (string, panel) {
	shop, err := b.shop(ctx, a)
	if err != nil {
		return "", b.errorPanel(a, err, reloadView(a))
	}
	failed := shop.ActivateItem(ctx, item.ID)
	if failed != nil {
		b.log.Error("could not activate a listing", "id", item.ID, "err", failed)
	}
	items, err := b.load(ctx, a)
	if err != nil {
		return "", b.notReloaded(a, item, "No sé si se ha activado", err)
	}
	current, ok := find(items, item.ID)
	if !ok {
		return "Ese anuncio ya no está", b.accountPanel(a, items, 0)
	}
	p := itemPanel(a, current, b.letGo(a)[item.ID], nil)
	if !current.Inactive() {
		return "Activado", p
	}
	p.text += "\n⚠️ Wallapop no lo ha activado"
	if failed != nil {
		p.text += ": " + reason(failed)
	}
	return "Sigue inactivo", p
}
