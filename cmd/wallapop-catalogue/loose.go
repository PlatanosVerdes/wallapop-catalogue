package main

import (
	"cmp"
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
)

// viewLoose is about a text written to nobody. The question hangs from that text, which is never
// deleted before it is in a card.
const (
	viewLoose  = "loose"
	looseTo    = "to"  // message tied to the conversation
	looseYes   = "yes" // message tied to the conversation
	looseBack  = "back"
	looseTalks = "talks"

	looseShown = 3
)

const (
	looseText  = "No he enviado nada a nadie. " + howToAnswer
	looseLost  = "No sé para quién es, así que no lo he enviado. " + howToAnswer
	loosePhoto = "Solo puedo enviar texto, así que eso no lo ha recibido nadie."
)

func (b *botState) askLoose(ctx context.Context, req commands.Request, why string) {
	p := panel{text: why, keys: keyboard(looseMenu())}
	if req.Args != "" {
		p = b.loosePanel(why)
	}
	if _, err := b.bot.To(b.cfg.TelegramChat).Reply(context.WithoutCancel(ctx), req.MessageID, p.text, p.keys); err != nil {
		b.log.Error("could not say that a text went to nobody", "err", err)
	}
}

func looseMenu() []telegram.Button {
	return []telegram.Button{nav("💬 Mensajes", viewLoose+" "+looseTalks)}
}

func (b *botState) loosePanel(why string) panel {
	keys := &telegram.Keyboard{}
	for _, link := range b.book.Conversations(looseShown) {
		label := "Enviar a " + personOf(link.Chat) + ", " + cmp.Or(link.Chat.Item, "anuncio borrado")
		keys.Rows = append(keys.Rows, []telegram.Button{nav(telegram.Cut(label, nameLimit), fmt.Sprint(viewLoose, " ", looseTo, " ", link.Message))})
	}
	keys.Rows = append(keys.Rows, looseMenu())
	return panel{text: why, keys: keys}
}

func (b *botState) onLoose(ctx context.Context, press commands.Press, args []string) (string, error) {
	hint := press.Message.MessageID
	bot := b.bot.To(press.Chat)
	show := func(p panel) error { return bot.EditText(ctx, hint, p.text, p.keys) }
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
		_, err := b.fresh(ctx, press.Chat, 0, b.talksHome())
		return "", err
	case looseBack:
		return "", show(b.loosePanel(looseText))
	case looseTo, looseYes:
	default:
		return "", nil
	}

	theirs := press.Message.ReplyTo
	if theirs == nil || strings.TrimSpace(theirs.Text) == "" {
		return "Ya no encuentro tu mensaje, escríbelo otra vez", nil
	}
	link, ok := b.book.Find(to)
	if !ok {
		return "Esa conversación ya es antigua, búscala en Mensajes", nil
	}
	n, ok := b.accountNamed(link.Account)
	if !ok {
		return "Esa cuenta ya no está", nil
	}
	text := strings.TrimSpace(theirs.Text)
	if what == looseTo {
		return "", show(panel{
			text: "¿Enviar esto a " + bold(personOf(link.Chat)) + "?\n" + b.about(n, link.Chat) + "\n\n" + telegram.Escape(telegram.Cut(text, bodyLimit)),
			keys: keyboard([]telegram.Button{nav("✅ Sí", fmt.Sprint(viewLoose, " ", looseYes, " ", to)), nav("✖️ No", viewLoose+" "+looseBack)}),
		})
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
	b.lanes.Do(laneOf(reply), func() { b.send(ctx, reply) })
	return "Enviando…", nil
}
