package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/config"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

var errPassRunning = errors.New("Ya estoy renovando")

// shop is what the bot does in Wallapop, for one account.
type shop interface {
	inbox.Reader
	SendMessage(ctx context.Context, conv wallapop.Conversation, text string) error
	Purchases(ctx context.Context, buyerID, itemID string) ([]wallapop.Purchase, error)
	Offer(ctx context.Context, id string) (wallapop.Offer, error)
	AcceptOffer(ctx context.Context, conv wallapop.Conversation, id string) error
	DeclineOffer(ctx context.Context, conv wallapop.Conversation, id string) error
	CounterOffer(ctx context.Context, conv wallapop.Conversation, id string, price wallapop.Price) error
	UserID(ctx context.Context) (string, error)
	Listing(ctx context.Context, slug string) (wallapop.Listing, error)
	Terms(ctx context.Context, itemID string) (wallapop.Terms, error)
	MakeOffer(ctx context.Context, conv wallapop.Conversation, id string, price wallapop.Price) error
	MyItems(ctx context.Context) ([]wallapop.Item, error)
	Reactivate(ctx context.Context, itemID string) error
	Reserve(ctx context.Context, itemID string, reserved bool) error
	DeleteItem(ctx context.Context, itemID string) error
	ActivateItem(ctx context.Context, itemID string) error
	Vacation(ctx context.Context) (wallapop.Vacation, error)
	SetVacation(ctx context.Context, until time.Time) error
	ItemActions(ctx context.Context, itemID string) (wallapop.Actions, error)
}

type botState struct {
	cfg      config.Config
	accounts *account.Set
	log      *slog.Logger
	bot      *telegram.Bot
	book     *inbox.Book
	lanes    *commands.Lanes
	// wake has the watchers try now: Telegram refuses the notices until the owner presses Start.
	wake func()
	// passSoon brings an account's pass forward.
	passSoon func(*account.Account)
	// open replaces the real client in the tests.
	open func(ctx context.Context, a *account.Account) (shop, error)
	// pause goes between deletions, and before trying Telegram again.
	pause time.Duration

	// unasked are the texts to nobody that Telegram did not let the bot ask about. Only the tidy lane
	// uses it.
	unasked []commands.Request
	// cards is held while a card is drawn, so two changes at once do not undo each other.
	cards sync.Mutex
	// start sets off what an account does by itself, until its removal.
	start func(*account.Account)
	// renew tries the session of an account that is not there yet.
	renew func(ctx context.Context, store *session.Store) error
	// trial is an account waiting for the owner to say yes, for as long as trialFor.
	trial    *trial
	trialFor time.Duration
	// deals has a lock for each account, held from reading an offer until its card shows it, or an answer
	// would be drawn over with what was read before it. They are taken before cards.
	deals map[*account.Account]*sync.Mutex

	// readFirst is how long a question has to be on the screen for its yes to count.
	readFirst time.Duration
	now       func() time.Time

	mu sync.Mutex
	// asked is the question each message shows.
	asked map[int64]asked
	// taken is the last yes each message gave to what a second one would write again.
	taken map[int64]string
	// awaited is the wait each message shows, until another screen is drawn there.
	awaited map[int64]uint64
	waits   uint64
	// items is what each account listed last, so moving around the panel does not ask again.
	items      map[*account.Account]listing
	selections map[*account.Account]*selection
	talkList   talkList
	// deleting is the last deletion confirmed in each account.
	deleting map[*account.Account]running
}

func newBotState(cfg config.Config, accounts *account.Set, listener *commands.Listener, book *inbox.Book) *botState {
	b := &botState{
		cfg:        cfg,
		accounts:   accounts,
		log:        listener.Log,
		bot:        listener.Bot,
		book:       book,
		lanes:      &listener.Lanes,
		wake:       func() {},
		passSoon:   func(*account.Account) {},
		pause:      2 * time.Second,
		items:      map[*account.Account]listing{},
		readFirst:  time.Second,
		now:        time.Now,
		asked:      map[int64]asked{},
		taken:      map[int64]string{},
		awaited:    map[int64]uint64{},
		selections: map[*account.Account]*selection{},
		deleting:   map[*account.Account]running{},
		deals:      map[*account.Account]*sync.Mutex{},
		start:      func(*account.Account) {},
		renew:      renewTrial(cfg, listener.Log),
		trialFor:   10 * time.Minute,
	}
	listener.Allowed = func(chat string) bool { return chat == cfg.TelegramChat }
	listener.Commands = b.commands()
	listener.OnText = b.onText
	listener.OnUnknown = func(ctx context.Context, req commands.Request) {
		b.hint(ctx, req.MessageID, "No conozco ese comando")
	}
	listener.OnButton = b.onButton
	return b
}

