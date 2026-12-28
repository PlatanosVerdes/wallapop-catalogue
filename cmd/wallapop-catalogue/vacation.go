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

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// viewVacation alone asks for the account. After it come the account or everyAccount, and then a date
// to confirm, vacationEnd or vacationWrite.
const (
	viewVacation  = "vac"
	everyAccount  = "all"
	vacationEnd   = "end"
	vacationWrite = "ask"
	vacationYes   = "yes"

	dayLayout = "2006-01-02"
	// menuLimit is how long the menu waits to know who is on holiday.
	menuLimit = 4 * time.Second
)

type vacationRead struct {
	n   int
	now wallapop.Vacation
	err error
}

// readVacations asks Wallapop every time: it can be changed there too.
func (b *botState) readVacations(ctx context.Context, accounts []int, limit time.Duration) []vacationRead {
	reads := make([]vacationRead, len(accounts))
	var wg sync.WaitGroup
	for i, n := range accounts {
		wg.Go(func() {
			now, err := bounded(ctx, b, limit, func(ctx context.Context) (wallapop.Vacation, error) { return b.readVacation(ctx, n) })
			reads[i] = vacationRead{n: n, now: now, err: err}
		})
	}
	wg.Wait()
	return reads
}

func (b *botState) readVacation(ctx context.Context, n int) (wallapop.Vacation, error) {
	shop, err := b.shop(ctx, n)
	if err != nil {
		return wallapop.Vacation{}, err
	}
	return shop.Vacation(ctx)
}

func (b *botState) everyone() []int {
	all := make([]int, len(b.accounts))
	for n := range all {
		all[n] = n
	}
	return all
}

func (b *botState) accountsOf(who string) ([]int, bool) {
	if who == everyAccount {
		return b.everyone(), true
	}
	n, err := strconv.Atoi(who)
	return []int{n}, err == nil && n >= 0 && n < len(b.accounts)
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
		return time.Time{}, errors.New("no es una fecha. Escríbela como 15/1 o 15/01/2027")
	}
	if !inVacationRange(day, now) {
		return time.Time{}, errors.New("tiene que ser entre hoy y el " + lastVacationDay(now).Format("02/01/2006") + ", que es lo que deja Wallapop")
	}
	return day, nil
}

func vacationLine(v wallapop.Vacation) string {
	switch {
	case !v.On:
		return "No está de vacaciones"
	case v.Until.IsZero():
		return "🏖 De vacaciones"
	}
	return "🏖 De vacaciones hasta el " + v.Until.Format("02/01")
}

func (b *botState) vacationLines(reads []vacationRead) string {
	var lines []string
	for _, r := range reads {
		line := vacationLine(r.now)
		if r.err != nil {
			line = "⚠️ No lo he podido leer: " + reason(r.err)
		}
		lines = append(lines, titled(b.accounts[r.n].Label(), line))
	}
	return strings.Join(lines, "\n\n")
}

const vacationTitle = "🏖 <b>Modo vacaciones</b>\n\n"

func vacationView(parts ...any) string {
	return strings.TrimSpace(fmt.Sprintln(append([]any{viewVacation}, parts...)...))
}

