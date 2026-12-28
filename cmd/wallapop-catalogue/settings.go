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

// viewSettings alone lists the accounts. After it come the account, and then a switch and how to leave it.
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
func (b *botState) renewalsOff(n int) string {
	if chosen, _ := b.accounts[n].Settings.Load(); chosen.On(settings.Renewals) {
		return ""
	}
	text := "🔕 Las renovaciones están apagadas"
	if label := b.label(n); label != "" {
		text += " en " + telegram.Cut(label, nameLimit)
	}
	return text
}

func (b *botState) onSettings(ctx context.Context, press commands.Press, args []string) (string, error) {
	show := func(p panel) error { return b.show(ctx, press.Chat, press.Message.MessageID, p) }
	if len(args) == 0 {
		if len(b.accounts) > 1 {
			return "", show(b.settingsHome(time.Now()))
		}
		args = []string{"0"}
	}
	n, ok := b.accountAt(args[0])
	if !ok {
		return "Esa cuenta ya no está", show(b.homePanel(ctx))
	}
	notice := ""
	if len(args) == 3 {
		at := slices.IndexFunc(toggles, func(t toggle) bool { return string(t.which) == args[1] })
		if at >= 0 && (args[2] == switchOn || args[2] == switchOff) {
			if err := b.accounts[n].Settings.Set(toggles[at].which, args[2] == switchOn); err != nil {
				return "", fmt.Errorf("no lo puedo guardar: %w", err)
			}
			notice = "Guardado"
		}
	}
	return notice, show(b.settingsPanel(n, time.Now()))
}

func (b *botState) sessionState(a *account.Account, now time.Time) string {
	last, _ := reactivate.LoadResult(a.Dir)
	if last.NeedsHuman || b.book.Alert(a.Name) != 0 {
		return signInAgain
	}
	sess, _ := a.Store.Load()
	return "🔑 Sesión: " + sessionLine(sess, now)
}

func (b *botState) settingsHome(now time.Time) panel {
	blocks := []string{"⚙️ <b>Cuentas</b>"}
	keys := &telegram.Keyboard{}
	for n, a := range b.accounts {
		blocks = append(blocks, titled(b.label(n), b.sessionState(a, now)+offLine(a)))
		keys.Rows = append(keys.Rows, []telegram.Button{nav("⚙️ "+b.accountName(n), settingsView(n))})
	}
	keys.Rows = append(keys.Rows, menuRow())
	return panel{text: strings.Join(blocks, "\n\n"), keys: keys}
}

func (b *botState) settingsPanel(n int, now time.Time) panel {
	a := b.accounts[n]
	chosen, err := a.Settings.Load()
	var lines []string
	var row []telegram.Button
	for _, t := range toggles {
		lines = append(lines, t.state(chosen))
		label, to := " Apagar", switchOff
		if !chosen.On(t.which) {
			label, to = " Encender", switchOn
		}
		row = append(row, nav(t.icon+label, settingsView(n, t.which, to)))
	}
	text := "⚙️ " + bold(cmp.Or(b.label(n), "Ajustes")) + "\n" + b.sessionState(a, now) + "\n\n" + strings.Join(lines, "\n")
	keys := keyboard(row)
	if err != nil {
		text += "\n\n⚠️ No puedo leer lo que elegiste: está todo encendido, y no renuevo hasta que lo guardes."
		keys.Rows = append(keys.Rows, []telegram.Button{nav("💾 Guardar así", settingsView(n, settings.Renewals, switchOn))})
	}
	if !b.cfg.Inbox {
		text += "\n\n⚠️ El servicio no está leyendo los mensajes."
	}
	back := menuRow()
	if len(b.accounts) > 1 {
		back = append([]telegram.Button{nav("‹ Cuentas", viewSettings)}, back...)
	}
	keys.Rows = append(keys.Rows, back)
	return panel{text: text, keys: keys}
}
