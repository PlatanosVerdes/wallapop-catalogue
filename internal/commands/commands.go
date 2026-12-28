// Package commands reads the bot's updates and answers them.
package commands

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
)

type Command struct {
	// Name has no slash: "busquedas".
	Name string
	Help string
	// Hidden commands are left out of the bot's menu.
	Hidden bool
	// Words means that it takes text after its name. Without it, that is somebody's message.
	Words bool
	Run   func(ctx context.Context, req Request) (Reply, error)
}

type Request struct {
	Chat telegram.Chat
	// MessageID is the person's message, which a panel deletes to keep the chat tidy.
	MessageID int64
	Args      string
	// Caption is what a photo or a file says.
	Caption string
	// ReplyTo is the message this one answers, 0 for none.
	ReplyTo int64
	// Sent is when the person wrote it, which may be long before it is read.
	Sent time.Time
}

func (r Request) ChatID() string { return strconv.FormatInt(r.Chat.ID, 10) }

// Reply.Text is HTML: whoever builds it escapes what came from a stranger.
type Reply struct {
	Text string
	Keys *telegram.Keyboard
}

func Say(text string) Reply { return Reply{Text: text} }

// Press carries the message whose button was pressed, so the panel can be edited in place.
type Press struct {
	Chat    string
	Data    string
	Message *telegram.Message
	// At is when it was read, however long it waited for its turn.
	At time.Time
}

type Listener struct {
	Bot *telegram.Bot
	// Allowed is the gate: a public bot hears from anybody.
	Allowed  func(chat string) bool
	Commands []Command
	// OnText takes whatever is not a command, however old. It must hand slow work over and
	// return: Telegram forgets a message once it does.
	OnText func(ctx context.Context, req Request) (Reply, error)
	// OnUnknown answers a command that does not exist.
	OnUnknown func(ctx context.Context, req Request)
	// OnButton's notice is the banner on the phone; returned keys redraw the pressed ones.
	OnButton func(ctx context.Context, press Press) (notice string, keys *telegram.Keyboard, err error)
	Log      *slog.Logger
	Backoff  time.Duration
	// StaleAfter drops older commands: after a restart the queue may hold hours-old ones.
	StaleAfter time.Duration
	// Now is time.Now unless a test sets it.
	Now func() time.Time
	// Lanes runs what Handle takes, and can be shared for other work.
	Lanes Lanes

	once sync.Once

	mu           sync.Mutex
	failingSince time.Time
}

// FailingSince is when Telegram stopped being readable, zero while it is.
func (l *Listener) FailingSince() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failingSince
}

func (l *Listener) noteRead(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case err == nil:
		l.failingSince = time.Time{}
	case l.failingSince.IsZero():
		l.failingSince = time.Now()
	}
}

// Telegram hands over this many updates at most in one read.
const fullBatch = 100

// Serve reads the bot until the context ends. It is the only getUpdates caller in the service.
func (l *Listener) Serve(ctx context.Context) {
	if l.Bot == nil || !l.Bot.Enabled() {
		return
	}
	l.once.Do(l.defaults)
	defer l.Lanes.Wait()

	if err := l.Bot.SetCommands(ctx, l.menu()); err != nil {
		l.Log.Warn("could not publish the command menu", "err", err)
	}

	// 0 also reads what arrived while the container was being replaced.
	offset, backlog := int64(0), true
	for {
		updates, err := l.Bot.Updates(ctx, offset)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			l.noteRead(err)
			l.Log.Error("could not read the updates", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(l.Backoff):
			}
			continue
		}
		l.noteRead(nil)

		for _, update := range updates {
			offset = update.UpdateID + 1
			// A press has no timestamp, so presses queued before a restart are skipped.
			if backlog && update.CallbackQuery != nil {
				continue
			}
			l.Handle(ctx, update)
		}
		backlog = backlog && len(updates) >= fullBatch
	}
}

// Handle queues the answer and returns, so a slow one holds up neither the reading nor the others.
func (l *Listener) Handle(ctx context.Context, update telegram.Update) {
	l.once.Do(l.defaults)
	switch {
	case update.CallbackQuery != nil:
		lane := "press"
		if msg := update.CallbackQuery.Message; msg != nil {
			lane += strconv.FormatInt(msg.MessageID, 10)
		}
		at := l.Now()
		l.Lanes.Do(lane, func() { l.press(ctx, *update.CallbackQuery, at) })
	case update.Message != nil:
		if answer := l.handle(ctx, *update.Message); answer != nil {
			l.Lanes.Do("message", answer)
		}
	}
}

func (l *Listener) defaults() {
	if l.Backoff == 0 {
		l.Backoff = 10 * time.Second
	}
	if l.StaleAfter == 0 {
		l.StaleAfter = 2 * time.Minute
	}
	if l.Now == nil {
		l.Now = time.Now
	}
}