func (b *botState) commands() []commands.Command {
	open := func(view func(context.Context) panel) func(context.Context, commands.Request) (commands.Reply, error) {
		return func(ctx context.Context, req commands.Request) (commands.Reply, error) {
			_, err := b.fresh(ctx, req.ChatID(), req.MessageID, view(ctx))
			return commands.Reply{}, err
		}
	}
	return []commands.Command{
		{Name: "start", Hidden: true, Words: true, Run: func(ctx context.Context, req commands.Request) (commands.Reply, error) {
			b.wake()
			return open(b.homePanel)(ctx, req)
		}},
		{Name: "menu", Help: "Anuncios, mensajes y cuentas", Run: open(b.homePanel)},
		{Name: "mensajes", Help: "Las últimas conversaciones", Run: func(ctx context.Context, req commands.Request) (commands.Reply, error) {
			return commands.Reply{}, b.openTalks(ctx, req.ChatID(), req.MessageID)
		}},
		{Name: "estado", Help: "Cuentas y sesiones", Run: open(b.settingsHome)},
		{
			Name: "reactivar",
			Help: "Renovar lo caducado ahora",
			Run: func(ctx context.Context, req commands.Request) (commands.Reply, error) {
				return commands.Reply{}, b.startPass(ctx, req.ChatID(), byHand, func(p panel) (int64, error) {
					return b.fresh(ctx, req.ChatID(), req.MessageID, p)
				})
			},
		},
	}
}

const lanePass = "pass"

func (b *botState) startPass(ctx context.Context, chat string, kind passKind, draw func(panel) (int64, error)) error {
	if !passing.TryLock() {
		return errPassRunning
	}
	message, err := draw(panel{text: isWaiting + "Renovando, puede tardar media hora", keys: keyboard(menuRow())})
	if err != nil {
		passing.Unlock()
		return err
	}
	b.showLater(ctx, lanePass, chat, message, func() panel { return b.pass(ctx, kind) })
	return nil
}

// pass runs with the passing lock held and releases it. It can take half an hour, because of the
// pauses between listings.
func (b *botState) pass(ctx context.Context, kind passKind) panel {
	defer passing.Unlock()
	var lines []string
	for _, a := range b.accounts.List() {
		if kind == daily && (!renews(a) || hidden(a)) {
			continue
		}
		done, ok := a.Use()
		if !ok {
			continue
		}
		within, cancel := a.Within(ctx)
		res := onePass(within, b.cfg, b.accounts, a, b.log, kind)
		removing := within.Err() != nil && ctx.Err() == nil
		cancel()
		done()
		if removing {
			continue
		}
		// The name is read after the pass, which may have just learned it.
		lines = append(lines, named(b.label(a), outcome(res)))
	}
	b.mu.Lock()
	clear(b.items)
	b.mu.Unlock()
	return panel{text: cmp.Or(strings.Join(lines, "\n"), "Nada renovado: Tienes Renovar apagado"), keys: keyboard(menuRow())}
}

const (
	listLost     = "He perdido la lista de los que dejas caducar"
	settingsLost = "No puedo leer los ajustes de la cuenta"
)

func outcome(res reactivate.Result) string {
	switch {
	case res.NeedsHuman:
		return signInAgain
	case res.Error != "":
		return "⚠️ " + telegram.Escape(telegram.Capitals(res.Error))
	case res.Held && len(res.Reactivated) == 0:
		return "⚠️ nada renovado: " + listLost
	case res.SettingsLost && len(res.Reactivated) == 0:
		return "⚠️ nada renovado: " + settingsLost
	case res.Expired == 0 && res.LetGo == 0:
		return "nada caducado"
	case res.Expired == 0:
		return "nada renovado" + letGoLine(res)
	}
	line := fmt.Sprintf("%d de %s", len(res.Reactivated), count(res.Expired, "renovado", "renovados"))
	if len(res.Failures) > 0 {
		line += ", ⚠️ " + count(len(res.Failures), "fallido", "fallidos")
	}
	if res.Held {
		line += ", ⚠️ he parado: " + listLost
	}
	if res.SettingsLost {
		line += ", ⚠️ he parado: " + settingsLost
	}
	return line + letGoLine(res)
}

func letGoLine(res reactivate.Result) string {
	if res.LetGo == 0 {
		return ""
	}
	return ", " + count(res.LetGo, "caducado se queda así", "caducados se quedan así")
}

// sessionSoon is how many days before its end a session is worth a warning.
const sessionSoon = 3

func sessionLine(sess *session.Session, now time.Time) string {
	if sess == nil || sess.CookieValue == "" {
		return "⚠️ sin sesión"
	}
	if sess.Expires.IsZero() {
		return "sesión sin renovar todavía"
	}
	left := sess.Expires.Sub(now)
	days := int(left.Hours() / 24)
	switch {
	case left <= 0:
		return "⚠️ la sesión ha caducado"
	case days < 1:
		return "⚠️ la sesión caduca hoy"
	case days <= sessionSoon:
		return "⚠️ la sesión caduca en " + count(days, "día", "días")
	}
	return "sesión para " + count(days, "día", "días")
}
