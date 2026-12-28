package main

import (
	"context"
	"maps"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
)

// pressYes ends the buttons of the menu that answer a question.
const pressYes = "yes"

const (
	readItFirst = "Léelo antes"
	alreadyYes  = "Ya has dicho que sí"
)

// asked is a question on the screen, with the button that says yes to it.
type asked struct {
	yes string
	at  time.Time
}

// noteQuestion remembers since when a question is on the screen: a double tap may land on its yes.
func (b *botState) noteQuestion(message int64, p panel) {
	if p.yes == "" {
		return
	}
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	maps.DeleteFunc(b.asked, func(_ int64, q asked) bool { return now.Sub(q.at) > b.readFirst })
	b.asked[message] = asked{p.yes, now}
	delete(b.taken, message)
}

// takeYes is false for a yes already given, until the message asks again.
func (b *botState) takeYes(press commands.Press) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.taken[press.Message.MessageID] == press.Data {
		return false
	}
	b.taken[press.Message.MessageID] = press.Data
	return true
}

func (b *botState) tooSoon(press commands.Press) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	q, ok := b.asked[press.Message.MessageID]
	return ok && q.yes == press.Data && press.At.Sub(q.at) < b.readFirst
}

// edit notes a question also before drawing it, because the answer of Telegram may take longer than the tap.
func (b *botState) edit(ctx context.Context, chat string, message int64, p panel) error {
	b.noteQuestion(message, p)
	err := b.bot.To(chat).EditText(ctx, message, p.text, p.keys)
	if err == nil {
		b.noteQuestion(message, p)
	}
	return err
}

// post hangs a panel from another message, unless it is 0.
func (b *botState) post(ctx context.Context, chat string, hangFrom int64, p panel) (id int64, err error) {
	bot := b.bot.To(chat)
	if hangFrom != 0 {
		id, err = bot.Reply(ctx, hangFrom, p.text, p.keys)
	} else {
		id, err = bot.Send(ctx, p.text, p.keys)
	}
	if err == nil {
		b.noteQuestion(id, p)
	}
	return id, err
}
