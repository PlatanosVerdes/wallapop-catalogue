package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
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
	a, ok := b.accountNamed(link.Account)
	switch {
	case link.Live && ok:
		return b.talkTitle(a, link.Chat)
	case link.Live:
		return iconMessages + bold(personOf(link.Chat))
	case link.Deal.Read() && ok:
		return b.dealText(a, link)
	case link.Buy && ok:
		return listingTitle(link.Chat) + b.fromLine(a, link.Chat)
	case link.Text == "" && cmp.Or(link.Deal.Said, link.Notice) != "" && ok:
		return b.unreadOfferText(a, link)
	}
	return oldSale.ReplaceAllString(link.Text, titleOf(isSold, "Vendido")+"\n${2}\n<b>${1}</b>")
}

// answerBlock numbers an answer when several wait for the owner, as its buttons do.
func answerBlock(r inbox.Reply, number int) string {
	text := "\n\n<b>Tú</b>\n" + telegram.Escape(r.Text)
	switch r.State {
	case inbox.Queued, inbox.Sending:
		return text + "\n⏳ Enviando…"
	case inbox.Sent:
		return text + " ✓"
	}
	return text + "\n" + numbered(r.Outcome, number)
}

// numbered puts a number after the emoji a line begins with, unless it is 0.
func numbered(line string, number int) string {
	icon, rest, ok := strings.Cut(line, " ")
	if number == 0 || !ok {
		return line
	}
	return fmt.Sprintf("%s %d. %s", icon, number, rest)
}

// unsent are the answers of a card that wait for the owner, in the order it shows them.
func (b *botState) unsent(link inbox.Link, answers []inbox.Reply) []inbox.Reply {
	waits := func(r inbox.Reply) bool { return r.State == inbox.Failed || r.State == inbox.Unsure }
	var list []inbox.Reply
	if r, ok := b.book.Reply(link.Reply); ok && !r.Past && waits(r) {
		list = append(list, r)
	}
	for _, e := range entriesOf(link, answers) {
		if e.reply != nil && waits(*e.reply) {
			list = append(list, *e.reply)
		}
	}
	return list
}

// numberOf is the place of an answer among several, or 0.
func numberOf(message int64, unsent []inbox.Reply) int {
	if len(unsent) < 2 {
		return 0
	}
	return 1 + slices.IndexFunc(unsent, func(r inbox.Reply) bool { return r.Message == message })
}

// render answers also which answers the card shows, and whether it fits in a message.
func (b *botState) render(link inbox.Link, answers []inbox.Reply) (p panel, shown []inbox.Reply, fits bool) {
	content, earlier := b.contentOf(link), link.Earlier
	entries := entriesOf(link, answers)
	unsent := b.unsent(link, answers)
	if link.Reply != 0 {
		content = numbered(content, numberOf(link.Reply, unsent))
	}
	for {
		text, room := content, 0
		if earlier {
			text += "\n\n…"
		}
		text += exchange(personOf(link.Chat), entries, unsent)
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
			return panel{text: text, keys: b.cardKeys(link, unsent)}, shown, fits
		}
		entries, earlier = slices.Delete(entries, oldest, oldest+1), true
	}
}

var tags = regexp.MustCompile(`<[^>]*>`)

func visibleSize(text string) int {
	return telegram.Size(html.UnescapeString(tags.ReplaceAllString(text, "")))
}

