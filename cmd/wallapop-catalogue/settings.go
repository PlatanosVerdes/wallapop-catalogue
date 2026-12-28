package main

import (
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

// toggle is a switch as people read it, with what to say as it is turned on and off.
type toggle struct {
	which         settings.Switch
	name, on, off string
}

var toggles = []toggle{
	{settings.Messages, "Mensajes", "Te aviso de los mensajes", "Sin avisos de mensajes"},
	{settings.Offers, "Ofertas", "Te aviso de las ofertas", "Sin avisos de ofertas, de las ventas sí"},
	{settings.Renewals, "Renovar", "Renuevo cada día", "No renuevo nada"},
	{which: settings.Shown, on: "Cuenta visible", off: "Cuenta oculta"},
}

func (t toggle) button(a *account.Account, chosen settings.Settings) telegram.Button {
	to := switchOn
	if chosen.On(t.which) {
		to = switchOff
	}
	return nav(ticked(chosen.On(t.which), t.name), settingsView(refOf(a.Name), t.which, to))
}

func settingsView(parts ...any) string { return viewOf(viewSettings, parts...) }

// renews says whether the daily pass renews in an account.
func renews(a *account.Account) bool {
	chosen, err := a.Settings.Load()
	return err == nil && chosen.On(settings.Renewals)
}

func hidden(a *account.Account) bool {
	chosen, _ := a.Settings.Load()
	return !chosen.On(settings.Shown)
}

func (b *botState) visible() []*account.Account { return slices.DeleteFunc(b.accounts.List(), hidden) }

// hiddenPanel is the menu, and Mensajes, when there is no account to show.
func (b *botState) hiddenPanel() panel {
	text, to := "Tu cuenta está oculta", b.settingsButton()
	if b.accounts.Several() {
		text = "Tus cuentas están ocultas"
	}
	to.Style = blue
	return panel{text: text, keys: keyboard([]telegram.Button{to})}
}

func (b *botState) settingsButton() telegram.Button {
	if b.accounts.Several() {
		return nav(iconAccounts+"Cuentas", viewSettings)
	}
	return nav(iconAccounts+"Cuenta", viewSettings)
}

func shownButton(a *account.Account, chosen settings.Settings) telegram.Button {
	if chosen.On(settings.Shown) {
		return nav(iconHide+"Ocultar", settingsView(refOf(a.Name), settings.Shown, switchOff))
	}
	return nav(iconShow+"Mostrar", settingsView(refOf(a.Name), settings.Shown, switchOn))
}

func willRenew(a *account.Account) string {
	if renews(a) {
		return "Se renovará"
	}
	return "Se renovará cuando enciendas Renovar"
}

func (b *botState) onSettings(ctx context.Context, press commands.Press, args []string) (string, error) {
	show := func(p panel) error { return b.show(ctx, press.Chat, press.Message.MessageID, p) }
	if len(args) == 0 {
		return "", show(b.settingsHome(ctx))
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
		return "", b.askSession(ctx, press, args[0], titleOf(iconSession, "Nueva sesión")+b.ofAccount(a))
	case len(args) > 1 && !b.accounts.Several() && (args[1] == accountRemove || slices.Equal(args[1:], []string{string(settings.Shown), switchOff})):
		return "Es la única cuenta", show(b.settingsPanel(a, time.Now()))
	case len(args) == 2 && args[1] == accountRemove:
		return "", show(b.confirmRemoval(a))
	case len(args) == 3 && args[1] == accountRemove && args[2] == pressYes:
		return "", b.startRemoval(ctx, press, a)
	case len(args) == 3:
		at := slices.IndexFunc(toggles, func(t toggle) bool { return string(t.which) == args[1] })
		if at >= 0 && (args[2] == switchOn || args[2] == switchOff) {
			on := args[2] == switchOn
			if err := a.Settings.Set(toggles[at].which, on); err != nil {
				return "", fmt.Errorf("no lo puedo guardar: %w", err)
			}
			if notice = toggles[at].off; on {
				notice = toggles[at].on
			}
		}
	}
	return notice, show(b.settingsPanel(a, time.Now()))
}

// rejected says whether only a new session can bring an account back.
func (b *botState) rejected(a *account.Account, last reactivate.Result) bool {
	return last.NeedsHuman || b.book.Alert(a.Name) != 0
}

// settingsHome is the account itself when there is only one.
func (b *botState) settingsHome(ctx context.Context) panel {
	now := time.Now()
	if !b.accounts.Several() {
		return b.settingsPanel(b.accounts.List()[0], now)
	}
	lines := []string{titleOf(iconAccounts, "Cuentas")}
	var accounts []telegram.Button
	for _, read := range b.readVacations(ctx, b.accounts.List(), menuLimit) {
		a := read.account
		last, _ := reactivate.LoadResult(a.Dir)
		sess, _ := a.Store.Load()
		line := sessionLine(sess, now)
		if b.rejected(a, last) {
			line = signInAgain
		}
		if read.now.On {
			line += ", " + iconHolidays + untilLine(read.now)
		}
		chosen, err := a.Settings.Load()
		if err != nil {
			line += "\n" + settingsGone
		}
		if !chosen.On(settings.Shown) {
			line = "oculta, " + line
		}
		lines = append(lines, named(b.label(a), line))
		accounts = append(accounts, nav(b.label(a), settingsView(refOf(a.Name))))
	}
	rows := append(inPairs(accounts), []telegram.Button{nav(iconHolidays+"Vacaciones", viewVacation), addButton()}, menuRow())
	return panel{text: strings.Join(lines, "\n"), keys: keyboard(rows...)}
}

func (b *botState) settingsPanel(a *account.Account, now time.Time) panel {
	last, passed := reactivate.LoadResult(a.Dir)
	sess, _ := a.Store.Load()
	chosen, err := a.Settings.Load()
	rejected := b.rejected(a, last)

	lines := []string{sessionLine(sess, now), "Sin pasadas todavía"}
	if passed {
		lines[1] = "Última pasada " + when(last.StartedAt, now) + ", " + outcome(last)
	}
	var first, save []telegram.Button
	if rejected {
		lines, first = []string{signInAgain}, []telegram.Button{keyButton(a, blue)}
	}
	if err != nil {
		lines = append(lines, "⚠️ No puedo leer lo que elegiste. No renuevo hasta que lo guardes.")
		save = []telegram.Button{nav(iconSave+"Guardar así", settingsView(refOf(a.Name), settings.Renewals, switchOn))}
		if !rejected {
			save[0].Style = blue
		}
	}
	if !chosen.On(settings.Shown) {
		lines = append(lines, "Oculta: Solo te aviso de las ventas")
	}
	if !b.cfg.Inbox {
		lines = append(lines, "⚠️ No estoy leyendo los mensajes")
	}

	back, other := menuRow(), addButton()
	if b.accounts.Several() {
		back = accountsRow()
		other = nav(iconRemove+"Quitar", settingsView(refOf(a.Name), accountRemove))
	}
	var key []telegram.Button
	if !rejected {
		key = []telegram.Button{keyButton(a, "")}
	}
	owner := []telegram.Button{shownButton(a, chosen), other}
	if !b.accounts.Several() && chosen.On(settings.Shown) {
		key, owner = nil, append(key, other)
	}
	rows := [][]telegram.Button{first, save,
		{toggles[0].button(a, chosen), toggles[1].button(a, chosen)},
		{toggles[2].button(a, chosen), nav(iconHolidays+"Vacaciones", vacationView(refOf(a.Name)))},
		key}
	return panel{text: titled(b.label(a), strings.Join(lines, "\n")), keys: keyboard(append(append(rows, inPairs(owner)...), back)...)}
}
