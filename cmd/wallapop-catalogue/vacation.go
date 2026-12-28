package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// viewVacation alone asks for the account. After it come the account or all of them, and then a date
// to confirm, vacationEnd or vacationWrite.
const (
	viewVacation  = "vac"
	everyAccount  = "all "
	vacationEnd   = "end"
	vacationWrite = "ask"
	vacationYes   = "yes"

	dayLayout = "2006-01-02"
	// menuLimit is how long the menu waits to know who is on holiday.
	menuLimit = 4 * time.Second
)

type vacationRead struct {
	account *account.Account
	now     wallapop.Vacation
	err     error
}

// readVacations asks Wallapop every time: it can be changed there too.
func (b *botState) readVacations(ctx context.Context, accounts []*account.Account, limit time.Duration) []vacationRead {
	reads := make([]vacationRead, len(accounts))
	var wg sync.WaitGroup
	for i, a := range accounts {
		wg.Go(func() {
			now, err := bounded(ctx, b, a, limit, func(ctx context.Context) (wallapop.Vacation, error) { return b.readVacation(ctx, a) })
			reads[i] = vacationRead{account: a, now: now, err: err}
		})
	}
	wg.Wait()
	return reads
}

func (b *botState) readVacation(ctx context.Context, a *account.Account) (wallapop.Vacation, error) {
	shop, err := b.shop(ctx, a)
	if err != nil {
		return wallapop.Vacation{}, err
	}
	return shop.Vacation(ctx)
}

// allOf names all the accounts in a button, which no longer works once there are others.
func allOf(accounts []*account.Account) string {
	who := everyAccount
	for _, a := range accounts {
		who += " " + a.Name
	}
	return refOf(who)
}

func (b *botState) accountsOf(who string) ([]*account.Account, bool) {
	if all := b.accounts.List(); len(all) > 1 && who == allOf(all) {
		return all, true
	}
	a, ok := b.accountAt(who)
	return []*account.Account{a}, ok
}

// accountAt finds the account of a button by what refOf makes of its name.
func (b *botState) accountAt(ref string) (*account.Account, bool) {
	return b.accounts.Find(func(a *account.Account) bool { return refOf(a.Name) == ref })
}

func midnight(t time.Time) time.Time {
	t = t.Local()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
}

func lastVacationDay(now time.Time) time.Time {
	return midnight(now).AddDate(0, 0, wallapop.VacationDays)
}

func inVacationRange(day, now time.Time) bool {
	return !day.Before(midnight(now)) && !day.After(lastVacationDay(now))
}

// parseDay reads 15/1, the next one to come, or 15/01/2027.
func parseDay(text string, now time.Time) (time.Time, error) {
	text = strings.TrimSpace(text)
	day, err := time.ParseInLocation("2/1/2006", text, time.Local)
	if err != nil {
		for _, year := range []int{now.Local().Year(), now.Local().Year() + 1} {
			day, err = time.ParseInLocation("2/1/2006", fmt.Sprint(text, "/", year), time.Local)
			if err == nil && !day.Before(midnight(now)) {
				break
			}
		}
	}
	if err != nil {
		return time.Time{}, errors.New("no es una fecha, escríbela como 15/1")
	}
	if !inVacationRange(day, now) {
		return time.Time{}, errors.New("tiene que ser entre hoy y el " + lastVacationDay(now).Format("02/01/2006"))
	}
	return day, nil
}

func vacationLine(v wallapop.Vacation) string {
	switch {
	case !v.On:
		return "Sin vacaciones"
	case v.Until.IsZero():
		return "🏖 De vacaciones"
	}
	return "🏖 Hasta el " + v.Until.Format("02/01")
}

func (b *botState) vacationLines(reads []vacationRead) string {
	var lines []string
	for _, r := range reads {
		line := vacationLine(r.now)
		if r.err != nil {
			line = "⚠️ No lo puedo leer: " + reason(r.err)
		}
		lines = append(lines, titled(b.label(r.account), line))
	}
	return strings.Join(lines, "\n\n")
}

const vacationTitle = "🏖 <b>Vacaciones</b>\n\n"

func vacationView(parts ...any) string { return viewOf(viewVacation, parts...) }