func (b *botState) cardKeys(link inbox.Link, unsent []inbox.Reply) *telegram.Keyboard {
	free := blue
	// next gives the only blue to the first that asks for it.
	next := func() string {
		style := free
		free = ""
		return style
	}

	var answers [][]telegram.Button
	for i, r := range unsent {
		number := ""
		if len(unsent) > 1 {
			number = fmt.Sprint(" ", i+1)
		}
		var row []telegram.Button
		if r.State == inbox.Failed {
			row = append(row, styled(iconRetry+"Reintentar"+number, fmt.Sprint(pressAgain, " ", r.Message), next()))
		}
		row = append(row, nav(iconDiscard+"Descartar"+number, fmt.Sprint(pressDrop, " ", r.Message)))
		answers = append(answers, inPairs(row)...)
	}

	url := link.URL
	if url == "" && link.Chat.ItemSlug != "" {
		url = itemURL(link.Chat.ItemSlug)
	}
	sold := strings.HasPrefix(link.Text, soldTitle)
	var outside, site []telegram.Button
	switch {
	case url == "":
	case sold:
		outside = []telegram.Button{{Text: "Elegir envío", URL: url, Style: next()}}
	case !link.Chat.Mine && link.Deal.Accepted && link.Deal.State == inbox.DealOpen:
		outside = []telegram.Button{{Text: "Comprar", URL: url, Style: next()}}
	default:
		site = []telegram.Button{openWallapop(url)}
	}

	asking, ok := b.book.Card(b.book.OpenPrompt())
	open := ok && asking.Message == link.Message
	offer := offerRow(link)
	// In a conversation the usual next step is to answer.
	if len(offer) == 1 && offer[0].Data == pressBid && !link.Live && !open {
		offer[0].Style = next()
	}

	var last []telegram.Button
	switch {
	case open:
		last = []telegram.Button{nav(iconCancel+"Cancelar", pressStop)}
	case link.Chat.ID == "":
	case link.Deal.Offer.ID == "" && !sold:
		last = []telegram.Button{styled(iconAnswer+"Responder", pressAnswer, next())}
	default:
		last = []telegram.Button{nav(iconAnswer+"Responder", pressAnswer)}
	}
	if link.Chat.ID != "" {
		last = append(last, nav(iconMessages+"Chat", pressTalk))
	}
	rows := append([][]telegram.Button{offer}, answers...)
	return keyboard(append(rows, outside, append(last, site...))...)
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
		err = b.edit(ctx, b.cfg.TelegramChat, old, p)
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

// dropClosed removes the cards of offers that are over, once there is something newer in their conversation.
func (b *botState) dropClosed(ctx context.Context, a *account.Account, chat, told string) {
	defer b.lockDeals(a)()
	b.cards.Lock()
	defer b.cards.Unlock()
	prompt, _ := b.book.Find(b.book.OpenPrompt())
	for _, link := range b.book.Cards() {
		deal := link.Deal
		switch {
		case link.Account != a.Name, link.Chat.ID != chat, deal.Offer.ID == told, prompt.Card == link.Message,
			!deal.Offer.Closed(), deal.State != inbox.DealOpen, deal.Untold, outcomeOf(deal) != "",
			b.owes(link.Message):
			continue
		}
		b.dropCard(ctx, link)
	}
}

// owes says whether a card has an answer that is not sent for sure, or that was not told.
func (b *botState) owes(card int64) bool {
	return slices.ContainsFunc(b.book.Answers(card), func(r inbox.Reply) bool { return r.State != inbox.Sent || !r.Told })
}

// dropCard deletes a card. What the owner may be writing to it still goes to its conversation. It is not
// noted as gone, or it would take the place of a card that can still be answered.
func (b *botState) dropCard(ctx context.Context, link inbox.Link) {
	b.tie(link.Message, inbox.Link{Account: link.Account, Chat: link.Chat})
	b.erase(context.WithoutCancel(ctx), link.Message)
}

// erase leaves without buttons what Telegram does not delete, and then answers false.
func (b *botState) erase(ctx context.Context, message int64) bool {
	bot := b.bot.To(b.cfg.TelegramChat)
	if bot.Delete(ctx, message) == nil {
		return true
	}
	_ = bot.EditKeys(ctx, message, nil)
	return false
}

// settleCard notes the message a card is in now and removes the one it was in.
func (b *botState) settleCard(ctx context.Context, id int64, link inbox.Link) {
	old := link.Message
	link.Message = id
	if err := b.book.Replace(old, link); err != nil {
		b.log.Error("could not save what a message is about", "err", err)
	}
	if old == 0 || old == id || !b.erase(ctx, old) {
		return
	}
	if err := b.book.Gone(old); err != nil {
		b.log.Error("could not forget a deleted card", "err", err)
	}
}

// ask opens a prompt, the only one at a time. Card is 0 when it comes from the menu.
func (b *botState) ask(ctx context.Context, a *account.Account, chat wallapop.Conversation, card int64) error {
	return b.openPrompt(ctx, "¿Qué le digo a "+bold(personOf(chat))+"?\n"+itemName(chat),
		inbox.Link{Account: a.Name, Chat: chat, Card: card})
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
	if link.Session != "" {
		return
	}
	if link.Vacation != "" {
		_ = bot.EditKeys(ctx, b.panelID(), vacationKeys(link.Vacation, b.isAll(link.Vacation), false, open, time.Now()))
		return
	}
	if link.Card == 0 {
		if a, ok := b.accountNamed(link.Account); ok {
			_ = bot.EditKeys(ctx, b.panelID(), talkPanelKeys(a, link.Chat, open))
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
	link := inbox.Link{Message: r.Status, Account: r.Account, Chat: r.Chat, Text: outcomeApart(r)}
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
	if message != 0 {
		err := b.edit(ctx, b.cfg.TelegramChat, message, p)
		if err != nil && !errors.Is(err, telegram.ErrGone) && !errors.Is(err, telegram.ErrRefused) {
			time.Sleep(b.pause)
			err = b.edit(ctx, b.cfg.TelegramChat, message, p)
		}
		if err == nil {
			return message, nil
		}
		b.log.Error("could not rewrite a message, sending it anew", "err", err)
	}
	return b.post(ctx, b.cfg.TelegramChat, hangFrom, p)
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
	answers := b.book.Answers(message)
	// A pasted listing has nothing of its own until an account is chosen.
	if !ok || (len(answers) == 0 && b.contentOf(card) == "") {
		return
	}
	if _, err := b.putCard(ctx, card, answers, firmly, 0); err != nil {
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
	old := "Es antiguo"
	if !r.At.IsZero() {
		old = "Es de hace " + agoText(time.Since(r.At))
	}
	who := telegram.Escape(personOf(r.Chat))
	if a, ok := b.accountNamed(r.Account); ok {
		who = b.whoLine(a, r.Chat, "para")
	}
	return b.cover(ctx, card, question(
		"¿Enviarlo igual a "+who+"? "+old+"\n"+itemLine(r.Chat)+"\n\n"+telegram.Escape(telegram.Cut(r.Text, bodyLimit)),
		pressCard, styled("Sí, enviar", fmt.Sprint(pressAgainYes, " ", r.Message), blue)))
}

// cover shows a question in a card for a moment. The lock on the cards must be held.
func (b *botState) cover(ctx context.Context, card inbox.Link, p panel) error {
	// Closing its prompt later would put the buttons of the card under the question.
	if asking, ok := b.book.Card(b.book.OpenPrompt()); ok && asking.Message == card.Message {
		b.closePrompt(ctx)
	}
	id, err := b.place(ctx, card.Message, 0, p)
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
