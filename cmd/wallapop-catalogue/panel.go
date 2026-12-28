package main

import (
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

// Buttons carry the service's prefix because switchboard routes the presses by it.
func nav(label, view string) telegram.Button {
	return telegram.Button{Text: label, Data: prefix + view}
}

func menuRow() []telegram.Button { return []telegram.Button{nav("‹ Menú", viewHome)} }

func keyboard(rows ...[]telegram.Button) *telegram.Keyboard { return &telegram.Keyboard{Rows: rows} }

var passPanel = panel{text: "♻️ Reactivando lo caducado…\n<i>Con varios puede tardar, porque va con pausas.</i>"}

// fresh deletes the person's message and the old panel, and sends the panel anew at the bottom.
func (b *botState) fresh(ctx context.Context, chat string, theirs int64, p panel) (int64, error) {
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
	notice, err := b.onPanel(ctx, press, strings.TrimPrefix(press.Data, prefix))
	return notice, nil, err
}

func (b *botState) onPanel(ctx context.Context, press commands.Press, view string) (string, error) {
	message := press.Message.MessageID
	show := func(p panel) error { return b.show(ctx, press.Chat, message, p) }

	verb, rest := view, ""
	if at := strings.IndexByte(view, ':'); at >= 0 {
		verb, rest = view[:at+1], view[at+1:]
	}
	index, id, _ := strings.Cut(rest, ":")
	n, err := strconv.Atoi(index)
	if rest != "" && (err != nil || n < 0 || n >= len(b.accounts)) {
		return "Esa cuenta ya no está", show(b.homePanel())
	}

	switch verb {
	case viewHome:
		return "", show(b.homePanel())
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
		go b.pass(ctx, press.Chat, message)
		return "", nil
	case viewAccount, viewReload:
		items, ok := b.listed(n)
		if !ok || verb == viewReload {
			if err := show(panel{text: "🔄 Cargando…"}); err != nil {
				return "", err
			}
			if items, err = b.load(ctx, n); err != nil {
				return "", show(b.errorPanel(n, err))
			}
		}
		return "", show(b.accountPanel(n, items))
	case viewItem, viewRevive:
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
		if verb == viewItem {
			return "", show(itemPanel(n, item))
		}
		if err := b.revive(ctx, n, id); err != nil {
			return "", show(b.errorPanel(n, err))
		}
		if items, err = b.load(ctx, n); err != nil {
			return "", show(b.errorPanel(n, err))
		}
		return "♻️ Reactivado", show(b.accountPanel(n, items))
	}
	return "", nil
}

func (b *botState) listed(n int) ([]wallapop.Item, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	items, ok := b.items[n]
	return items, ok
}

// client shares the lock with the passes: two renewals at once would each roll the cookie.
func (b *botState) client(ctx context.Context, n int, use func(*wallapop.Client) error) error {
	if !passing.TryLock() {
		return errPassRunning
	}
	defer passing.Unlock()
	client, err := openClient(ctx, b.cfg, b.accounts[n], b.log)
	if err != nil {
		return err
	}
	return use(client)
}

func (b *botState) load(ctx context.Context, n int) ([]wallapop.Item, error) {
	var items []wallapop.Item
	err := b.client(ctx, n, func(client *wallapop.Client) (err error) {
		items, err = client.MyItems(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.items == nil {
		b.items = map[int][]wallapop.Item{}
	}
	b.items[n] = items
	return items, nil
}

func (b *botState) revive(ctx context.Context, n int, id string) error {
	return b.client(ctx, n, func(client *wallapop.Client) error { return client.Reactivate(ctx, id) })
}

func find(items []wallapop.Item, id string) (wallapop.Item, bool) {
	for _, item := range items {
		if item.ID == id {
			return item, true
		}
	}
	return wallapop.Item{}, false
}

func (b *botState) accountName(n int) string {
	if name := b.accounts[n].Label(); name != "" {
		return name
	}
	return "Mis anuncios"
}

func (b *botState) homePanel() panel {
	blocks := []string{"🏷 <b>Mis anuncios</b>"}
	keys := &telegram.Keyboard{}
	for n, a := range b.accounts {
		line := "Sin revisar todavía"
		if last, ok := reactivate.LoadResult(a.Dir); ok {
			line = totals(last)
		}
		blocks = append(blocks, titled(a.Label(), line))
		keys.Rows = append(keys.Rows, []telegram.Button{nav("📦 "+b.accountName(n), fmt.Sprint(viewAccount, n))})
	}
	keys.Rows = append(keys.Rows, []telegram.Button{nav("♻️ Reactivar caducados", viewPass), nav("🔑 Sesiones", viewState)})
	return panel{text: strings.Join(blocks, "\n\n"), keys: keys}
}

func totals(last reactivate.Result) string {
	switch {
	case last.NeedsHuman:
		return "⚠️ La sesión no vale, hay que volver a entrar"
	case last.Error != "":
		return "⚠️ La última pasada falló"
	case last.Catalogue == 0:
		return "Sin anuncios"
	}
	line := count(last.Catalogue, "anuncio", "anuncios")
	if last.Reserved > 0 {
		line += ", " + count(last.Reserved, "reservado", "reservados")
	}
	if left := last.Expired - len(last.Reactivated); left > 0 {
		line += ", " + count(left, "caducado", "caducados")
	}
	return line
}

func (b *botState) statePanel(now time.Time) panel {
	blocks := []string{"🔑 <b>Sesiones</b>"}
	for _, a := range b.accounts {
		last, ok := reactivate.LoadResult(a.Dir)
		sess, _ := a.Store.Load()
		lines := []string{"Sesión: " + sessionLine(sess, now), "Última pasada: ninguna todavía"}
		if ok {
			lines[1] = fmt.Sprintf("Última pasada: %s, %s", when(last.StartedAt, now), outcome(last))
		}
		if next := b.nextRun(a.Name); next.After(now) {
			lines = append(lines, "Próxima: "+when(next, now))
		}
		blocks = append(blocks, titled(a.Label(), strings.Join(lines, "\n")))
	}
	return panel{text: strings.Join(blocks, "\n\n"), keys: keyboard(menuRow())}
}

// Telegram takes at most 100 buttons in a message.
const listingsShown = 80

func (b *botState) accountPanel(n int, items []wallapop.Item) panel {
	text := "📦 <b>" + telegram.Escape(b.accountName(n)) + "</b>\n" + count(len(items), "anuncio", "anuncios")
	if len(items) == 0 {
		text = "📦 <b>" + telegram.Escape(b.accountName(n)) + "</b>\nSin anuncios"
	}
	keys := &telegram.Keyboard{}
	for i, item := range items {
		if i == listingsShown {
			text += fmt.Sprintf(", salen los %d primeros", listingsShown)
			break
		}
		keys.Rows = append(keys.Rows, []telegram.Button{nav(itemLabel(item), fmt.Sprint(viewItem, n, ":", item.ID))})
	}
	keys.Rows = append(keys.Rows, []telegram.Button{nav("🔄 Actualizar", fmt.Sprint(viewReload, n)), nav("‹ Menú", viewHome)})
	return panel{text: text, keys: keys}
}

func itemLabel(item wallapop.Item) string {
	label := fmt.Sprintf("%s, %.0f €", item.Title, item.Price.Amount)
	switch {
	case item.NeedsReactivation():
		return "⏰ " + label
	case item.IsReserved():
		return "🔖 " + label
	}
	return label
}

func itemPanel(n int, item wallapop.Item) panel {
	state := "Activo"
	switch {
	case item.NeedsReactivation():
		state = "⏰ Caducado"
	case item.IsReserved():
		state = "🔖 Reservado"
	}
	text := fmt.Sprintf("<b>%s</b>\n%.0f €\n%s", telegram.Escape(item.Title), item.Price.Amount, state)
	if at := item.Modified(); !at.IsZero() {
		text += "\n<i>Última modificación: " + at.Local().Format("2/1/2006") + "</i>"
	}
	keys := keyboard([]telegram.Button{{Text: "🔗 Abrir en Wallapop", URL: "https://es.wallapop.com/item/" + item.Slug}})
	if item.NeedsReactivation() {
		keys.Rows = append(keys.Rows, []telegram.Button{nav("♻️ Reactivar", fmt.Sprint(viewRevive, n, ":", item.ID))})
	}
	keys.Rows = append(keys.Rows, []telegram.Button{nav("‹ Volver", fmt.Sprint(viewAccount, n))})
	return panel{text: text, keys: keys}
}

func (b *botState) errorPanel(n int, err error) panel {
	return panel{
		text: titled(b.accountName(n), "⚠️ "+telegram.Escape(err.Error())),
		keys: keyboard([]telegram.Button{nav("🔄 Otra vez", fmt.Sprint(viewReload, n)), nav("‹ Menú", viewHome)}),
	}
}