// onVacation takes the presses of the holiday panels.
func (b *botState) onVacation(ctx context.Context, press commands.Press, args []string) (string, error) {
	show := func(p panel) error { return b.show(ctx, press.Chat, press.Message.MessageID, p) }
	if len(args) == 0 {
		if b.accounts.Several() {
			return "", show(b.vacationHome(b.readVacations(ctx, b.accounts.List(), readLimit)))
		}
		args = []string{refOf(b.accounts.List()[0].Name)}
	}
	who := args[0]
	accounts, ok := b.accountsOf(who)
	if !ok {
		return oldButton, show(b.homePanel(ctx))
	}
	if len(args) == 1 {
		return "", show(b.vacationDates(ctx, who, accounts, ""))
	}
	switch args[1] {
	case vacationWrite:
		return "", b.askDay(ctx, who)
	case vacationEnd:
		return "", show(b.setVacations(ctx, who, accounts, time.Time{}))
	}
	day, err := time.ParseInLocation(dayLayout, args[1], time.Local)
	if err != nil || !inVacationRange(day, time.Now()) {
		return "Esa fecha ya no vale, elige otra", show(b.vacationDates(ctx, who, accounts, ""))
	}
	if len(args) == 3 && args[2] == vacationYes {
		return "", show(b.setVacations(ctx, who, accounts, day))
	}
	return "", show(b.confirmVacation(ctx, who, accounts, day))
}

func (b *botState) vacationHome(reads []vacationRead) panel {
	keys := &telegram.Keyboard{}
	accounts := b.accounts.List()
	for _, a := range accounts {
		keys.Rows = append(keys.Rows, []telegram.Button{nav("🏖 "+b.accountName(a), vacationView(refOf(a.Name)))})
	}
	all := "🏖 Todas"
	if len(accounts) == 2 {
		all = "🏖 Las dos"
	}
	keys.Rows = append(keys.Rows, []telegram.Button{nav(all, vacationView(allOf(accounts)))}, menuRow())
	return panel{text: vacationTitle + b.vacationLines(reads), keys: keys}
}

func (b *botState) vacationDates(ctx context.Context, who string, accounts []*account.Account, note string) panel {
	reads := b.readVacations(ctx, accounts, readLimit)
	text := vacationTitle + b.vacationLines(reads) + "\n\n¿Hasta cuándo?"
	if note != "" {
		text += "\n\n⚠️ " + note
	}
	on := slices.ContainsFunc(reads, func(r vacationRead) bool { return r.now.On })
	return panel{text: text, keys: vacationKeys(who, on, false, time.Now())}
}

func vacationKeys(who string, on, asking bool, now time.Time) *telegram.Keyboard {
	today := midnight(now)
	day := func(label string, until time.Time) telegram.Button {
		return nav(label+", el "+until.Format("02/01"), vacationView(who, until.Format(dayLayout)))
	}
	write := nav("📅 Otra fecha", vacationView(who, vacationWrite))
	if asking {
		write = nav("✖️ Cancelar", vacationView(who))
	}
	keys := keyboard(
		[]telegram.Button{day("1 semana", today.AddDate(0, 0, 7)), day("2 semanas", today.AddDate(0, 0, 14))},
		[]telegram.Button{day("1 mes", today.AddDate(0, 1, 0)), day("45 días", lastVacationDay(now))},
		[]telegram.Button{write},
	)
	if on {
		keys.Rows = append(keys.Rows, []telegram.Button{nav("🏁 Acabar las vacaciones", vacationView(who, vacationEnd))})
	}
	keys.Rows = append(keys.Rows, menuRow())
	return keys
}

