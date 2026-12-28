package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// The menu is one message, edited in place while moving around it. A command replaces it with a
// fresh one at the bottom.
const (
	viewHome    = "home"
	viewState   = "state"
	viewPass    = "pass"
	viewAccount = "a:" // account
	viewReload  = "u:" // account
	viewItem    = "i:" // account:listing
	viewRevive  = "r:" // account:listing
)

type panel struct {
	text string
	keys *telegram.Keyboard
}

func nav(label, view string) telegram.Button {
	return telegram.Button{Text: label, Data: view}
}

func menuRow() []telegram.Button { return []telegram.Button{nav("‹ Menú", viewHome)} }

func keyboard(rows ...[]telegram.Button) *telegram.Keyboard { return &telegram.Keyboard{Rows: rows} }

func viewOf(view string, parts ...any) string {
	return strings.TrimSpace(fmt.Sprintln(append([]any{view}, parts...)...))
}

var loadingPanel = panel{text: "🔄 Cargando…"}

var passPanel = panel{text: "♻️ Reactivando, puede tardar…"}

// fresh deletes the person's message and the old panel, and sends the panel anew at the bottom.
func (b *botState) fresh(ctx context.Context, chat string, theirs int64, p panel) (int64, error) {
	b.leaveMenuPrompt(ctx)
	b.lanes.Do(laneTidy, func() { b.sweep(ctx, time.Now()) })
	bot := b.bot.To(chat)
	_ = bot.Delete(ctx, theirs)
	_ = bot.Delete(ctx, b.panelID())
	id, err := bot.Send(ctx, p.text, p.keys)
	if err != nil {
		return 0, err
	}
	b.setPanelID(id)
	return id, nil
}

func (b *botState) show(ctx context.Context, chat string, message int64, p panel) error {
	if message != 0 {
		err := b.bot.To(chat).EditText(ctx, message, p.text, p.keys)
		if !errors.Is(err, telegram.ErrGone) {
			return err
		}
	}
	_, err := b.fresh(ctx, chat, 0, p)
	return err
}

func (b *botState) panelFile() string { return filepath.Join(b.cfg.DataDir, "panel.json") }

// The id is kept on disk so a restart does not leave the old panel behind.
func (b *botState) panelID() int64 {
	var id int64
	if raw, err := os.ReadFile(b.panelFile()); err == nil {
		_ = json.Unmarshal(raw, &id)
	}
	return id
}

func (b *botState) setPanelID(id int64) {
	if err := os.WriteFile(b.panelFile(), []byte(strconv.FormatInt(id, 10)), 0o644); err != nil {
		b.log.Error("could not save the panel", "err", err)
	}
}

func (b *botState) onButton(ctx context.Context, press commands.Press) (string, *telegram.Keyboard, error) {
	b.sweep(ctx, time.Now())
	if press.Message.MessageID == b.panelID() {
		b.leaveMenuPrompt(ctx)
	}
	notice, err := b.onPanel(ctx, press, press.Data)
	return notice, nil, err
}

