package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// These go in the buttons of Cuentas, after viewSettings. newAccount stands where an account does.
const (
	newAccount    = "new"
	accountNo     = "no"
	accountKey    = "key"
	accountRemove = "remove"
)

const (
	accountGone = "Esa cuenta ya no está"
	// oldButton is one of an account removed, or of a version that put its position in it.
	oldButton = "Ese botón ya no vale"

	laneAccounts = "accounts"
	// wipeTries is how often a message with a session is tried to be deleted.
	wipeTries = 3
)

var errAccountGone = errors.New("esa cuenta ya no está")

// trial is a new account already checked. It is only in memory, so a restart forgets it.
type trial struct {
	id   string
	sess *session.Session
}

// work runs something of an account in a lane, and its removal waits for it.
func (b *botState) work(lane string, a *account.Account, do func()) {
	done, ok := a.Extend()
	if !ok {
		return
	}
	b.lanes.Do(lane, func() {
		defer done()
		do()
	})
}

func (b *botState) lockDeals(a *account.Account) (unlock func()) {
	b.mu.Lock()
	deals := b.deals[a]
	if deals == nil {
		deals = &sync.Mutex{}
		b.deals[a] = deals
	}
	b.mu.Unlock()
	deals.Lock()
	return deals.Unlock
}

// use finds the account of a message, and keeps it from being removed until done.
func (b *botState) use(name string) (a *account.Account, done func(), ok bool) {
	if a, ok = b.accountNamed(name); ok {
		done, ok = a.Use()
	}
	return a, done, ok
}

func keyButton(a *account.Account, style string) telegram.Button {
	return styled(iconSession+"Nueva sesión", settingsView(refOf(a.Name), accountKey), style)
}

func addButton() telegram.Button { return nav(iconAdd+"Añadir", settingsView(newAccount)) }

func accountsRow() []telegram.Button { return []telegram.Button{backTo(viewSettings)} }

// showInMenu does not turn another message, like a warning, into the menu.
func (b *botState) showInMenu(ctx context.Context, press commands.Press, p panel) error {
	if press.Message.MessageID == b.panelID() {
		return b.show(ctx, press.Chat, press.Message.MessageID, p)
	}
	_, err := b.fresh(ctx, press.Chat, 0, p)
	return err
}

// whereFor is the screen a session is asked from.
func whereFor(who string) string {
	if who == newAccount {
		return viewSettings
	}
	return settingsView(who)
}

// askSession asks for the session of an account, or of a new one.
func (b *botState) askSession(ctx context.Context, press commands.Press, who, title string) error {
	p := panel{
		text: title + "\nHace falta un ordenador: Abre es.wallapop.com con esa cuenta y copia la cookie <code>" + session.DefaultCookieName + "</code>",
		keys: keyboard([]telegram.Button{backTo(whereFor(who))}),
	}
	if err := b.showInMenu(ctx, press, p); err != nil {
		return err
	}
	return b.openPrompt(ctx, "Pega aquí la cookie, la borro al leerla", inbox.Link{Session: who})
}

func (b *botState) onNewAccount(ctx context.Context, press commands.Press, args []string) (string, error) {
	show := func(p panel) error { return b.show(ctx, press.Chat, press.Message.MessageID, p) }
	if len(args) == 0 {
		return "", b.askSession(ctx, press, newAccount, titleOf(iconAdd, "Añadir cuenta"))
	}
	id := ""
	if len(args) == 2 {
		id = args[1]
	}
	waiting := b.takeTrial(id)
	switch {
	case waiting == nil:
		return "Ya no vale, pégala otra vez", show(b.settingsHome(ctx))
	case args[0] != pressYes:
		return "No la he añadido", show(b.settingsHome(ctx))
	}
	a, err := b.accounts.Add(waiting.sess)
	if err != nil {
		b.log.Error("could not add an account", "err", err)
		return "", show(sessionPanel(newAccount, sessionProblem(err)))
	}
	b.log.Info("account added", "account", a.Name)
	b.start(a)
	return "Añadida", show(b.settingsPanel(a, time.Now()))
}

func (b *botState) keepTrial(sess *session.Session) *trial {
	id := rand.Text()[:8]
	kept := &trial{id: id, sess: sess}
	b.mu.Lock()
	b.trial = kept
	b.mu.Unlock()
	time.AfterFunc(b.trialFor, func() { b.takeTrial(id) })
	return kept
}

// takeTrial forgets the trial with that id, so it can be used only once.
func (b *botState) takeTrial(id string) *trial {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.trial == nil || b.trial.id != id {
		return nil
	}
	taken := b.trial
	b.trial = nil
	return taken
}

// takeSession takes a session out of the chat before anything else. It is only used when it answers the
// prompt that asks for one.
func (b *botState) takeSession(ctx context.Context, message int64, text string, replyTo int64) {
	ctx = context.WithoutCancel(ctx)
	if err := b.book.StartWipe(message); err != nil {
		b.log.Error("could not save which message has a session", "err", err)
	}
	b.lanes.Do(laneWipe(message), func() {
		deleted := b.wipe(ctx, message)
		b.lanes.Do(laneAccounts, func() { b.onSession(ctx, text, replyTo, deleted) })
	})
}

