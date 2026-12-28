package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// pasted is a session as it is copied from the browser, whose user is the first part of it.
func pasted(user string) string { return user + "..s3cretS3ssion.payload-1.tag" }

type journal struct {
	mu  sync.Mutex
	raw bytes.Buffer
}

func (j *journal) Write(line []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.raw.Write(line)
}

func (j *journal) String() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.raw.String()
}

// keyDesk has users 1 and 2 in its accounts, and learns whose a session is from its first part.
func keyDesk(t *testing.T) (*desk, int64, *journal) {
	t.Helper()
	return keyDeskAt(t, t.TempDir(), &phone{})
}

func keyDeskAt(t *testing.T, dir string, p *phone) (*desk, int64, *journal) {
	t.Helper()
	d, log := openDesk(t, dir, p), &journal{}
	d.log = slog.New(slog.NewTextHandler(log, nil))
	for n, a := range d.accounts.List() {
		if _, err := a.Store.Load(); err == nil {
			continue
		}
		sess := session.New(fmt.Sprint(n+1, ".b.c.d.e"))
		sess.UserID = fmt.Sprint(n + 1)
		if err := a.Store.Save(sess); err != nil {
			t.Fatal(err)
		}
	}
	d.renew = func(_ context.Context, store *session.Store) error {
		user, _, _ := strings.Cut(store.Current().CookieValue, ".")
		switch user {
		case "dead":
			return wallapop.ErrUnauthorized
		case "down":
			return errors.New("answered 502")
		case "nobody":
			return nil
		}
		sess := store.Current()
		sess.UserID, sess.Nickname = user, "User <"+user+">"
		return store.Save(sess)
	}
	id, err := d.fresh(t.Context(), "42", 0, d.settingsHome(time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	return d, id, log
}

// paste answers the open prompt with a session.
func (d *desk) paste(t *testing.T, id int64, text string) {
	t.Helper()
	prompt := d.phone.last(t)
	if !prompt.asks {
		t.Fatalf("nothing is asked: %+v", prompt)
	}
	d.reply(id, prompt.id, text)
}

// keepsNoSecret looks for a pasted session everywhere but in the files of sessions.
func (d *desk) keepsNoSecret(t *testing.T, log *journal) {
	t.Helper()
	const secret = "s3cretS3ssion"
	if strings.Contains(log.String(), secret) {
		t.Errorf("the log has it: %s", log)
	}
	d.phone.set(func(p *phone) {
		if strings.Contains(fmt.Sprint(p.chat, p.toasts), secret) {
			t.Error("the chat has it")
		}
	})
	err := filepath.WalkDir(d.cfg.DataDir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || e.Name() == "session.json" {
			return err
		}
		raw, err := os.ReadFile(path)
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("%s has it", path)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

func TestAddingAnAccount(t *testing.T) {
	t.Parallel()
	d, id, log := keyDesk(t)
	var started []*account.Account
	d.start = func(a *account.Account) { started = append(started, a) }
	wants(t, d.tap(t, id, "Añadir cuenta").text, "Añadir cuenta", session.DefaultCookieName)
	wants(t, d.phone.last(t).text, "Pégame la sesión de Wallapop")
	d.paste(t, 5, pasted("9"))

	m := d.phone.last(t)
	wants(t, m.text, "✅ <b>User &lt;9&gt;</b>. ¿Añadirla?")
	if !slices.Equal(d.phone.erased(), []int64{5}) || d.phone.count() != 1 || len(d.accounts.List()) != 2 {
		t.Fatalf("erased %v, %d messages left and %d accounts", d.phone.erased(), d.phone.count(), len(d.accounts.List()))
	}
	yes := m.button(t, "Sí")
	m = d.tap(t, id, "Sí")
	wants(t, m.text, "User &lt;9&gt;")
	if len(d.accounts.List()) != 3 || len(started) != 1 || started[0] != d.at(2) {
		t.Fatalf("%d accounts, and started %v", len(d.accounts.List()), started)
	}
	d.press(id, yes)
	d.lanes.Wait()
	if len(d.accounts.List()) != 3 {
		t.Error("a second yes added another")
	}
	if len(d.shops[0].done())+len(d.shops[1].done()) > 0 {
		t.Error("something went to Wallapop")
	}
	d.keepsNoSecret(t, log)
}

func TestAnAccountNotAdded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		user string
		then func(*testing.T, *desk, int64)
	}{
		"no":      {"9", func(t *testing.T, d *desk, id int64) { d.tap(t, id, "No") }},
		"timeout": {"9", func(t *testing.T, d *desk, _ int64) { d.takeTrial(d.trial.id) }},
		"dead":    {"dead", nil},
		"taken":   {"2", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, id, log := keyDesk(t)
			d.tap(t, id, "Añadir cuenta")
			d.paste(t, 5, pasted(tc.user))
			if tc.then != nil {
				yes := d.phone.message(id).button(t, "Sí")
				tc.then(t, d, id)
				d.press(id, yes)
				d.lanes.Wait()
				if got := d.phone.toast(); got != "Ya no vale, pégala otra vez" {
					t.Errorf("says %q", got)
				}
			}
			if len(d.accounts.List()) != 2 || d.trial != nil || !slices.Equal(d.phone.erased(), []int64{5}) {
				t.Errorf("%d accounts, trial %v, erased %v", len(d.accounts.List()), d.trial, d.phone.erased())
			}
			d.keepsNoSecret(t, log)
		})
	}
}

func TestATrialEndsByItself(t *testing.T) {
	t.Parallel()
	d, id, _ := keyDesk(t)
	d.trialFor = 0
	d.tap(t, id, "Añadir cuenta")
	d.paste(t, 5, pasted("9"))
	eventually(t, func() string {
		d.mu.Lock()
		defer d.mu.Unlock()
		return fmt.Sprint(d.trial == nil)
	}, "true")
}

func TestARestartForgetsATrial(t *testing.T) {
	t.Parallel()
	d, id, _ := keyDesk(t)
	d.tap(t, id, "Añadir cuenta")
	d.paste(t, 5, pasted("9"))
	again, _, _ := keyDeskAt(t, d.cfg.DataDir, d.phone)
	again.press(id, d.phone.message(id).button(t, "Sí"))
	again.lanes.Wait()
	if len(again.accounts.List()) != 2 {
		t.Error("it was added")
	}
}

func TestWhyASessionIsNotTaken(t *testing.T) {
	t.Parallel()
	d, id, log := keyDesk(t)
	for n, tc := range []struct{ text, want string }{
		{pasted("dead"), "Wallapop no acepta esa sesión"},
		{pasted("down"), "No la he podido comprobar"},
		{pasted("nobody"), "No sé de quién es"},
		{pasted("1"), "Ya tienes esa cuenta"},
		{"not a s3cretS3ssion", "Eso no es una sesión"},
	} {
		d.press(id, settingsView(newAccount))
		d.lanes.Wait()
		d.paste(t, int64(10+n), tc.text)
		wants(t, d.phone.message(id).text, tc.want)
	}
	if got := d.phone.erased(); !slices.Equal(got, []int64{10, 11, 12, 13, 14}) {
		t.Errorf("erased %v", got)
	}
	d.keepsNoSecret(t, log)
}

func TestASessionOutsideItsPrompt(t *testing.T) {
	t.Parallel()
	d, id, log := keyDesk(t)
	card := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	d.tap(t, card.id, "Responder")
	answer := d.phone.last(t).id
	d.tap(t, id, "Añadir cuenta")
	closed := d.phone.last(t).id
	d.tap(t, id, "Cancelar")
	for n, to := range []int64{0, card.id, answer, closed, 999} {
		message := int64(10 + n)
		d.reply(message, to, "look: "+pasted("eyJhbGciOiJkaXIifQ"))
		if !slices.Contains(d.phone.erased(), message) {
			t.Errorf("the one to %d is still in the chat", to)
		}
		wants(t, d.phone.last(t).text, "Borrado y sin enviar")
	}
	if got := d.shops[0].done(); len(got) > 0 || len(d.book.Unfinished()) > 0 {
		t.Errorf("did %q", got)
	}
	d.keepsNoSecret(t, log)
}

func TestASessionThatCannotBeDeleted(t *testing.T) {
	t.Parallel()
	d, id, log := keyDesk(t)
	d.tap(t, id, "Añadir cuenta")
	prompt := d.phone.last(t).id
	d.phone.set(func(p *phone) { p.stuck = true })
	d.reply(5, prompt, pasted("9"))
	if !slices.ContainsFunc(d.phone.alive(), func(m shown) bool {
		return strings.Contains(m.text, "bórralo tú") && strings.Contains(m.replyTo, "5")
	}) {
		t.Errorf("it does not say so: %+v", d.phone.alive())
	}
	d.keepsNoSecret(t, log)
}

// loosePaste is a session as long as the ones recognised anywhere.
func loosePaste() string { return pasted("eyJhbGciOiJkaXIifQ") }

func (d *desk) times(part string) int {
	n := 0
	for _, m := range d.phone.alive() {
		n += strings.Count(m.text, part)
	}
	return n
}

func TestNormalTextsStillGoOut(t *testing.T) {
	t.Parallel()
	d, _, _ := keyDesk(t)
	card := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	var want []string
	for n, text := range []string{"vale....gracias", "foto.de.la.moto.jpg", "www.mi.tienda.com.es"} {
		d.reply(int64(5+n), card.id, text)
		want = append(want, "send c: "+text)
	}
	if got := d.shops[0].done(); !slices.Equal(got, want) {
		t.Errorf("did %q", got)
	}
}

func TestAStuckSessionIsNotSaidToBeDeleted(t *testing.T) {
	t.Parallel()
	d, _, log := keyDesk(t)
	d.phone.set(func(p *phone) { p.stuck = true })
	d.reply(5, 0, loosePaste())
	if d.times("Borrado") != 0 || d.times("🔒 Sin enviar") != 1 || d.times("bórralo tú") != 1 || len(d.book.Wiping()) != 0 {
		t.Errorf("the chat is %+v", d.phone.alive())
	}
	d.keepsNoSecret(t, log)
}

func TestASessionPastedWhileTelegramFails(t *testing.T) {
	t.Parallel()
	for name, restart := range map[string]bool{"running": false, "after a restart": true} {
		for how, stuck := range map[string]bool{"deleted": false, "warned": true} {
			t.Run(name+" "+how, func(t *testing.T) {
				t.Parallel()
				d, _, log := keyDesk(t)
				d.phone.set(func(p *phone) { p.status = http.StatusTooManyRequests })
				d.reply(5, 0, loosePaste())
				d.wipeAgain(t.Context())
				d.lanes.Wait()
				if got := d.book.Wiping(); !slices.Equal(got, []int64{5}) {
					t.Fatalf("remembers %v", got)
				}
				d.keepsNoSecret(t, log)
				d.phone.set(func(p *phone) { p.status, p.stuck = 0, stuck })
				if restart {
					d = openDesk(t, d.cfg.DataDir, d.phone)
				}
				for range 2 {
					d.wipeAgain(t.Context())
					d.lanes.Wait()
				}
				if deleted := slices.Contains(d.phone.erased(), 5); deleted == stuck || (d.times("bórralo tú") == 1) != stuck || len(d.book.Wiping()) != 0 {
					t.Errorf("erased %v, the chat is %+v", d.phone.erased(), d.phone.alive())
				}
			})
		}
	}
}

func TestASessionInACaption(t *testing.T) {
	t.Parallel()
	d, _, log := keyDesk(t)
	card := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	for n, to := range []int64{0, card.id} {
		msg := &telegram.Message{MessageID: int64(5 + n), Caption: loosePaste(), Date: time.Now().Unix(), Chat: telegram.Chat{ID: 42}}
		if to != 0 {
			msg.ReplyTo = &telegram.Message{MessageID: to}
		}
		d.l.Handle(t.Context(), telegram.Update{Message: msg})
		d.lanes.Wait()
		wants(t, d.phone.last(t).text, "Borrado y sin enviar")
	}
	if got := d.phone.erased(); !slices.Equal(got, []int64{5, 6}) || len(d.shops[0].done()) > 0 {
		t.Errorf("erased %v and did %v", got, d.shops[0].done())
	}
	d.keepsNoSecret(t, log)
}

func TestAHolidayQuestionOfTheOldVersion(t *testing.T) {
	t.Parallel()
	d, _, _ := keyDesk(t)
	if err := d.openPrompt(t.Context(), "¿Hasta cuándo?", inbox.Link{Vacation: "0"}); err != nil {
		t.Fatal(err)
	}
	prompt := d.phone.last(t)
	d.reply(5, prompt.id, "15/1")
	wants(t, d.phone.last(t).text, oldButton)
	if !d.phone.message(prompt.id).gone || len(d.shops[0].done())+len(d.shops[1].done()) > 0 {
		t.Error("the question stays, or something changed")
	}
}

func TestChangingASession(t *testing.T) {
	t.Parallel()
	d, id, log := keyDesk(t)
	var early []*account.Account
	d.passSoon = func(a *account.Account) { early = append(early, a) }
	south := d.at(1)
	if err := reactivate.SaveResult(south.Dir, reactivate.Result{Error: "x", NeedsHuman: true}); err != nil {
		t.Fatal(err)
	}
	if err := d.warn(t.Context(), south, inbox.SessionRejected, nil); err != nil {
		t.Fatal(err)
	}
	early = nil
	alert := d.phone.last(t)
	d.tap(t, alert.id, "Cambiar sesión")
	if !d.phone.message(id).gone {
		t.Error("the menu stays above")
	}
	menu := d.panelID()
	d.paste(t, 5, pasted("9"))
	wants(t, d.phone.message(menu).text, "Es de otro usuario")

	d.tap(t, menu, "Otra vez")
	d.paste(t, 6, pasted("2"))
	wants(t, d.phone.message(menu).text, "✅ Sesión de User &lt;2&gt; cambiada")
	if sess := south.Store.Current(); sess.CookieValue != pasted("2") {
		t.Error("it was not stored")
	}
	if len(early) != 1 || early[0] != south || len(d.accounts.List()) != 2 {
		t.Errorf("brought forward %v, with %d accounts", early, len(d.accounts.List()))
	}
	d.keepsNoSecret(t, log)
}

func TestRemovingAnAccount(t *testing.T) {
	t.Parallel()
	d, id, _ := keyDesk(t)
	north := d.at(0)
	card := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	other := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("o"), Messages: texts("hi")})
	if err := d.warn(t.Context(), north, inbox.SessionRejected, nil); err != nil {
		t.Fatal(err)
	}
	alert := d.phone.last(t)
	d.tap(t, card.id, "Responder")
	prompt := d.phone.last(t).id
	answer := d.phone.message(other.id).button(t, "Responder")

	d.press(id, settingsView(refOf("north")))
	d.lanes.Wait()
	wants(t, d.tap(t, id, "Quitar cuenta").text, "¿Quitar <b>north</b> del bot? En Wallapop no cambia nada")
	wants(t, d.tap(t, id, "Sí, quitar").text, "✅ <b>north</b> quitada")

	for _, m := range []shown{card, alert} {
		if left := d.phone.message(m.id); len(left.keys.Rows) > 0 {
			t.Errorf("%q keeps %v", left.text, left.keys)
		}
	}
	if !d.phone.message(prompt).gone || !d.phone.message(other.id).has("Responder") {
		t.Error("the prompt stays, or the card of another lost its buttons")
	}
	d.reply(20, card.id, "hello")
	wants(t, d.phone.last(t).text, accountGone)
	d.press(card.id, answer)
	d.lanes.Wait()
	d.reply(21, other.id, "hello")
	if len(d.shops[0].done()) > 0 || !slices.Equal(d.shops[1].done(), []string{"send o: hello"}) {
		t.Errorf("did %v and %v", d.shops[0].done(), d.shops[1].done())
	}
	for _, old := range []string{settingsView(refOf("north")), "a:" + refOf("north"), "a:0", "a:1", "p:0", "set 0", "vac 0"} {
		d.press(id, old)
		d.lanes.Wait()
		if got := d.phone.toast(); got != oldButton && !strings.HasPrefix(old, "p:") {
			t.Errorf("%s says %q", old, got)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(d.cfg.DataDir, "chat.json")); err != nil || !bytes.Contains(raw, []byte("south")) {
		t.Errorf("the chat was lost: %v", err)
	}
	if m := d.tap(t, id, "Cuenta"); m.has("Quitar cuenta") || !m.has("Añadir cuenta") {
		t.Errorf("the last account offers %v", m.keys)
	}
	d.press(id, settingsView(refOf("south"), accountRemove, accountYes))
	d.lanes.Wait()
	if len(d.accounts.List()) != 1 {
		t.Error("the last account is gone")
	}
}