// onVacation takes the presses of the holiday panels.
func (b *botState) onVacation(ctx context.Context, press commands.Press, args []string) (string, error) {
	show := func(p panel) error { return b.show(ctx, press.Chat, press.Message.MessageID, p) }
	if len(args) == 0 {
		if len(b.accounts) > 1 {
			return "", show(b.vacationHome(b.readVacations(ctx, b.everyone(), readLimit)))
		}
		args = []string{"0"}
	}
	who := args[0]
	accounts, ok := b.accountsOf(who)
	if !ok {
		return "Esa cuenta ya no está", show(b.homePanel(ctx))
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
	for n := range b.accounts {
		keys.Rows = append(keys.Rows, []telegram.Button{nav("🏖 "+b.accountName(n), vacationView(n))})
	}
	all := "🏖 Todas"
	if len(b.accounts) == 2 {
		all = "🏖 Las dos"
	}
	keys.Rows = append(keys.Rows, []telegram.Button{nav(all, vacationView(everyAccount))}, menuRow())
	return panel{text: vacationTitle + b.vacationLines(reads) + "\n\n¿De qué cuenta?", keys: keys}
}

func (b *botState) vacationDates(ctx context.Context, who string, accounts []int, note string) panel {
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
func (b *botState) confirmVacation(ctx context.Context, who string, accounts []int, until time.Time) panel {
	reads := b.readVacations(ctx, accounts, readLimit)
	var names, conditions []string
	var unread []vacationRead
	for _, r := range reads {
		names = append(names, bold(b.accountName(r.n)))
		if r.err != nil {
			unread = append(unread, r)
		}
		for _, condition := range r.now.Conditions {
			if line := "- " + telegram.Escape(condition); !slices.Contains(conditions, line) {
				conditions = append(conditions, line)
			}
		}
	}
	text := vacationTitle + "¿Poner " + strings.Join(names, " y ") + " de vacaciones hasta el <b>" + until.Format("02/01/2006") + "</b>, ese día incluido?"
	if len(unread) > 0 {
		text += "\n\n" + b.vacationLines(unread)
	}
	back := nav("‹ Volver", vacationView(who))
	if len(conditions) == 0 {
		text += "\n\n⚠️ Wallapop no me ha dicho qué supone, así que no sigo."
		return panel{text: text, keys: keyboard([]telegram.Button{nav("🔄 Otra vez", vacationView(who, until.Format(dayLayout))), back})}
	}
	text += "\n\nEsto es lo que dice Wallapop:\n" + strings.Join(conditions, "\n")
	return panel{text: text, keys: keyboard([]telegram.Button{nav("🏖 Sí, ponerlo", vacationView(who, until.Format(dayLayout), vacationYes)), back})}
}

// setVacations tells how it went account by account. A zero date ends them.
func (b *botState) setVacations(ctx context.Context, who string, accounts []int, until time.Time) panel {
	blocks := make([]string, len(accounts))
	var wg sync.WaitGroup
	for i, n := range accounts {
		wg.Go(func() { blocks[i] = titled(b.accounts[n].Label(), b.changeVacation(ctx, n, until)) })
	}
	wg.Wait()
	return panel{text: vacationTitle + strings.Join(blocks, "\n\n"), keys: keyboard(
		[]telegram.Button{nav("📅 Cambiar", vacationView(who))}, menuRow(),
	)}
}

// changeVacation says what Wallapop shows afterwards, whatever the call answered.
func (b *botState) changeVacation(ctx context.Context, n int, until time.Time) string {
	failed := b.setVacation(ctx, n, until)
	if failed != nil {
		b.log.Error("could not change the holiday mode", "account", b.accounts[n].Name, "err", failed)
	}
	read := b.readVacations(context.WithoutCancel(ctx), []int{n}, callLimit)[0]
	now := read.now
	switch done := now.On == !until.IsZero() && now.Until.Equal(until); {
	case read.err != nil && failed != nil:
		return "⚠️ No lo he podido cambiar ni comprobar: " + reason(failed)
	case read.err != nil:
		return "❓ Se lo he pedido a Wallapop, pero no he podido comprobar cómo ha quedado: " + reason(read.err)
	case done && now.On:
		return "✅ " + vacationLine(now)
	case done:
		return "✅ Ya no está de vacaciones"
	case failed != nil:
		return "⚠️ Wallapop no lo ha cambiado: " + reason(failed) + "\nAhora mismo: " + vacationLine(now)
	}
	return "⚠️ Wallapop no muestra lo que le he pedido\nAhora mismo: " + vacationLine(now)
}

func (b *botState) setVacation(ctx context.Context, n int, until time.Time) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	shop, err := b.shop(ctx, n)
	if err != nil {
		return err
	}
	return shop.SetVacation(ctx, until)
}

func (b *botState) askDay(ctx context.Context, who string) error {
	return b.openPrompt(ctx, "📅 Escribe hasta qué día, como 15/1 o 15/01/2027", inbox.Link{Vacation: who})
}

// onDay takes the date written for the holidays, and goes on in the menu.
func (b *botState) onDay(ctx context.Context, req commands.Request, who string) {
	accounts, ok := b.accountsOf(who)
	if !ok {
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
