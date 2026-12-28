package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// openHolidays goes there as the owner does.
func (d *desk) openHolidays(t *testing.T, id int64) shown {
	t.Helper()
	d.tap(t, id, "Cuentas")
	return d.tap(t, id, "Vacaciones")
}

func openMenu(t *testing.T) (*desk, int64) {
	t.Helper()
	d := newDesk(t)
	id, err := d.fresh(t.Context(), "42", 0, d.homePanel(t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	return d, id
}

func TestHolidaysInBothAccounts(t *testing.T) {
	t.Parallel()
	d, id := openMenu(t)
	until := midnight(time.Now()).AddDate(0, 0, 14)
	wants(t, d.openHolidays(t, id).text, "<b>north</b> no\n<b>south</b> no")
	d.tap(t, id, "Todas")
	ask := d.tap(t, id, "14 días, "+until.Format("02/01"))
	wants(t, ask.text, "en <b>north</b> y <b>south</b> hasta el <b>"+until.Format("02/01/2006"), "No se podrán &lt;comprar&gt;\nSeguirán visibles")
	if strings.Count(ask.text, "Seguirán visibles") != 1 || len(d.shops[0].done()) != 0 {
		t.Errorf("asks %s", ask.text)
	}
	d.shops[1].fail["set vacation"] = errors.New("answered <500>")
	m := d.tap(t, id, "Sí")
	wants(t, m.text, "🏖 <b>north</b> hasta el "+until.Format("02/01"), "<b>south</b> ⚠️ no ha cambiado: Answered &lt;500&gt;")
	for _, shop := range d.shops {
		if got := shop.done(); !slices.Equal(got, []string{"set vacation " + until.Format(dayLayout)}) {
			t.Errorf("did %v", got)
		}
	}

	menu := d.tap(t, id, "Menú")
	wants(t, menu.text, "🏖 Hasta el "+until.Format("02/01"))
	if !menu.has("Vacaciones") {
		t.Errorf("the menu offers %+v", menu.keys)
	}
	d.tap(t, id, "Vacaciones")
	wants(t, d.tap(t, id, "north").text, "🏖 <b>north</b>, hasta el "+until.Format("02/01"))
	wants(t, d.tap(t, id, "Acabar ahora").text, "<b>north</b> ya no está de vacaciones")
	if got := d.shops[0].done(); got[len(got)-1] != "set vacation 0001-01-01" || len(d.shops[1].done()) != 1 {
		t.Errorf("did %v", got)
	}
}

func TestHolidaysTellWhatWallapopShows(t *testing.T) {
	t.Parallel()
	d, _ := openMenu(t)
	until := midnight(time.Now()).AddDate(0, 0, 7)
	d.shops[0].fail["vacation"] = errors.New("answered 502")
	wants(t, d.setVacations(t.Context(), refOf("north"), d.accounts.List()[:1], until).text, "❓", "no lo he podido comprobar", "502")
	d.shops[0].fail["set vacation"] = errors.New("boom")
	wants(t, d.setVacations(t.Context(), refOf("north"), d.accounts.List()[:1], until).text, "ni comprobar: Boom")
	// The call fails but Wallapop did it.
	delete(d.shops[0].fail, "vacation")
	d.shops[0].vacation = wallapop.Vacation{On: true, Until: until}
	wants(t, d.setVacations(t.Context(), refOf("north"), d.accounts.List()[:1], until).text, "🏖 <b>north</b> hasta el")
	delete(d.shops[0].fail, "set vacation")
	d.shops[0].undated = true
	wants(t, d.setVacations(t.Context(), refOf("north"), d.accounts.List()[:1], until).text, "⚠️ Wallapop no muestra el cambio, sigue de vacaciones")
	d.shops[0].fail["vacation"] = errors.New("answered 502")
	p := d.confirmVacation(t.Context(), refOf("north"), d.accounts.List()[:1], until)
	wants(t, p.text, "así que no sigo")
	if (shown{keys: *p.keys}).has("Sí") {
		t.Error("it goes on without the conditions")
	}
}

func TestTheMenuOpensWithoutTheHolidays(t *testing.T) {
	t.Parallel()
	d, id := openMenu(t)
	d.shops[0].fail["vacation"] = errors.New("answered 502")
	d.shops[1].vacation = wallapop.Vacation{On: true}
	m := d.tap(t, id, "Cuentas")
	m = d.tap(t, m.id, "Menú")
	wants(t, m.text, "<b>north</b> sin revisar todavía\n<b>south</b> sin revisar todavía\n🏖 De vacaciones")
	if !m.has("Vacaciones") {
		t.Errorf("the menu is %+v", m.keys)
	}
}

func TestWritingTheDate(t *testing.T) {
	t.Parallel()
	d, id := openMenu(t)
	d.openHolidays(t, id)
	d.tap(t, id, "north")
	if m := d.tap(t, id, "Otra fecha"); !m.has("Cancelar") || !d.phone.last(t).asks {
		t.Fatalf("the chat is %+v", d.phone.alive())
	}
	if m := d.tap(t, id, "Cancelar"); m.has("Cancelar") || d.phone.count() != 1 {
		t.Errorf("the chat is %+v", d.phone.alive())
	}
	d.tap(t, id, "Otra fecha")
	d.reply(7, d.phone.last(t).id, "31/2 <x>")
	m := d.phone.message(id)
	wants(t, m.text, "31/2 &lt;x&gt;", "no es una fecha")
	d.expectChat(t, 1, 7)

	until := midnight(time.Now()).AddDate(0, 0, 20)
	d.tap(t, id, "Otra fecha")
	d.reply(8, d.phone.last(t).id, until.Format("2/1"))
	wants(t, d.phone.message(id).text, "hasta el <b>"+until.Format("02/01/2006"))
	d.expectChat(t, 1, 7, 8)
	if len(d.shops[0].done()) != 0 {
		t.Fatal("it did not ask")
	}
	d.tap(t, id, "Sí")
	if got := d.shops[0].done(); !slices.Equal(got, []string{"set vacation " + until.Format(dayLayout)}) {
		t.Errorf("did %v", got)
	}
	d.press(id, vacationView(0, midnight(time.Now()).AddDate(0, 0, -1).Format(dayLayout), pressYes))
	d.lanes.Wait()
	wants(t, d.phone.toast(), "ya no vale")
	if len(d.shops[0].done()) != 1 {
		t.Error("a past date was sent")
	}
}

func TestParseDay(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 23, 30, 0, 0, time.Local)
	for text, want := range map[string]string{
		"15/1": "2027-01-15", " 15/01/2027 ": "2027-01-15", "28/12": "2026-12-28", "31/12": "2026-12-31", "11/2": "2027-02-11",
		"12/2": "", "27/12/2026": "", "27/12": "", "30/2": "", "15/1/27": "", "": "", "mañana": "", "15": "", "15/01/2028": "",
	} {
		got, err := parseDay(text, now)
		if (err != nil) != (want == "") || (err == nil && got.Format(dayLayout) != want) {
			t.Errorf("%q reads %v, %v, want %q", text, got, err, want)
		}
	}
}

func TestVacationButtonsFit(t *testing.T) {
	t.Parallel()
	for _, row := range vacationKeys(allOf(nil), true, true, false, time.Now()).Rows {
		for _, button := range row {
			if data := button.Data + " " + pressYes; len(data) > telegram.DataLimit {
				t.Errorf("%q is too long", data)
			}
		}
	}
}

// A renewal of the session does not listen to its context.
func TestTheMenuDoesNotWaitForASlowRenewal(t *testing.T) {
	t.Parallel()
	d, _ := openMenu(t)
	release, ended := make(chan struct{}), make(chan error, 1)
	open := d.open
	d.open = func(ctx context.Context, a *account.Account) (shop, error) {
		if a.Name == "south" {
			<-release
			ended <- ctx.Err()
		}
		return open(ctx, a)
	}
	d.shops[0].vacation = wallapop.Vacation{On: true}
	start := time.Now()
	reads := d.readVacations(t.Context(), d.accounts.List(), 50*time.Millisecond)
	if took := time.Since(start); took > 3*time.Second || !reads[0].now.On || !errors.Is(reads[1].err, context.DeadlineExceeded) {
		t.Errorf("read %+v in %s", reads, took)
	}
	stopped := make(chan struct{})
	go func() { d.lanes.Wait(); close(stopped) }()
	select {
	case <-stopped:
		t.Error("a stop would cut the renewal")
	case <-time.After(20 * time.Millisecond):
	}
	close(release)
	<-ended
	<-stopped
}
