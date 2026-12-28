package main

import (
	"context"
	"errors"
	"fmt"
	"html"
	"regexp"
	"slices"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// A card is the one message about something new in a conversation. It is drawn from what the book
// knows, so it changes in place as the owner answers.

const (
	pressAnswer = "answer"
	pressStop   = "stop"
	// pressAgain is followed by the reply to send, except in messages of older versions.
	pressAgain = "again"
	// pressAgainYes is the same once the owner has seen how old it is.
	pressAgainYes = "resend"
	// pressDrop is followed by the reply to dismiss.
	pressDrop = "drop"
	pressTalk = "talk"
	// pressCard brings the card back after a question.
	pressCard = "card"

	// outcomeRoom is kept for how each answer under way may end.
	outcomeRoom = 500
)

// placing is how hard to try to get a card on the screen.
type placing int

const (
	// softly only edits it, once.
	softly placing = iota
	// firmly sends it anew if it cannot be edited.
	firmly
	// loudly sends it anew at the bottom, because an edit does not ring.
	loudly
)

var errNoRoom = errors.New("the card has no room")

// contentOf is what a card says above the messages, empty when it cannot be known.
func (b *botState) contentOf(link inbox.Link) string {
	n, ok := b.accountNamed(link.Account)
	switch {
	case link.Live && ok:
		return "💬 " + bold(personOf(link.Chat)) + "\n" + b.about(n, link.Chat)
	case link.Live:
		return "💬 " + bold(personOf(link.Chat))
	case link.Text == "" && link.Offer != nil && ok:
		return b.offerText(n, link)
	}
	return link.Text
}

func answerBlock(r inbox.Reply) string {
	state := r.Outcome
	switch r.State {
	case inbox.Queued, inbox.Sending:
		state = "⏳ Enviando…"
	case inbox.Sent:
		state = "✅ Enviado"
	}
	return "\n\n↩️ <b>Tú</b>\n" + telegram.Escape(r.Text) + "\n" + state
}

// render answers also which answers the card shows, and whether it fits in a message.
func (b *botState) render(link inbox.Link, answers []inbox.Reply) (p panel, shown []inbox.Reply, fits bool) {
	content, earlier := b.contentOf(link), link.Earlier
	entries := entriesOf(link, answers)
	for {
		text, room := content, 0
		if earlier {
			text += "\n\n<i>Hay mensajes anteriores</i>"
		}
		text += exchange(personOf(link.Chat), entries)
		shown = nil
		for _, e := range entries {
			if e.reply == nil {
				continue
			}
			shown = append(shown, *e.reply)
			if !e.reply.State.Settled() {
				room += outcomeRoom
			}
		}
		fits = visibleSize(text)+room <= telegram.TextLimit
		oldest := slices.IndexFunc(entries, func(e entry) bool { return !e.must() && (!fits || !e.line.Due) })
		if (fits && len(entries) <= cardMessages) || oldest < 0 || oldest == len(entries)-1 {
			return panel{text: text, keys: b.cardKeys(link, shown)}, shown, fits
		}
		entries, earlier = slices.Delete(entries, oldest, oldest+1), true
	}
}

var tags = regexp.MustCompile(`<[^>]*>`)

func visibleSize(text string) int {
	return telegram.Size(html.UnescapeString(tags.ReplaceAllString(text, "")))
}

func (b *botState) cardKeys(link inbox.Link, answers []inbox.Reply) *telegram.Keyboard {
	keys := &telegram.Keyboard{}
	var first []telegram.Button
	if link.Offer != nil {
		first = append(first, telegram.Button{Text: "❌ Rechazar", Data: pressOfferReject, Style: "danger"})
	}
	if link.URL != "" {
		first = append(first, telegram.Button{Text: "🔗 Abrir en Wallapop", URL: link.URL})
	}
	if len(first) > 0 {
		keys.Rows = append(keys.Rows, first)
	}

	if r, ok := b.book.Reply(link.Reply); ok && !r.Past {
		answers = append(slices.Clone(answers), r)
	}
	unsent := slices.DeleteFunc(slices.Clone(answers), func(r inbox.Reply) bool { return r.State != inbox.Failed && r.State != inbox.Unsure })
	for _, r := range unsent {
		which := ""
		if len(unsent) > 1 {
			which = ": " + telegram.Cut(r.Text, nameLimit/4)
		}
		var row []telegram.Button
		if r.State == inbox.Failed {
			row = append(row, nav("🔁 Enviar ahora"+which, fmt.Sprint(pressAgain, " ", r.Message)))
		}
		keys.Rows = append(keys.Rows, append(row, nav("✖️ Descartar"+which, fmt.Sprint(pressDrop, " ", r.Message))))
	}

	talk := nav("✏️ Responder", pressAnswer)
	if asking, ok := b.book.Card(b.book.OpenPrompt()); ok && asking.Message == link.Message {
		talk = nav("✖️ Cancelar", pressStop)
	}
	keys.Rows = append(keys.Rows, []telegram.Button{talk, nav("📜 Ver conversación", pressTalk)})
	if open := openButtons(link.Chat.ItemSlug); open != nil {
		keys.Rows = append(keys.Rows, open)
	}
	return keys
}

// putCard draws a card and answers its message, which is another one if it had to be sent anew.
// The lock on the cards must be held.
func (b *botState) putCard(ctx context.Context, link inbox.Link, answers []inbox.Reply, how placing, hangFrom int64) (int64, error) {
	ctx = context.WithoutCancel(ctx)
	p, shown, fits := b.render(link, answers)
	if !fits && len(shown) > 0 {
		return 0, errNoRoom
	}
	bot := b.bot.To(b.cfg.TelegramChat)
	id, old := link.Message, link.Message
	var err error
	switch {
	case old == 0 || how == loudly:
		id, err = b.place(ctx, 0, hangFrom, p)
	case how == softly:
		err = bot.EditText(ctx, old, p.text, p.keys)
	default:
		id, err = b.place(ctx, old, hangFrom, p)
	}
	if err != nil {
		return 0, err
	}
	b.settleCard(ctx, id, link)
	for _, r := range shown {
		if r.Cleared {
			continue
		}
		// Only now does the card have the owner's words.
		_ = bot.Delete(ctx, r.Message)
		if err := b.book.Mark(r.Message, func(r *inbox.Reply) { r.Cleared = true }); err != nil {
			b.log.Error("could not save that a message was deleted", "err", err)
		}
	}
	return id, nil
}

// settleCard notes the message a card is in now and removes the one it was in.
func (b *botState) settleCard(ctx context.Context, id int64, link inbox.Link) {
	old := link.Message
	link.Message = id
	if err := b.book.Replace(old, link); err != nil {
		b.log.Error("could not save what a message is about", "err", err)
	}
	if old == 0 || old == id {
		return
	}
	bot := b.bot.To(b.cfg.TelegramChat)
	if bot.Delete(ctx, old) != nil {
		_ = bot.EditKeys(ctx, old, nil)
		return
	}
	if err := b.book.Gone(old); err != nil {
		b.log.Error("could not forget a deleted card", "err", err)
	}
}

// drawOffer draws the card of an offer as it is now: it may have moved, been answered or been settled
// since it was read. It only logs a failure, because what the card would say has already happened.
func (b *botState) drawOffer(ctx context.Context, message int64, offer string, draw func(inbox.Link) error) {
	b.cards.Lock()
	defer b.cards.Unlock()
	link, ok := b.book.Card(message)
	if !ok || link.Offer == nil || link.Offer.ID != offer {
		return
	}
	if err := draw(link); err != nil {
		b.log.Error("could not show how an offer went", "err", err)
	}
}

func (b *botState) redrawOffer(ctx context.Context, message int64, offer string, how placing, change func(inbox.Link) inbox.Link) {
	b.drawOffer(ctx, message, offer, func(link inbox.Link) error {
		link = change(link)
		b.tie(link.Message, link)
		_, err := b.putCard(ctx, link, b.book.Answers(link.Message), how, 0)
		return err
	})
}

// coverOffer shows something else in the card for a moment.
func (b *botState) coverOffer(ctx context.Context, message int64, offer string, with func(inbox.Link) panel) {
	b.drawOffer(ctx, message, offer, func(link inbox.Link) error {
		id, err := b.place(ctx, link.Message, 0, with(link))
		if err == nil {
			b.settleCard(ctx, id, link)
		}
		return err
	})
}

// ask opens a prompt, the only one at a time. Card is 0 when it comes from the menu.
func (b *botState) ask(ctx context.Context, n int, chat wallapop.Conversation, card int64) error {
	return b.openPrompt(ctx, "✏️ Escribe tu respuesta para "+bold(personOf(chat))+"\n"+b.about(n, chat),
		inbox.Link{Account: b.accounts[n].Name, Chat: chat, Card: card})
}

func (b *botState) openPrompt(ctx context.Context, text string, link inbox.Link) error {
	b.cards.Lock()
	defer b.cards.Unlock()
	id, err := b.bot.To(b.cfg.TelegramChat).Ask(ctx, text)
	if err != nil {
		return err
	}
	b.closePrompt(ctx)
	b.tie(id, link)
	b.setPrompt(id)
	b.redrawKeys(ctx, id)
	return nil
}

func (b *botState) setPrompt(id int64) {
	if err := b.book.SetPrompt(id); err != nil {
		b.log.Error("could not save the prompt", "err", err)
	}
}

func (b *botState) closePrompt(ctx context.Context) {
	id := b.book.OpenPrompt()
	if id == 0 {
		return
	}
	b.setPrompt(0)
	ctx = context.WithoutCancel(ctx)
	_ = b.bot.To(b.cfg.TelegramChat).Delete(ctx, id)
	b.redrawKeys(ctx, id)
}

// redrawKeys has the message a prompt came from offer to answer or to cancel.
func (b *botState) redrawKeys(ctx context.Context, prompt int64) {
	link, ok := b.book.Find(prompt)
	if !ok {
		return
	}
	bot := b.bot.To(b.cfg.TelegramChat)
	open := b.book.OpenPrompt() == prompt
	if link.Vacation != "" {
		_ = bot.EditKeys(ctx, b.panelID(), vacationKeys(link.Vacation, false, open, time.Now()))
		return
	}
	if link.Card == 0 {
		if n, ok := b.accountNamed(link.Account); ok {
			_ = bot.EditKeys(ctx, b.panelID(), talkPanelKeys(n, link.Chat, open))
		}
		return
	}
	if card, ok := b.book.Card(link.Card); ok {
		p, _, _ := b.render(card, b.book.Answers(card.Message))
		_ = bot.EditKeys(ctx, card.Message, p.keys)
	}
}

// leaveMenuPrompt closes a prompt opened from the menu once the owner moves on in it.
func (b *botState) leaveMenuPrompt(ctx context.Context) {
	b.cards.Lock()
	defer b.cards.Unlock()
	if link, ok := b.book.Find(b.book.OpenPrompt()); ok && link.Card == 0 {
		b.closePrompt(ctx)
	}
}

// closeAnswered closes the prompt a reply was written to, or the one of the card it answers.
func (b *botState) closeAnswered(ctx context.Context, r inbox.Reply) {
	b.cards.Lock()
	defer b.cards.Unlock()
	open := b.book.OpenPrompt()
	if open == 0 {
		return
	}
	to, _ := b.book.Find(r.To)
	asking, _ := b.book.Card(open)
	card, ok := b.book.Card(r.Card)
	if open == r.To || (to.Card == 0 && ok && asking.Message == card.Message) {
		b.closePrompt(ctx)
	}
}

// tellReply shows a reply in its card as it stands. Softly is for one under way, and the rest tell how
// it ended until Telegram takes it.
func (b *botState) tellReply(ctx context.Context, message int64, how placing) {
	b.cards.Lock()
	defer b.cards.Unlock()
	r, ok := b.book.Reply(message)
	settled := r.State.Settled()
	if !ok || r.Past || settled == (how == softly) || (settled && r.Told) {
		return
	}
	// Those without a card were told by an older version.
	apart := r.Apart || (r.Card == 0 && (r.Status != 0 || r.Text == ""))
	var id int64
	var err error
	if !apart {
		id, err = b.tellInCard(ctx, r, how)
		if errors.Is(err, errNoRoom) || errors.Is(err, telegram.ErrRefused) {
			apart = true
			if err := b.book.Mark(message, func(r *inbox.Reply) { r.Apart = true }); err != nil {
				b.log.Error("could not save where a reply is told", "err", err)
			}
		}
	}
	if apart {
		if !settled {
			return
		}
		id, err = b.tellApart(ctx, r)
	}
	if err != nil {
		b.log.Error("could not tell how a reply goes", "err", err)
		return
	}
	if !settled {
		return
	}
	if err := b.book.Told(message, id); err != nil {
		b.log.Error("could not save that a reply was told", "err", err)
	}
}

// tellInCard gives the reply a card of its own when it was not written to one.
func (b *botState) tellInCard(ctx context.Context, r inbox.Reply, how placing) (int64, error) {
	if card, ok := b.book.Card(r.Card); ok {
		if card.Message != r.Card {
			b.showIn(r.Message, card.Message)
		}
		return b.putCard(ctx, card, b.book.Answers(card.Message), how, 0)
	}
	cards := b.book.Talks(r.Account, r.Chat.ID)
	if len(cards) == 0 {
		id, err := b.putCard(ctx, inbox.Link{Account: r.Account, Chat: r.Chat, Live: true}, []inbox.Reply{r}, loudly, 0)
		if err == nil {
			b.showIn(r.Message, id)
		}
		return id, err
	}
	card := cards[len(cards)-1]
	b.showIn(r.Message, card.Message)
	return b.putCard(ctx, card, b.book.Answers(card.Message), loudly, 0)
}

func (b *botState) showIn(reply, card int64) {
	if err := b.book.Mark(reply, func(r *inbox.Reply) { r.Card = card }); err != nil {
		b.log.Error("could not save where a reply is told", "err", err)
	}
}

// tellApart hangs how a reply ended from what the owner wrote.
func (b *botState) tellApart(ctx context.Context, r inbox.Reply) (int64, error) {
	link := inbox.Link{Message: r.Status, Account: r.Account, Chat: r.Chat, Text: r.Outcome}
	if r.State != inbox.Sent {
		link.Reply = r.Message
	}
	if r.Cleared {
		link.Text += "\n\n" + telegram.Escape(telegram.Cut(r.Text, bodyLimit))
	}
	return b.putCard(ctx, link, b.book.Answers(r.Status), firmly, r.Message)
}

// place rewrites a message, or sends it anew when it cannot, hanging from another one if given. It
// works even when the service is stopping.
func (b *botState) place(ctx context.Context, message, hangFrom int64, p panel) (int64, error) {
	ctx = context.WithoutCancel(ctx)
	bot := b.bot.To(b.cfg.TelegramChat)
	if message != 0 {
		err := bot.EditText(ctx, message, p.text, p.keys)
		if err != nil && !errors.Is(err, telegram.ErrGone) && !errors.Is(err, telegram.ErrRefused) {
			time.Sleep(b.pause)
			err = bot.EditText(ctx, message, p.text, p.keys)
		}
		if err == nil {
			return message, nil
		}
		b.log.Error("could not rewrite a message, sending it anew", "err", err)
	}
	if hangFrom != 0 {
		return bot.Reply(ctx, hangFrom, p.text, p.keys)
	}
	return bot.Send(ctx, p.text, p.keys)
}

// tie only logs a failure: the message is already in the chat, and answering it will say so.
func (b *botState) tie(message int64, link inbox.Link) {
	link.Message = message
	if err := b.book.Tie(link); err != nil {
		b.log.Error("could not save what a message is about", "err", err)
	}
}

// litterFor is how long an unknown command stays when nothing else happens.
const litterFor = time.Minute

const laneTidy = "tidy"

// hint answers a command that does not exist. Both messages go away with the next action.
func (b *botState) hint(ctx context.Context, theirs int64, text string) {
	id, err := b.bot.To(b.cfg.TelegramChat).Send(context.WithoutCancel(ctx), text, nil)
	if err != nil {
		b.log.Error("could not send a hint", "err", err)
		return
	}
	if err := b.book.Throw(theirs, id); err != nil {
		b.log.Error("could not save what to delete later", "err", err)
	}
}

// sweep deletes the hints from before then.
func (b *botState) sweep(ctx context.Context, before time.Time) {
	litter, err := b.book.TakeLitter(before)
	if err != nil {
		b.log.Error("could not save what was deleted", "err", err)
	}
	for _, id := range litter {
		_ = b.bot.To(b.cfg.TelegramChat).Delete(ctx, id)
	}
}

// redraw shows the card a message belongs to as it is now.
func (b *botState) redraw(ctx context.Context, message int64) {
	b.cards.Lock()
	defer b.cards.Unlock()
	card, ok := b.book.Card(message)
	if !ok {
		return
	}
	if _, err := b.putCard(ctx, card, b.book.Answers(card.Message), firmly, 0); err != nil {
		b.log.Error("could not redraw a card", "err", err)
	}
}

// askAgain asks before sending an answer written for a talk that may have moved on.
func (b *botState) askAgain(ctx context.Context, message int64, r inbox.Reply) error {
	b.cards.Lock()
	defer b.cards.Unlock()
	card, ok := b.book.Card(message)
	if !ok {
		return nil
	}
	// The card of an older version could not be brought back.
	if b.contentOf(card) == "" {
		card.Text = r.Outcome
	}
	old := "Es antiguo."
	if !r.At.IsZero() {
		old = "Es de hace " + agoText(time.Since(r.At)) + "."
	}
	id, err := b.place(ctx, card.Message, 0, panel{
		text: old + " ¿Enviarlo igual a " + bold(personOf(r.Chat)) + "?\n\n" + telegram.Escape(telegram.Cut(r.Text, bodyLimit)),
		keys: keyboard([]telegram.Button{nav("🔁 Sí, enviar", fmt.Sprint(pressAgainYes, " ", r.Message)), nav("‹ Volver", pressCard)}),
	})
	if err == nil {
		b.settleCard(ctx, id, card)
	}
	return err
}

func agoText(d time.Duration) string {
	switch {
	case d >= 24*time.Hour:
		return count(int(d/(24*time.Hour)), "día", "días")
	case d >= time.Hour:
		return count(int(d/time.Hour), "hora", "horas")
	}
	return count(int(d/time.Minute), "minuto", "minutos")
}