func laneWipe(message int64) string { return fmt.Sprint("wipe ", message) }

// wipeAgain goes on with the messages that could be neither deleted nor warned about.
func (b *botState) wipeAgain(ctx context.Context) {
	for _, message := range b.book.Wiping() {
		b.lanes.Do(laneWipe(message), func() {
			if slices.Contains(b.book.Wiping(), message) {
				b.wipe(context.WithoutCancel(ctx), message)
			}
		})
	}
}

// wipe deletes a message with a session, or has the owner do it.
func (b *botState) wipe(ctx context.Context, message int64) (deleted bool) {
	ended := func() {
		if err := b.book.EndWipe(message); err != nil {
			b.log.Error("could not save that a session is out of the chat", "err", err)
		}
	}
	bot := b.bot.To(b.cfg.TelegramChat)
	var err error
	for try := range wipeTries {
		if try > 0 {
			time.Sleep(b.pause)
		}
		if err = bot.Delete(ctx, message); err == nil || errors.Is(err, telegram.ErrGone) {
			ended()
			return true
		}
	}
	b.log.Error("could not delete a message with a session", "err", err)
	if _, err := bot.Reply(ctx, message, "⚠️ <b>No puedo borrar este mensaje con la sesión, bórralo tú</b>", nil); err != nil {
		b.log.Error("could not say that a session is still in the chat", "err", err)
		return false
	}
	ended()
	return false
}

func (b *botState) onSession(ctx context.Context, text string, replyTo int64, deleted bool) {
	who, ok := b.closeSessionPrompt(ctx, replyTo)
	if !ok {
		what := "Sin enviar"
		if deleted {
			what = "Borrado y sin enviar"
		}
		b.hint(ctx, 0, what+": Una sesión solo se pega en Cuentas")
		return
	}
	show := func(p panel) {
		if err := b.show(ctx, b.cfg.TelegramChat, b.panelID(), p); err != nil {
			b.log.Error("could not show how a session went", "err", err)
		}
	}
	// The error of Parse may quote what was written.
	sess, err := session.Parse(text)
	if err != nil {
		show(sessionPanel(who, "Eso no es una sesión"))
		return
	}
	show(panel{text: isWaiting + "Comprobando…", keys: keyboard(accountsRow())})
	ctx, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	if who == newAccount {
		show(b.tryNew(ctx, sess))
		return
	}
	a, ok := b.accountAt(who)
	if !ok {
		show(panel{text: "⚠️ " + accountGone, keys: keyboard(accountsRow())})
		return
	}
	show(b.changeSession(ctx, a, sess))
}

// closeSessionPrompt answers whose session a message brings, only while the prompt it answers is open.
func (b *botState) closeSessionPrompt(ctx context.Context, prompt int64) (who string, ok bool) {
	b.cards.Lock()
	defer b.cards.Unlock()
	link, _ := b.book.Find(prompt)
	if link.Session == "" || b.book.OpenPrompt() != prompt {
		return "", false
	}
	b.closePrompt(ctx)
	return link.Session, true
}

// errNoUser is a session that does not say whose it is, so it cannot be told from the others.
var errNoUser = errors.New("the session names no user")

func (b *botState) try(ctx context.Context, sess *session.Session) (*session.Session, error) {
	fresh, err := b.accounts.Try(ctx, sess, b.renew)
	if err == nil && fresh.UserID == "" {
		err = errNoUser
	}
	if err != nil {
		b.log.Warn("a session was not taken", "err", err)
	}
	return fresh, err
}

func (b *botState) tryNew(ctx context.Context, sess *session.Session) panel {
	fresh, err := b.try(ctx, sess)
	if err == nil {
		err = b.accounts.Free(nil, fresh)
	}
	if err != nil {
		return sessionPanel(newAccount, sessionProblem(err))
	}
	id := b.keepTrial(fresh).id
	return question("¿Añadir "+bold(cmp.Or(fresh.Nickname, "una cuenta sin nombre"))+"?",
		settingsView(newAccount, accountNo, id), styled("Sí, añadir", settingsView(newAccount, pressYes, id), blue))
}

func (b *botState) changeSession(ctx context.Context, a *account.Account, sess *session.Session) panel {
	done, ok := a.Use()
	if !ok {
		return panel{text: "⚠️ " + accountGone, keys: keyboard(accountsRow())}
	}
	defer done()
	fresh, err := b.try(ctx, sess)
	if err == nil {
		err = b.accounts.Replace(a, fresh, false)
	}
	if err != nil {
		return sessionPanel(refOf(a.Name), sessionProblem(err))
	}
	b.sessionBack(ctx, a)
	if last, ok := reactivate.LoadResult(a.Dir); ok && last.NeedsHuman {
		b.passSoon(a)
	}
	b.wake()
	return panel{text: isDone + "Sesión" + b.ofAccount(a) + " cambiada", keys: keyboard([]telegram.Button{backTo(settingsView(refOf(a.Name)))})}
}