func (l *Listener) menu() []telegram.Command {
	menu := make([]telegram.Command, 0, len(l.Commands))
	for _, cmd := range l.Commands {
		if cmd.Hidden {
			continue
		}
		menu = append(menu, telegram.Command{Name: cmd.Name, Description: cmd.Help})
	}
	return menu
}

// plainName leaves out a text that only begins with a slash.
var plainName = regexp.MustCompile(`^[a-z0-9_]+$`)

func (l *Listener) allowed(chat string) bool { return l.Allowed != nil && l.Allowed(chat) }

// handle hands text over at once and answers what is left to do, nil for nothing.
func (l *Listener) handle(ctx context.Context, msg telegram.Message) func() {
	chat := strconv.FormatInt(msg.Chat.ID, 10)
	name, args := parse(msg.Text)
	req := Request{Chat: msg.Chat, MessageID: msg.MessageID, Args: args, Caption: msg.Caption, Sent: time.Now()}
	if msg.Date > 0 {
		req.Sent = time.Unix(msg.Date, 0)
	}
	if msg.ReplyTo != nil {
		req.ReplyTo = msg.ReplyTo.MessageID
	}

	if known := l.command(name); (known == nil && msg.ReplyTo != nil) || (args != "" && (known == nil || !known.Words)) || !plainName.MatchString(name) {
		req.Args = strings.TrimSpace(msg.Text)
		if l.OnText == nil || !l.allowed(chat) {
			return nil
		}
		reply, err := l.OnText(ctx, req)
		return func() { l.answer(ctx, chat, "text", reply, err) }
	}

	// A slow bot is usually a command sent while the container was being replaced.
	lag := time.Since(req.Sent).Round(time.Second)
	if lag > l.StaleAfter {
		l.Log.Info("stale command dropped", "name", name, "lag", lag)
		return nil
	}

	if cmd := l.command(name); cmd != nil {
		if !l.allowed(chat) {
			l.Log.Warn("a command from a chat not let in was ignored", "chat", chat, "name", name)
			return nil
		}
		l.Log.Info("command", "name", name, "chat", chat, "lag", lag)
		return func() {
			reply, err := cmd.Run(ctx, req)
			l.answer(ctx, chat, name, reply, err)
		}
	}
	if !l.allowed(chat) {
		return nil
	}
	l.Log.Info("unknown command", "name", name)
	if l.OnUnknown != nil {
		return func() { l.OnUnknown(ctx, req) }
	}
	return func() { l.answer(ctx, chat, name, Say("No conozco ese comando"), nil) }
}

func (l *Listener) command(name string) *Command {
	for i := range l.Commands {
		if l.Commands[i].Name == name {
			return &l.Commands[i]
		}
	}
	return nil
}

func (l *Listener) answer(ctx context.Context, chat, what string, reply Reply, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	// What was done is told even when the service is stopping.
	ctx = context.WithoutCancel(ctx)
	if err != nil {
		reply = Reply{Text: "⚠️ " + telegram.Escape(telegram.Capitals(err.Error()))}
	}
	if reply.Text == "" {
		return
	}
	if err := l.Bot.To(chat).Text(ctx, reply.Text, reply.Keys); err != nil {
		l.Log.Error("could not answer", "what", what, "chat", chat, "err", err)
	}
}

func (l *Listener) press(ctx context.Context, query telegram.CallbackQuery, at time.Time) {
	if query.Message == nil || !l.allowed(strconv.FormatInt(query.Message.Chat.ID, 10)) {
		l.Log.Warn("a button press from a chat not let in was ignored")
		_ = l.Bot.Answer(ctx, query.ID, "")
		return
	}
	if l.OnButton == nil {
		_ = l.Bot.Answer(ctx, query.ID, "")
		return
	}

	chat := strconv.FormatInt(query.Message.Chat.ID, 10)
	l.Log.Info("button", "data", query.Data, "chat", chat)
	notice, keys, err := l.OnButton(ctx, Press{Chat: chat, Data: query.Data, Message: query.Message, At: at})
	ctx = context.WithoutCancel(ctx)
	if err != nil {
		notice = telegram.Capitals("No ha podido ser: " + err.Error())
	}
	if err := l.Bot.Answer(ctx, query.ID, notice); err != nil {
		l.Log.Error("could not close the button press", "err", err)
	}
	if err == nil && keys != nil {
		if err := l.Bot.To(chat).EditKeys(ctx, query.Message.MessageID, keys); err != nil {
			l.Log.Error("could not redraw the buttons", "err", err)
		}
	}
}

// parse drops the slash and the @bot suffix group chats add; plain text comes back as args.
func parse(text string) (name, args string) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "/") {
		return "", text
	}
	first, rest, _ := strings.Cut(text, " ")
	name = first[1:]
	if at := strings.IndexByte(name, '@'); at >= 0 {
		name = name[:at]
	}
	return strings.ToLower(name), strings.TrimSpace(rest)
}