func (b *botState) onPanel(ctx context.Context, press commands.Press, view string) (string, error) {
	message := press.Message.MessageID
	show := func(p panel) error { return b.show(ctx, press.Chat, message, p) }

	if fields := strings.Fields(view); len(fields) > 0 {
		switch fields[0] {
		case viewVacation:
			return b.onVacation(ctx, press, fields[1:])
		case viewSettings:
			return b.onSettings(ctx, press, fields[1:])
		case viewLoose:
			return b.onLoose(ctx, press, fields[1:])
		}
	}
	verb, rest := view, ""
	if at := strings.IndexByte(view, ':'); at >= 0 {
		verb, rest = view[:at+1], view[at+1:]
	}
	index, id, _ := strings.Cut(rest, ":")
	n, ok := b.accountAt(index)
	if strings.HasSuffix(verb, ":") && !ok {
		return "Esa cuenta ya no está", show(b.homePanel(ctx))
	}

	var err error
	switch verb {
	case viewPick, viewTick, viewDeleteAsk, viewDeleteYes:
		return b.onSelection(ctx, press, verb, n, id)
	case viewTalks:
		if len(b.accounts) > 1 {
			return "", show(b.talksHome())
		}
		verb = viewList
		fallthrough
	case viewList, viewTalk, viewWrite:
		talks, err := b.talks(ctx, n)
		if err != nil {
			return "", show(b.errorPanel(n, err))
		}
		if verb == viewList {
			return "", show(b.talksPanel(n, talks))
		}
		ref, page := pageOf(id)
		chat, ok := findTalk(talks, ref)
		if !ok {
			return "Esa conversación ya no está entre las últimas", show(b.talksPanel(n, talks))
		}
		if verb == viewWrite {
			return "", b.ask(ctx, n, chat, 0)
		}
		return "", show(b.talkPanel(n, chat, page, time.Now()))
	case viewHome:
		return "", show(b.homePanel(ctx))
	case viewState:
		return "", show(b.statePanel(time.Now()))
	case viewPass:
		if !passing.TryLock() {
			return errPassRunning.Error(), nil
		}
		if err := show(passPanel); err != nil {
			passing.Unlock()
			return "", err
		}
		b.lanes.Do(lanePass, func() { b.pass(ctx, press.Chat, message) })
		return "", nil
	case viewAccount, viewReload:
		items, ok := b.listed(n)
		if !ok || verb == viewReload {
			if err := show(loadingPanel); err != nil {
				return "", err
			}
			if items, err = b.load(ctx, n); err != nil {
				return "", show(b.errorPanel(n, err))
			}
		}
		return "", show(b.accountPanel(n, items))
	case viewItem, viewRevive, viewReserve, viewUnreserve, viewActivate, viewActivateYes, viewDeleteOne, viewLetGo:
		items, ok := b.listed(n)
		if !ok {
			if items, err = b.load(ctx, n); err != nil {
				return "", show(b.errorPanel(n, err))
			}
		}
		item, ok := find(items, id)
		if !ok {
			return "Ese anuncio ya no está", show(b.accountPanel(n, items))
		}
		switch verb {
		case viewItem:
			return "", show(itemPanel(n, item, b.letGo(n)[id], b.itemActions(ctx, n, id)))
		case viewActivate:
			return "", show(b.confirmActivate(n, item))
		case viewActivateYes:
			notice, p := b.activate(ctx, n, item)
			return notice, show(p)
		case viewDeleteOne:
			return b.askDelete(n, []wallapop.Item{item}, show)
		case viewLetGo:
			if err := b.accounts[n].LetGo.Set(id, true); err != nil {
				return "", fmt.Errorf("no lo puedo guardar: %w", err)
			}
			return "⏳ No lo renovaré", show(itemPanel(n, item, true, nil))
		}
		if verb == viewReserve || verb == viewUnreserve {
			if err := b.reserve(ctx, n, id, verb == viewReserve); err != nil {
				return "", show(b.errorPanel(n, err))
			}
			notice := "Reserva quitada"
			if verb == viewReserve {
				notice = "🔖 Reservado"
			}
			if items, err = b.load(ctx, n); err != nil {
				return notice, show(b.notReloaded(n, item, notice, err))
			}
			if item, ok = find(items, id); !ok {
				return "Ese anuncio ya no está", show(b.accountPanel(n, items))
			}
			return notice, show(itemPanel(n, item, b.letGo(n)[id], nil))
		}
		undone := b.letGo(n)[id]
		if undone {
			// The list may be older than its expiry.
			if items, err = b.load(ctx, n); err != nil {
				return "", show(b.errorPanel(n, err))
			}
			if item, ok = find(items, id); !ok {
				return "Ese anuncio ya no está", show(b.accountPanel(n, items))
			}
			if err := b.accounts[n].LetGo.Set(id, false); err != nil {
				return "", fmt.Errorf("no lo puedo guardar: %w", err)
			}
			if !item.NeedsReactivation() {
				return cmp.Or(b.renewalsOff(n), "♻️ Se renovará"), show(itemPanel(n, item, false, nil))
			}
		}
		if err := b.revive(ctx, n, id); err != nil {
			return "", show(b.errorPanel(n, err))
		}
		notice := "♻️ Reactivado"
		if off := b.renewalsOff(n); undone && off != "" {
			notice += ". " + off
		}
		if items, err = b.load(ctx, n); err != nil {
			return notice, show(b.notReloaded(n, item, notice, err))
		}
		return notice, show(b.accountPanel(n, items))
	}
	return b.onNotice(ctx, press, verb)
}

func (b *botState) listed(n int) ([]wallapop.Item, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	items, ok := b.items[n]
	return items, ok
}

// shop does not wait for a pass, which can take half an hour: the session is safe to share.
func (b *botState) shop(ctx context.Context, n int) (shop, error) {
	if b.open != nil {
		return b.open(ctx, n)
	}
	client, err := openClient(ctx, b.cfg, b.accounts[n], b.log)
	if err != nil {
		return nil, err
	}
	return client, nil
}

func (b *botState) load(ctx context.Context, n int) ([]wallapop.Item, error) {
	items, err := bounded(ctx, b, readLimit, func(ctx context.Context) ([]wallapop.Item, error) {
		shop, err := b.shop(ctx, n)
		if err != nil {
			return nil, err
		}
		return shop.MyItems(ctx)
	})
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.items[n] = items
	return items, nil
}