// confirmVacation shows the site's own conditions, or it would look as if the listings were hidden.
func (b *botState) confirmVacation(ctx context.Context, who string, accounts []*account.Account, until time.Time) panel {
	reads := b.readVacations(ctx, accounts, readLimit)
	var conditions []string
	var unread []vacationRead
	for _, r := range reads {
		if r.err != nil {
			unread = append(unread, r)
		}
		for _, condition := range r.now.Conditions {
			if line := "- " + telegram.Escape(condition); !slices.Contains(conditions, line) {
				conditions = append(conditions, line)
			}
		}
	}
	whose := " en las " + strconv.Itoa(len(accounts)) + " cuentas"
	if len(accounts) == 1 {
		whose = b.ofAccount(accounts[0])
	}
	text := "🏖 ¿Vacaciones" + whose + " hasta el <b>" + until.Format("02/01/2006") + "</b>?"
	if len(unread) > 0 {
		text += "\n\n" + b.vacationLines(unread)
	}
	back := nav("‹ Volver", vacationView(who))
	if len(conditions) == 0 {
		text += "\n\n⚠️ Wallapop no dice qué supone, así que no sigo."
		return panel{text: text, keys: keyboard([]telegram.Button{nav("🔄 Otra vez", vacationView(who, until.Format(dayLayout))), back})}
	}
	text += "\n\n" + strings.Join(conditions, "\n")
	return panel{text: text, keys: keyboard([]telegram.Button{nav("🏖 Sí, ponerlo", vacationView(who, until.Format(dayLayout), vacationYes)), back})}
}

// setVacations tells how it went account by account. A zero date ends them.
func (b *botState) setVacations(ctx context.Context, who string, accounts []*account.Account, until time.Time) panel {
	blocks := make([]string, len(accounts))
	var wg sync.WaitGroup
	for i, a := range accounts {
		wg.Go(func() { blocks[i] = titled(b.label(a), b.changeVacation(ctx, a, until)) })
	}
	wg.Wait()
	return panel{text: vacationTitle + strings.Join(blocks, "\n\n"), keys: keyboard(
		[]telegram.Button{nav("📅 Cambiar", vacationView(who))}, menuRow(),
	)}
}

// changeVacation says what Wallapop shows afterwards, whatever the call answered.
func (b *botState) changeVacation(ctx context.Context, a *account.Account, until time.Time) string {
	failed := b.setVacation(ctx, a, until)
	if failed != nil {
		b.log.Error("could not change the holiday mode", "account", a.Name, "err", failed)
	}
	read := b.readVacations(context.WithoutCancel(ctx), []*account.Account{a}, callLimit)[0]
	now := read.now
	switch done := now.On == !until.IsZero() && now.Until.Equal(until); {
	case read.err != nil && failed != nil:
		return "⚠️ No lo he podido cambiar ni comprobar: " + reason(failed)
	case read.err != nil:
		return "❓ Pedido, pero no lo he podido comprobar: " + reason(read.err)
	case done && now.On:
		return "✅ " + vacationLine(now)
	case done:
		return "✅ Sin vacaciones"
	case failed != nil:
		return "⚠️ Wallapop no lo ha cambiado: " + reason(failed) + "\nAhora: " + vacationLine(now)
	}
	return "⚠️ Wallapop no muestra el cambio\nAhora: " + vacationLine(now)
}

func (b *botState) setVacation(ctx context.Context, a *account.Account, until time.Time) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	done, ok := a.Use()
	if !ok {
		return errAccountGone
	}
	defer done()
	shop, err := b.shop(ctx, a)
	if err != nil {
		return err
	}
	return shop.SetVacation(ctx, until)
}

func (b *botState) askDay(ctx context.Context, who string) error {
	return b.openPrompt(ctx, "📅 ¿Hasta qué día? Como 15/1", inbox.Link{Vacation: who})
}

// onDay takes the date written for the holidays, and goes on in the menu.
func (b *botState) onDay(ctx context.Context, req commands.Request, who string) {
	accounts, ok := b.accountsOf(who)
	if !ok {
		b.hint(ctx, 0, accountGone+".")
		return
	}
	b.leaveMenuPrompt(ctx)
	var p panel
	if day, err := parseDay(req.Args, time.Now()); err != nil {
		p = b.vacationDates(ctx, who, accounts, "«"+telegram.Escape(telegram.Cut(req.Args, nameLimit))+"» "+telegram.Escape(err.Error())+".")
	} else {
		p = b.confirmVacation(ctx, who, accounts, day)
	}
	if err := b.show(ctx, req.ChatID(), b.panelID(), p); err != nil {
		b.log.Error("could not show the holidays", "err", err)
		return
	}
	_ = b.bot.To(req.ChatID()).Delete(ctx, req.MessageID)
}