func sessionPanel(who, problem string) panel {
	again := settingsView(newAccount)
	if who != newAccount {
		again = settingsView(who, accountKey)
	}
	return panel{text: "⚠️ " + problem, keys: keyboard([]telegram.Button{backTo(whereFor(who)), styled(iconRetry+"Reintentar", again, blue)})}
}

// sessionProblem never has the text of the error, which is about a session.
func sessionProblem(err error) string {
	switch {
	case errors.Is(err, account.ErrTaken):
		return "Ya tienes esa cuenta"
	case errors.Is(err, account.ErrOtherUser):
		return "Es de otro usuario de Wallapop, no he cambiado nada"
	case errors.Is(err, errNoUser):
		return "No sé de quién es esa sesión"
	case errors.Is(err, wallapop.ErrUnauthorized):
		return "Wallapop no acepta esa sesión"
	}
	return "No la he podido comprobar o guardar"
}

func (b *botState) confirmRemoval(a *account.Account) panel {
	text := "¿Quitar " + bold(b.label(a)) + " del bot?\n" +
		"En Wallapop no se borra nada. Dejo de avisar y de renovar, y para volver hará falta la cookie."
	waiting := 0
	for _, link := range b.book.Cards() {
		if link.Account == a.Name && link.Deal.State == inbox.DealOpen && link.Deal.Offer.Answerable() {
			waiting++
		}
	}
	if waiting > 0 {
		text += "\n⚠️ Tiene " + count(waiting, "oferta esperando", "ofertas esperando")
	}
	b.mu.Lock()
	deleting := b.deleting[a].now
	b.mu.Unlock()
	if deleting {
		text += "\n⚠️ Se están borrando anuncios"
	}
	return question(text, settingsView(refOf(a.Name)), styled("Sí, quitar", settingsView(refOf(a.Name), accountRemove, pressYes), red))
}

// startRemoval hands it over: what the account has under way may take a while to end.
func (b *botState) startRemoval(ctx context.Context, press commands.Press, a *account.Account) error {
	message := press.Message.MessageID
	name := b.label(a)
	if err := b.show(ctx, press.Chat, message, panel{text: isWaiting + "Quitando " + bold(name) + "…", keys: keyboard(menuRow())}); err != nil {
		return err
	}
	b.lanes.Do("remove "+a.Name, func() {
		p := b.removeAccount(ctx, a, name)
		if err := b.show(context.WithoutCancel(ctx), press.Chat, message, p); err != nil {
			b.log.Error("could not show how a removal went", "err", err)
		}
	})
	return nil
}

func (b *botState) removeAccount(ctx context.Context, a *account.Account, name string) panel {
	done, err := b.accounts.Remove(ctx, a)
	text := isDone + bold(name) + " quitada"
	switch {
	case errors.Is(err, account.ErrLast):
		text = "⚠️ Es la única cuenta, no la puedo quitar"
	case errors.Is(err, account.ErrNotThere):
		text = "⚠️ " + accountGone
	case !done:
		b.log.Error("could not remove an account", "account", a.Name, "err", err)
		b.start(a)
		text = "⚠️ No la he podido quitar, prueba otra vez"
	case err != nil:
		b.log.Error("could not clear the files of a removed account", "account", a.Name, "err", err)
		text += "\n⚠️ Sus archivos siguen en el servidor, los quito al reiniciar"
	}
	if done {
		b.log.Info("account removed", "account", a.Name)
		b.mu.Lock()
		delete(b.items, a)
		delete(b.selections, a)
		delete(b.deleting, a)
		delete(b.deals, a)
		b.mu.Unlock()
		b.closeRemoved(ctx)
		if err := push(ctx, b.cfg, b.accounts); err != nil {
			b.log.Error("could not push metrics", "err", err)
		}
	}
	return panel{text: text, keys: keyboard(accountsRow())}
}

// closeRemoved takes the buttons from the messages of removed accounts. What Telegram does not take is
// left for the next time.
func (b *botState) closeRemoved(ctx context.Context) {
	ctx = context.WithoutCancel(ctx)
	var closed []int64
	for _, message := range b.forgetRemoved(ctx) {
		err := b.bot.To(b.cfg.TelegramChat).EditKeys(ctx, message, nil)
		if err != nil && !errors.Is(err, telegram.ErrRefused) && !errors.Is(err, telegram.ErrGone) {
			b.log.Error("could not close a card of a removed account", "err", err)
			break
		}
		closed = append(closed, message)
	}
	if err := b.book.Close(closed); err != nil {
		b.log.Error("could not forget the cards of a removed account", "err", err)
	}
}

func (b *botState) forgetRemoved(ctx context.Context) (open []int64) {
	b.cards.Lock()
	defer b.cards.Unlock()
	if link, ok := b.book.Find(b.book.OpenPrompt()); ok && link.Chat.ID != "" && b.accounts.Removed(link.Account) {
		b.closePrompt(ctx)
	}
	open, err := b.book.Forget(b.accounts.Removed)
	if err != nil {
		b.log.Error("could not forget a removed account", "err", err)
	}
	return open
}