func (b *botState) revive(ctx context.Context, n int, id string) error {
	shop, err := b.shop(ctx, n)
	if err != nil {
		return err
	}
	return shop.Reactivate(ctx, id)
}

func find(items []wallapop.Item, id string) (wallapop.Item, bool) {
	for _, item := range items {
		if item.ID == id {
			return item, true
		}
	}
	return wallapop.Item{}, false
}

// label is empty with a single account, which nobody has to tell apart.
func (b *botState) label(n int) string {
	if len(b.accounts) == 1 {
		return ""
	}
	return b.accounts[n].Label()
}

func (b *botState) accountName(n int) string { return cmp.Or(b.label(n), "Mis anuncios") }

// homePanel leaves the holidays out when Wallapop does not answer in time.
func (b *botState) homePanel(ctx context.Context) panel {
	blocks := []string{"🏷 <b>Mis anuncios</b>"}
	keys := &telegram.Keyboard{}
	var away [][]telegram.Button
	vacations := b.readVacations(ctx, b.everyone(), menuLimit)
	for n, a := range b.accounts {
		line := "Sin revisar todavía"
		if last, ok := reactivate.LoadResult(a.Dir); ok {
			line = totals(last)
		}
		if read := vacations[n]; read.err != nil {
			b.log.Warn("could not read the holiday mode", "account", a.Name, "err", read.err)
		} else if read.now.On {
			line += "\n" + vacationLine(read.now)
			whose := ""
			if len(b.accounts) > 1 {
				whose = ": " + telegram.Cut(b.accountName(n), nameLimit/4)
			}
			away = append(away, []telegram.Button{nav("📅 Cambiar fecha"+whose, vacationView(n)), nav("🏁 Acabar"+whose, vacationView(n, vacationEnd))})
		}
		blocks = append(blocks, titled(b.label(n), line+offLine(a)))
		keys.Rows = append(keys.Rows, []telegram.Button{nav("📦 "+b.accountName(n), fmt.Sprint(viewAccount, n))})
	}
	keys.Rows = append(keys.Rows, []telegram.Button{nav("💬 Mensajes", viewTalks)})
	keys.Rows = append(keys.Rows, []telegram.Button{nav("♻️ Reactivar caducados", viewPass), nav("🔑 Sesiones", viewState)})
	keys.Rows = append(append(keys.Rows, []telegram.Button{nav("🏖 Vacaciones", viewVacation), nav("⚙️ Cuentas", viewSettings)}), away...)
	return panel{text: strings.Join(blocks, "\n\n"), keys: keys}
}

const signInAgain = "⚠️ Hay que volver a entrar"

func totals(last reactivate.Result) string {
	switch {
	case last.NeedsHuman:
		return signInAgain
	case last.Error != "":
		return "⚠️ La última pasada falló"
	case last.Catalogue == 0:
		return "Sin anuncios"
	}
	line := listingCount(last.Catalogue, last.Inactive, last.Expired-len(last.Reactivated)+last.LetGo)
	if last.Reserved > 0 {
		line += ", " + count(last.Reserved, "reservado", "reservados")
	}
	return line
}

func listingCount(all, inactive, expired int) string {
	line := count(all-inactive, "anuncio", "anuncios")
	if inactive > 0 {
		line += ", 💤 " + count(inactive, "inactivo", "inactivos")
	}
	if expired > 0 {
		line += ", " + count(expired, "caducado", "caducados")
	}
	return line
}

func (b *botState) statePanel(now time.Time) panel {
	blocks := []string{"🔑 <b>Sesiones</b>"}
	for n, a := range b.accounts {
		last, ok := reactivate.LoadResult(a.Dir)
		sess, _ := a.Store.Load()
		lines := []string{"Sesión: " + sessionLine(sess, now), "Última pasada: ninguna"}
		if ok {
			lines[1] = fmt.Sprintf("Última pasada: %s, %s", when(last.StartedAt, now), outcome(last))
		}
		if next := b.nextRun(a.Name); next.After(now) {
			lines = append(lines, "Próxima: "+when(next, now))
		}
		blocks = append(blocks, titled(b.label(n), strings.Join(lines, "\n")))
	}
	return panel{text: strings.Join(blocks, "\n\n"), keys: keyboard(menuRow())}
}

// Telegram takes at most 100 buttons in a message.
const listingsShown = 80

