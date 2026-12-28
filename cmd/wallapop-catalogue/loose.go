package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
)

// viewLoose is about a text written to nobody. The question hangs from that text, which is never
// deleted before it is in a card.
const (
	viewLoose  = "loose"
	looseTo    = "to"     // message tied to the conversation
	looseYes   = pressYes // message tied to the conversation
	looseBack  = "back"
	looseTalks = "talks"
	looseNone  = "none"

	looseShown = 3
)

const looseText = "No enviado. ¿Para quién es?"

func (b *botState) askLooseAgain(ctx context.Context) {
	waiting := b.unasked
	b.unasked = nil
	for _, req := range waiting {
		b.askLoose(ctx, req)
	}
}

func (b *botState) askLoose(ctx context.Context, req commands.Request) {
	p := panel{text: onlyText}
	slugs := b.listingsIn(req)
	switch {
	case len(slugs) > 1:
		p = panel{text: "Solo un enlace cada vez"}
	case len(slugs) == 1:
		p = loadingPanel
	case req.Args != "":
		p = b.loosePanel()
	}
	id, err := b.post(context.WithoutCancel(ctx), b.cfg.TelegramChat, req.MessageID, p)
	if err != nil {
		b.log.Error("could not say that a text went to nobody", "err", err)
		if !errors.Is(err, telegram.ErrRefused) {
			b.unasked = append(b.unasked, req)
		}
		return
	}
	if len(slugs) == 1 {
		b.lanes.Do(laneListing, func() { b.showListing(ctx, id, slugs[0]) })
	}
}

func looseView(parts ...any) string { return viewOf(viewLoose, parts...) }

func (b *botState) loosePanel() panel {
	keys := &telegram.Keyboard{}
	for _, link := range b.book.Conversations(looseShown, func(name string) bool { a, ok := b.accountNamed(name); return ok && !hidden(a) }) {
		if a, ok := b.accountNamed(link.Account); ok {
			keys.Rows = append(keys.Rows, []telegram.Button{nav(b.talkLabel(a, link.Chat), looseView(looseTo, link.Message))})
		}
	}
	keys.Rows = append(keys.Rows, inPairs([]telegram.Button{
		nav(iconCancel+"Para nadie", looseView(looseNone)), nav(iconMessages+"Otra persona", looseView(looseTalks)),
	})...)
	return panel{text: looseText, keys: keys}
}

func (b *botState) onLoose(ctx context.Context, press commands.Press, args []string) (string, error) {
	hint := press.Message.MessageID
	bot := b.bot.To(press.Chat)
	show := func(p panel) error { return b.edit(ctx, press.Chat, hint, p) }
	what, to := "", int64(0)
	if len(args) > 0 {
		what = args[0]
	}
	if len(args) > 1 {
		to, _ = strconv.ParseInt(args[1], 10, 64)
	}
	switch what {
	case looseTalks:
		_ = bot.Delete(ctx, hint)
		return "", b.openTalks(ctx, press.Chat, 0)
	case looseNone:
		b.erase(context.WithoutCancel(ctx), hint)
		return "", nil
	case looseBack:
		return "", show(b.loosePanel())
	case looseTo, looseYes:
	default:
		return "", nil
	}

	theirs := press.Message.ReplyTo
	if theirs == nil || strings.TrimSpace(theirs.Text) == "" {
		return "Ya no encuentro tu mensaje, escríbelo otra vez", nil
	}
	if session.Looks(theirs.Text) {
		_ = bot.Delete(ctx, hint)
		b.takeSession(ctx, theirs.MessageID, theirs.Text, 0)
		return "", nil
	}
	link, ok := b.book.Find(to)
	if !ok {
		return "Esa conversación ya es antigua, búscala en Mensajes", nil
	}
	a, done, ok := b.use(link.Account)
	if !ok {
		return accountGone, nil
	}
	defer done()
	text := strings.TrimSpace(theirs.Text)
	preview := telegram.Cut(text, bodyLimit)
	seen := strings.Contains(oneSpace(press.Message.Text), oneSpace(preview))
	if what == looseTo || !seen {
		notice := ""
		if what == looseYes {
			notice = "Tu texto ha cambiado, míralo otra vez"
		}
		from := ""
		if label := b.label(a); label != "" {
			from = " desde " + bold(label)
		}
		return notice, show(question("¿Enviar a "+bold(personOf(link.Chat))+from+"?\n"+itemLine(link.Chat)+"\n\n"+telegram.Escape(preview),
			looseView(looseBack), styled("Sí, enviar", looseView(looseYes, to), blue)))
	}

	reply := inbox.Reply{Message: theirs.MessageID, Account: link.Account, Chat: link.Chat, Text: text, State: inbox.Queued, At: time.Now()}
	taken, err := b.book.Take(reply)
	if err != nil {
		return "", fmt.Errorf("no lo puedo guardar: %w", err)
	}
	if bot.Delete(ctx, hint) != nil {
		_ = bot.EditKeys(ctx, hint, nil)
	}
	if !taken {
		return "Ese mensaje ya lo tenía", nil
	}
	b.work(laneOf(reply), a, func() { b.send(ctx, a, reply) })
	return "Enviando…", nil
}

func oneSpace(s string) string { return strings.Join(strings.Fields(s), " ") }