func TestCardsAreClosedAfterARestart(t *testing.T) {
	t.Parallel()
	d, _, _ := keyDesk(t)
	card := d.notice(t, 0, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	stuck := inbox.Reply{Message: 9, Account: "north", Chat: talkOf("c"), Text: "hello", State: inbox.Sending}
	if _, err := d.book.Take(stuck); err != nil {
		t.Fatal(err)
	}
	if done, err := d.accounts.Remove(t.Context(), d.at(0)); !done || err != nil {
		t.Fatal(done, err)
	}
	again := openDesk(t, d.cfg.DataDir, d.phone)
	again.settleUnfinished()
	again.closeRemoved(t.Context())
	again.lanes.Wait()
	if m := d.phone.message(card.id); len(m.keys.Rows) > 0 || d.phone.count() != 2 {
		t.Errorf("it keeps %v, and the chat is %+v", m.keys, d.phone.alive())
	}
	if open, err := again.book.Forget(again.accounts.Removed); len(open) > 0 || err != nil {
		t.Errorf("%v are still open: %v", open, err)
	}
}

func TestARemovalLetsAnAnswerFinish(t *testing.T) {
	t.Parallel()
	d, id, _ := keyDesk(t)
	d.shops[1].sending = make(chan struct{})
	card := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	d.write(5, card.id, "hello", time.Now())
	d.press(id, settingsView(refOf("south"), accountRemove, accountYes))
	eventually(t, func() string { return d.phone.message(id).text }, "Quitando <b>south</b>…")
	eventually(t, func() string {
		done, open := d.at(1).Use()
		if open {
			done()
		}
		return fmt.Sprint(open)
	}, "false")
	d.write(6, card.id, "too late", time.Now())
	eventually(t, func() string { return fmt.Sprint(d.phone.alive()) }, accountGone)
	close(d.shops[1].sending)
	d.lanes.Wait()
	if got := d.shops[1].done(); !slices.Equal(got, []string{"send c: hello"}) || len(d.accounts.List()) != 1 {
		t.Errorf("did %v, with %d accounts", got, len(d.accounts.List()))
	}
	wants(t, d.phone.message(id).text, "✅ <b>south</b> quitada")
}

// Everything at once, for the race detector.
func TestAccountsComeAndGoWhileWorking(t *testing.T) {
	t.Parallel()
	d, id, _ := keyDesk(t)
	card := d.notice(t, 1, inbox.Notice{Kind: inbox.Message, Chat: talkOf("c"), Messages: texts("hi")})
	d.cfg.InboxEvery, d.cfg.RetryEvery = 2*time.Millisecond, 2*time.Millisecond
	watching := newWatchers(d.cfg, d.botState)
	d.wake = watching.wake
	ctx, cancel := context.WithCancel(t.Context())
	d.start = func(a *account.Account) { watching.start(ctx, a) }
	for _, a := range d.accounts.List() {
		d.start(a)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for _, work := range []func(int){
		func(int) { _ = d.settingsHome(time.Now()); _ = seriesOf(d.accounts); _ = watching.gauges() },
		func(int) { _ = d.homePanel(ctx); d.wake() },
		func(int) { d.tellLost(ctx); d.tellPending(ctx); d.closeRemoved(ctx) },
		func(n int) { d.write(int64(100+n), card.id, "hello", time.Now()) },
	} {
		wg.Go(func() {
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				case <-time.After(time.Millisecond):
					work(n)
				}
			}
		})
	}
	for range 5 {
		sess := session.New("x.b.c.d.e")
		sess.UserID = "9"
		a, err := d.accounts.Add(sess)
		if err != nil {
			t.Fatal(err)
		}
		d.start(a)
		time.Sleep(5 * time.Millisecond)
		if p := d.removeAccount(ctx, a, "x"); !strings.Contains(p.text, "quitada") {
			t.Fatal(p.text)
		}
	}
	d.press(id, settingsView(refOf("south"), accountRemove, accountYes))
	time.Sleep(20 * time.Millisecond)
	close(stop)
	wg.Wait()
	cancel()
	d.lanes.Wait()
	if got := d.accounts.List(); len(got) != 1 || got[0].Name != "north" {
		t.Errorf("%d accounts left", len(got))
	}
}
