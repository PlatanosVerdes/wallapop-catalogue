package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
)

// viewSettings alone lists the accounts. After it come the account, and then a switch and how to leave it,
// or what to do with the account.
const (
	viewSettings = "set"
	switchOn     = "on"
	switchOff    = "off"
)

// toggle is a switch as people read it. Off says what it means while it is off.
type toggle struct {
	which           settings.Switch
	icon, name, off string
}

var toggles = []toggle{
	{settings.Messages, "💬", "Mensajes", "los ves en la app"},
	{settings.Offers, "💶", "Ofertas y ventas", "las ves en la app"},
	{settings.Renewals, "🔄", "Renovar anuncios", "los renuevas tú"},
}

func (t toggle) state(chosen settings.Settings) string {
	line := t.icon + " " + t.name + ": "
	if chosen.On(t.which) {
		return line + "sí"
	}
	return line + "no, " + t.off
}

func settingsView(parts ...any) string { return viewOf(viewSettings, parts...) }

// offLine is empty when everything is on.
func offLine(a *account.Account) string {
	chosen, err := a.Settings.Load()
	if err != nil {
		return "\n⚠️ No puedo leer sus ajustes"
	}
	var off []string
	for _, t := range toggles {
		if !chosen.On(t.which) {
			off = append(off, strings.ToLower(t.name))
		}
	}
	if len(off) == 0 {
		return ""
	}
	return "\n🔕 Apagado: " + strings.Join(off, ", ")
}

// renewalsOff is empty when they are on.
func (b *botState) renewalsOff(a *account.Account) string {
	if chosen, _ := a.Settings.Load(); chosen.On(settings.Renewals) {
		return ""
	}
	text := "🔕 Las renovaciones están apagadas"
	if label := b.label(a); label != "" {
		text += " en " + telegram.Cut(label, nameLimit)
	}
	return text
}

func (b *botState) onSettings(ctx context.Context, press commands.Press, args []string) (string, error) {
	show := func(p panel) error { return b.show(ctx, press.Chat, press.Message.MessageID, p) }
	if len(args) == 0 {
		return "", show(b.settingsHome(time.Now()))
	}
	if args[0] == newAccount {
		return b.onNewAccount(ctx, press, args[1:])
	}
	a, ok := b.accountAt(args[0])
	if !ok {
		return oldButton, show(b.homePanel(ctx))
	}
	done, ok := a.Use()
	if !ok {
		return accountGone, show(b.homePanel(ctx))
	}
	defer done()
	notice := ""
	switch {
	case len(args) == 2 && args[1] == accountKey:
		return "", b.askSession(ctx, press, args[0], "🔑 <b>Cambiar sesión"+b.ofAccount(a)+"</b>")
	case len(args) > 1 && args[1] == accountRemove && !b.accounts.Several():
		return "Es la única cuenta", show(b.settingsPanel(a, time.Now()))
	case len(args) == 2 && args[1] == accountRemove:
		return "", show(b.confirmRemoval(a))
	case len(args) == 3 && args[1] == accountRemove && args[2] == accountYes:
		return "", b.startRemoval(ctx, press, a)
	case len(args) == 3:
		at := slices.IndexFunc(toggles, func(t toggle) bool { return string(t.which) == args[1] })
		if at >= 0 && (args[2] == switchOn || args[2] == switchOff) {
			if err := a.Settings.Set(toggles[at].which, args[2] == switchOn); err != nil {
				return "", fmt.Errorf("no lo puedo guardar: %w", err)
			}
			notice = "Guardado"
		}
	}
	return notice, show(b.settingsPanel(a, time.Now()))
}

func (b *botState) sessionState(a *account.Account, now time.Time) string {
	last, _ := reactivate.LoadResult(a.Dir)
	if last.NeedsHuman || b.book.Alert(a.Name) != 0 {
		return signInAgain
	}
	sess, _ := a.Store.Load()
	return "🔑 Sesión: " + sessionLine(sess, now)
}

// settingsHome is the account itself when there is only one.
func (b *botState) settingsHome(now time.Time) panel {
	if !b.accounts.Several() {
		return b.settingsPanel(b.accounts.List()[0], now)
	}
	blocks := []string{"⚙️ <b>Cuentas</b>"}
	keys := &telegram.Keyboard{}
	for _, a := range b.accounts.List() {
		blocks = append(blocks, titled(b.label(a), b.sessionState(a, now)+offLine(a)))
		keys.Rows = append(keys.Rows, []telegram.Button{nav("⚙️ "+b.accountName(a), settingsView(refOf(a.Name)))})
	}
	keys.Rows = append(keys.Rows, []telegram.Button{addButton()}, menuRow())
	return panel{text: strings.Join(blocks, "\n\n"), keys: keys}
}

func (b *botState) settingsPanel(a *account.Account, now time.Time) panel {
	chosen, err := a.Settings.Load()
	var lines []string
	var row []telegram.Button
	for _, t := range toggles {
		lines = append(lines, t.state(chosen))
		label, to := " Apagar", switchOff
		if !chosen.On(t.which) {
			label, to = " Encender", switchOn
		}
		row = append(row, nav(t.icon+label, settingsView(refOf(a.Name), t.which, to)))
	}
	text := "⚙️ " + bold(cmp.Or(b.label(a), "Ajustes")) + "\n" + b.sessionState(a, now) + "\n\n" + strings.Join(lines, "\n")
	keys := keyboard(row)
	if err != nil {
		text += "\n\n⚠️ No puedo leer lo que elegiste: está todo encendido, y no renuevo hasta que lo guardes."
		keys.Rows = append(keys.Rows, []telegram.Button{nav("💾 Guardar así", settingsView(refOf(a.Name), settings.Renewals, switchOn))})
	}
	if !b.cfg.Inbox {
		text += "\n\n⚠️ El servicio no está leyendo los mensajes."
	}
	if b.accounts.Several() {
		remove := nav("🗑 Quitar cuenta", settingsView(refOf(a.Name), accountRemove))
		keys.Rows = append(keys.Rows, []telegram.Button{keyButton(a), remove}, accountsRow())
	} else {
		keys.Rows = append(keys.Rows, []telegram.Button{keyButton(a), addButton()}, menuRow())
	}
	return panel{text: text, keys: keys}
}