func (b *botState) accountPanel(n int, items []wallapop.Item) panel {
	letGo := b.letGo(n)
	inactive, expired := 0, 0
	for _, item := range items {
		switch {
		case item.Inactive():
			inactive++
		case item.NeedsReactivation():
			expired++
		}
	}
	text := "📦 <b>" + telegram.Escape(b.accountName(n)) + "</b>\n" + listingCount(len(items), inactive, expired)
	if len(items) == 0 {
		text = "📦 <b>" + telegram.Escape(b.accountName(n)) + "</b>\nSin anuncios"
	}
	keys := &telegram.Keyboard{}
	for i, item := range items {
		if i == listingsShown {
			text += fmt.Sprintf(", salen los %d primeros", listingsShown)
			break
		}
		keys.Rows = append(keys.Rows, []telegram.Button{nav(itemLabel(item, letGo[item.ID]), fmt.Sprint(viewItem, n, ":", item.ID))})
	}
	if len(items) > 0 {
		keys.Rows = append(keys.Rows, []telegram.Button{nav("🗑 Borrar varios", fmt.Sprint(viewPick, n))})
	}
	keys.Rows = append(keys.Rows, []telegram.Button{nav("🔄 Actualizar", fmt.Sprint(viewReload, n)), nav("‹ Menú", viewHome)})
	return panel{text: text, keys: keys}
}

func itemLabel(item wallapop.Item, letGo bool) string {
	label := item.Title + ", " + euros(item.Price)
	switch {
	case item.Inactive(), letGo && item.NeedsReactivation():
		return "💤 " + label
	case letGo:
		return "⏳ " + label
	case item.NeedsReactivation():
		return "⏰ " + label
	case item.IsReserved():
		return "🔖 " + label
	}
	return label
}

// itemPanel leaves out what Wallapop refuses. Without knowing it, it offers everything.
func itemPanel(n int, item wallapop.Item, letGo bool, actions wallapop.Actions) panel {
	state := "Activo"
	switch {
	case item.Inactive():
		state = "💤 Inactivo por el límite de anuncios"
	case letGo && item.NeedsReactivation():
		state = "💤 Caducado, no lo renuevo"
	case item.NeedsReactivation():
		state = "⏰ Caducado"
	case item.IsReserved():
		state = "🔖 Reservado"
	}
	text := fmt.Sprintf("<b>%s</b>\n%s\n%s", telegram.Escape(item.Title), telegram.Escape(euros(item.Price)), state)
	if letGo && !item.Inactive() && !item.NeedsReactivation() {
		text += "\n⏳ Lo dejo caducar"
	}
	if at := item.Modified(); !at.IsZero() {
		text += "\n<i>Modificado el " + at.Local().Format("2/1/2006") + "</i>"
	}
	keys := keyboard([]telegram.Button{{Text: "🔗 Abrir en Wallapop", URL: itemURL(item.Slug)}})
	button := func(label, view string) []telegram.Button {
		return []telegram.Button{nav(label, fmt.Sprint(view, n, ":", item.ID))}
	}
	locked := actions.Locked()
	switch {
	case locked:
		text += "\n🔒 Wallapop no deja cambiarlo ahora"
	case item.Inactive():
		keys.Rows = append(keys.Rows, button("▶️ Activar", viewActivate))
	case item.NeedsReactivation():
		if !letGo {
			keys.Rows = append(keys.Rows, button("♻️ Reactivar", viewRevive))
		}
	case item.IsReserved():
		keys.Rows = append(keys.Rows, button("🔓 Quitar reserva", viewUnreserve))
	case !actions.Refused(wallapop.ActionReserve):
		keys.Rows = append(keys.Rows, button("🔖 Reservar", viewReserve))
	}
	switch {
	case locked, item.Inactive():
	case letGo:
		keys.Rows = append(keys.Rows, button("♻️ Volver a renovar", viewRevive))
	case !item.NeedsReactivation():
		keys.Rows = append(keys.Rows, button("⏳ Dejar caducar", viewLetGo))
	}
	if !locked && !actions.Refused(wallapop.ActionDelete) {
		keys.Rows = append(keys.Rows, button("🗑 Borrar", viewDeleteOne))
	}
	keys.Rows = append(keys.Rows, []telegram.Button{nav("‹ Volver", fmt.Sprint(viewAccount, n))})
	return panel{text: text, keys: keys}
}

// notReloaded tells what was done to a listing although the list could not be read after it.
func (b *botState) notReloaded(n int, item wallapop.Item, done string, err error) panel {
	b.forgetItems(n)
	p := b.errorPanel(n, err)
	p.text = bold(item.Title) + "\n" + done + "\n⚠️ No he podido releer la lista: " + reason(err) + "."
	return p
}

func (b *botState) errorPanel(n int, err error) panel {
	return panel{
		text: titled(b.label(n), "⚠️ "+reason(err)),
		keys: keyboard([]telegram.Button{nav("🔄 Otra vez", fmt.Sprint(viewReload, n)), nav("‹ Menú", viewHome)}),
	}
}
