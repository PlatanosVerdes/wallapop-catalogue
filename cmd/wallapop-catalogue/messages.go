package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/session"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const (
	viewTalks = "m"
	viewTalk  = "t:" // account:conversation
	viewList  = "l:" // account
	viewWrite = "w:" // account:conversation
)

const (
	// lateAfter is when a reply is too old to send without asking: the talk may have moved on.
	lateAfter = 10 * time.Minute
	// callLimit covers the calls it takes to do one thing in Wallapop.
	callLimit = 90 * time.Second

	talksShown    = 20
	messagesShown = 12
	// bodyLimit leaves room under Telegram's cap for the heading.
	bodyLimit = 3000
	nameLimit = 100
)

const onlyInApp = "[solo se ve en Wallapop]"

func bold(s string) string { return "<b>" + telegram.Escape(telegram.Cut(s, nameLimit)) + "</b>" }

func euros(p wallapop.Price) string {
	amount := fmt.Sprintf("%.0f", p.Amount)
	if p.Amount != float64(int64(p.Amount)) {
		amount = strings.Replace(fmt.Sprintf("%.2f", p.Amount), ".", ",", 1)
	}
	if p.Currency == "" || p.Currency == "EUR" {
		return amount + " €"
	}
	return amount + " " + p.Currency
}

func itemURL(slug string) string { return "https://es.wallapop.com/item/" + slug }

// chatsURL is where the conversations are when there is no link to one.
const chatsURL = "https://es.wallapop.com/app/chat"

func openButtons(slug string) []telegram.Button {
	if slug == "" {
		return nil
	}
	return []telegram.Button{{Text: "🔗 Ver anuncio", URL: itemURL(slug)}}
}

func itemName(chat wallapop.Conversation) string {
	return telegram.Escape(telegram.Cut(cmp.Or(chat.Item, "Anuncio borrado"), nameLimit))
}

func itemLine(chat wallapop.Conversation) string {
	line := itemName(chat)
	if chat.Price.Amount > 0 {
		line += ", " + telegram.Escape(euros(chat.Price))
	}
	return line
}

// whoLine names the person and the account, and says when the owner is the one buying.
func (b *botState) whoLine(a *account.Account, chat wallapop.Conversation) string {
	line := personOf(chat)
	if !chat.Mine {
		line += " (vende)"
	}
	if label := b.label(a); label != "" {
		line += ", para " + label
	}
	return telegram.Escape(telegram.Cut(line, 2*nameLimit))
}

// about names the listing first, and then the people.
func (b *botState) about(a *account.Account, chat wallapop.Conversation) string {
	return itemLine(chat) + "\n" + b.whoLine(a, chat)
}

// which is about without the price, for where another one matters.
func (b *botState) which(a *account.Account, chat wallapop.Conversation) string {
	return itemName(chat) + "\n" + b.whoLine(a, chat)
}

func (b *botState) talkTitle(a *account.Account, chat wallapop.Conversation) string {
	return "💬 <b>" + b.whoLine(a, chat) + "</b>\n" + itemLine(chat)
}

func personOf(chat wallapop.Conversation) string { return cmp.Or(chat.With, "Alguien") }

func (b *botState) accountNamed(name string) (*account.Account, bool) { return b.accounts.Named(name) }

// tell sends one notice and answers how many of its messages went in it. A quiet one sends nothing.
func (b *botState) tell(ctx context.Context, a *account.Account, notice inbox.Notice) (int, error) {
	first, chat := notice.Messages[0], notice.Chat
	dropClosed := func(told string) { b.work(laneOffers(a), a, func() { b.dropClosed(ctx, a, chat.ID, told) }) }
	recheck := func(told string) { b.work(laneOffers(a), a, func() { b.recheckOffers(ctx, a, chat.ID, told) }) }
	switch {
	case notice.Kind == inbox.Message:
		if notice.Quiet {
			return len(notice.Messages), nil
		}
		if err := b.sendTalk(ctx, a, notice); err != nil {
			return 0, err
		}
		dropClosed("")
		return len(notice.Messages), nil
	case notice.Kind == inbox.Offer:
		rang, err := b.tellOffer(ctx, a, notice)
		if err != nil {
			return 0, err
		}
		if rang {
			dropClosed(inbox.OfferID(first))
		}
		recheck(inbox.OfferID(first))
		return 1, nil
	case notice.Quiet:
		recheck("")
		return 1, nil
	}

	link := inbox.Link{Account: a.Name, Chat: chat}
	paid := b.findPurchase(ctx, a, chat)
	if paid != nil || first.OfferURL != "" {
		link.URL = offerURL(first.OfferURL)
	}
	if paid != nil {
		link.Text = b.paidText(a, chat, *paid)
	} else {
		title := map[inbox.Kind]string{
			inbox.OfferNews: "💶 <b>Oferta</b>",
			inbox.Sale:      "💰 <b>Venta</b>",
			inbox.Shipping:  "📦 <b>Envío</b>",
		}[notice.Kind]
		link.Text = title + "\n" + b.about(a, chat) + "\n\n" + telegram.Escape(cmp.Or(telegram.Cut(first.Text, bodyLimit), onlyInApp))
	}
	if err := b.sendCard(ctx, link); err != nil {
		return 0, err
	}
	recheck("")
	return 1, nil
}

// sendCard sends something apart from the talk, with a card of its own. It takes the place of the one
// in the link, if any.
func (b *botState) sendCard(ctx context.Context, link inbox.Link) error {
	b.cards.Lock()
	defer b.cards.Unlock()
	if old, ok := b.book.Card(link.Message); ok {
		link.Message = old.Message
	}
	err := b.putOffer(ctx, link, loudly)
	if errors.Is(err, telegram.ErrRefused) {
		return b.tellRefused(ctx, link)
	}
	return err
}

// tellRefused says that there is something new without its text.
func (b *botState) tellRefused(ctx context.Context, link inbox.Link) error {
	b.log.Error("telegram refused a notice, sending it without its text")
	id, err := b.bot.To(b.cfg.TelegramChat).Send(ctx, "💬 Hay un mensaje que no puedo enseñar, míralo en Wallapop",
		keyboard([]telegram.Button{nav("✏️ Responder", pressAnswer)}))
	if err == nil {
		b.tie(id, inbox.Link{Account: link.Account, Chat: link.Chat})
	}
	return err
}

const onlyText = "Solo puedo enviar texto."

// onText sends a reply to the person whose message it answers. Any other text goes to nobody.
func (b *botState) onText(ctx context.Context, req commands.Request) (commands.Reply, error) {
	link, ok := b.book.Find(req.ReplyTo)
	if link.Session != "" || session.Looks(req.Args) || session.Looks(req.Caption) {
		b.takeSession(ctx, req.MessageID, cmp.Or(req.Args, req.Caption), req.ReplyTo)
		return commands.Reply{}, nil
	}
	if !ok {
		why := looseText
		switch {
		case req.Args == "":
			why = loosePhoto
		case req.ReplyTo != 0:
			why = looseLost
		}
		b.lanes.Do(laneTidy, func() { b.askLoose(ctx, req, why) })
		return commands.Reply{}, nil
	}
	if link.Vacation != "" {
		b.lanes.Do(laneTidy, func() { b.onDay(ctx, req, link.Vacation) })
		return commands.Reply{}, nil
	}
	a, done, ok := b.use(link.Account)
	if !ok {
		return commands.Say(accountGone), nil
	}
	defer done()
	if link.Counter != "" {
		b.work(laneOffers(a), a, func() { b.onCounter(ctx, a, req, link) })
		return commands.Reply{}, nil
	}
	if req.Args == "" {
		return commands.Say(onlyText), nil
	}

	reply := inbox.Reply{Message: req.MessageID, Account: link.Account, Chat: link.Chat, Text: req.Args, State: inbox.Queued, To: req.ReplyTo, At: req.Sent}
	if card, ok := b.book.Card(req.ReplyTo); ok && b.contentOf(card) != "" {
		reply.Card = card.Message
	}
	late := time.Since(req.Sent) > lateAfter
	if late {
		reply.State = inbox.Failed
		reply.Outcome = "⏳ " + notSent + " me ha llegado tarde"
	}
	taken, err := b.book.Take(reply)
	if err != nil {
		b.log.Error("could not save a reply", "err", err)
		return commands.Say("⚠️ No enviado: no lo puedo guardar. Prueba otra vez."), nil
	}
	if !taken {
		b.log.Info("a reply that was already taken came again")
		return commands.Reply{}, nil
	}
	b.work(laneOf(reply), a, func() {
		b.closeAnswered(ctx, reply)
		if late {
			b.tellReply(ctx, reply.Message, loudly)
			return
		}
		b.send(ctx, a, reply)
	})
	return commands.Reply{}, nil
}

// laneOf keeps what goes to one person in the order it was written.
func laneOf(r inbox.Reply) string { return "talk " + r.Account + " " + r.Chat.ID }

func (b *botState) send(ctx context.Context, a *account.Account, r inbox.Reply) {
	b.tellReply(ctx, r.Message, softly)
	b.deliver(ctx, a, r)
	b.tellReply(ctx, r.Message, firmly)
}

// deliver sends a queued reply once and records how it went, to be told apart. When the service is
// already stopping it leaves it queued, and the next start says so.
func (b *botState) deliver(ctx context.Context, a *account.Account, r inbox.Reply) {
	if ctx.Err() != nil {
		return
	}
	failed := func(why string) { b.settle(r, inbox.Failed, "⚠️ "+notSent+" "+why) }

	// A stop does not cut it: half sent is worse than a few seconds more.
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	shop, err := b.shop(call, a)
	if err != nil {
		failed(reason(err))
		return
	}
	if err := b.book.Move(r.Message, inbox.Queued, inbox.Sending); err != nil {
		if !errors.Is(err, inbox.ErrNotThere) {
			failed("no lo puedo guardar")
		}
		return
	}

	err = shop.SendMessage(call, r.Chat, r.Text)
	switch {
	case err == nil:
		b.settle(r, inbox.Sent, "✅ Enviado a "+bold(personOf(r.Chat)))
	case errors.Is(err, wallapop.ErrOutcomeUnknown):
		b.log.Error("a reply may not have been sent", "err", err)
		b.settle(r, inbox.Unsure, maybeSent)
	default:
		b.log.Error("a reply was not sent", "err", err)
		failed(reason(err))
	}
}

func (b *botState) settle(r inbox.Reply, state inbox.ReplyState, outcome string) {
	if err := b.book.Settle(r.Message, state, outcome); err != nil {
		b.log.Error("could not save how a reply went", "err", err)
	}
}

const (
	notSent   = "No enviado:"
	inDoubt   = "No sé si le ha llegado,"
	maybeSent = "❓ " + inDoubt + " compruébalo en Wallapop"
)

// outcomeApart is an outcome that names the person, for where no card does.
func outcomeApart(r inbox.Reply) string {
	who := bold(personOf(r.Chat))
	text := strings.Replace(r.Outcome, notSent, "No enviado a "+who+":", 1)
	return strings.Replace(text, inDoubt, "No sé si le ha llegado a "+who+",", 1)
}

// settleUnfinished explains what the last stop left halfway. Nothing is sent or deleted by itself.
func (b *botState) settleUnfinished() {
	// What a removed account left halfway is no longer told.
	if _, err := b.book.Forget(b.accounts.Removed); err != nil {
		b.log.Error("could not forget a removed account", "err", err)
	}
	for _, r := range b.book.Unfinished() {
		state, outcome := inbox.Unsure, maybeSent
		if r.State == inbox.Queued {
			state = inbox.Failed
			outcome = "⏳ " + notSent + " me he reiniciado"
		}
		b.settle(r, state, outcome)
	}
	b.settleDeals()
	for _, d := range b.book.PendingDeletions() {
		if !slices.ContainsFunc(d.Items, func(i inbox.Deleted) bool { return i.State == inbox.Waiting || i.State == inbox.Trying }) {
			continue
		}
		d.Cut = true
		if err := b.book.SaveDeletion(d); err != nil {
			b.log.Error("could not save how a deletion went", "err", err)
		}
	}
}

// tellAgainEvery is how often Telegram is tried again with what it did not take.
const tellAgainEvery = time.Minute

func (b *botState) keepTelling(ctx context.Context) {
	for {
		b.tellPending(ctx)
		b.lanes.Do(laneTidy, func() { b.sweep(ctx, time.Now().Add(-litterFor)) })
		b.lanes.Do(laneTidy, func() { b.tellLost(ctx) })
		b.lanes.Do(laneTidy, func() { b.closeRemoved(ctx) })
		b.wipeAgain(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(tellAgainEvery):
		}
	}
}

func (b *botState) tellPending(ctx context.Context) {
	for _, r := range b.book.Untold() {
		how := loudly
		if r.State == inbox.Sent {
			how = firmly
		}
		tell := func() { b.tellReply(ctx, r.Message, how) }
		if a, ok := b.accountNamed(r.Account); ok {
			b.work(laneOf(r), a, tell)
		} else {
			b.lanes.Do(laneOf(r), tell)
		}
	}
	b.lanes.Do(laneTidy, func() { b.askLooseAgain(ctx) })
	for _, a := range b.accounts.List() {
		b.work(laneOffers(a), a, func() { b.tellDeals(ctx, a) })
	}
	for _, d := range b.book.PendingDeletions() {
		if !b.isDeleting(d.ID) {
			b.lanes.Do(laneDelete, func() { b.finishDeletion(ctx, d.ID) })
		}
	}
}

func reason(err error) string { return telegram.Escape(plainReason(err, 200)) }

func plainReason(err error, limit int) string {
	switch {
	case errors.Is(err, wallapop.ErrUnauthorized), errors.Is(err, errNoSession):
		return "la sesión no vale, hay que volver a entrar"
	case errors.Is(err, wallapop.ErrOtherUser):
		return "la conversación es de otro usuario de Wallapop"
	case errors.Is(err, context.DeadlineExceeded):
		return "Wallapop no contesta"
	}
	return telegram.Cut(err.Error(), limit)
}

// warn tells what is wrong with an account. A rejected session also brings its pass forward, which is
// what raises the alert.
func (b *botState) warn(ctx context.Context, a *account.Account, trouble inbox.Trouble, chat *wallapop.Conversation) error {
	var text string
	keys := keyboard([]telegram.Button{{Text: "🔗 Wallapop", URL: chatsURL}})
	switch trouble {
	case inbox.SessionBack:
		b.sessionBack(ctx, a)
		return nil
	case inbox.SessionRejected:
		if last, ok := reactivate.LoadResult(a.Dir); !ok || !last.NeedsHuman {
			b.passSoon(a)
		}
		text = "🔑 <b>La sesión" + b.ofAccount(a) + " ya no vale</b>, hay que volver a entrar"
		keys = keyboard([]telegram.Button{keyButton(a)})
	case inbox.MemoryLost:
		text = "⚠️ Puede que no te haya avisado de algún mensaje reciente" + b.ofAccount(a)
	case inbox.NotReadable:
		if chat != nil {
			return b.sendCard(ctx, inbox.Link{Account: a.Name, Chat: *chat, URL: chatsURL,
				Text: "⚠️ <b>Hay algo que no puedo leer, míralo en Wallapop</b>\n" + b.about(a, *chat)})
		}
		text = "⚠️ Hay algo" + b.ofAccount(a) + " que no puedo leer, míralo en Wallapop"
	}
	id, err := b.bot.To(b.cfg.TelegramChat).Send(ctx, text, keys)
	if err == nil && trouble == inbox.SessionRejected {
		b.setAlert(a, id)
	}
	return err
}

func (b *botState) setAlert(a *account.Account, message int64) {
	if err := b.book.SetAlert(a.Name, message); err != nil {
		b.log.Error("could not save a warning", "err", err)
	}
}

// sessionBack rewrites the warning about a session that works again.
func (b *botState) sessionBack(ctx context.Context, a *account.Account) {
	id := b.book.Alert(a.Name)
	if id == 0 {
		return
	}
	text := "✅ <b>La sesión" + b.ofAccount(a) + " vuelve a valer</b>"
	if err := b.bot.To(b.cfg.TelegramChat).EditText(ctx, id, text, nil); err != nil {
		b.log.Error("could not rewrite a warning", "err", err)
	}
	b.setAlert(a, 0)
}

// onNotice takes the presses on messages tied to a conversation.
func (b *botState) onNotice(ctx context.Context, press commands.Press, verb string) (string, error) {
	verb, which, _ := strings.Cut(verb, " ")
	if oldOfferPresses[verb] {
		return "Eso ya no se hace desde aquí, míralo en Wallapop", nil
	}
	link, ok := b.book.Card(press.Message.MessageID)
	if !ok {
		return "Es muy antiguo, míralo en Mensajes", nil
	}
	a, done, ok := b.use(link.Account)
	if !ok {
		return accountGone, nil
	}
	defer done()
	switch verb {
	case pressAnswer:
		return "", b.ask(ctx, a, link.Chat, link.Message)
	case pressTalk:
		return b.openTalk(ctx, press.Chat, a, link.Chat)
	case pressStop:
		b.cards.Lock()
		defer b.cards.Unlock()
		b.closePrompt(ctx)
		return "", nil
	case pressCard:
		b.redraw(ctx, link.Message)
		return "", nil
	case pressAgain, pressAgainYes, pressDrop:
		reply := link.Reply
		if which != "" {
			reply, _ = strconv.ParseInt(which, 10, 64)
		}
		if verb == pressDrop {
			return b.dismiss(ctx, link.Message, reply)
		}
		r, ok := b.book.Reply(reply)
		if ok && verb == pressAgain && r.State == inbox.Failed && !r.Past && time.Since(r.At) > lateAfter {
			return "", b.askAgain(ctx, link.Message, r)
		}
		return b.sendAgain(ctx, a, reply)
	}
	return b.onDeal(ctx, a, link.Message, verb, which)
}

func (b *botState) dismiss(ctx context.Context, card, reply int64) (string, error) {
	err := b.book.Dismiss(reply)
	if err != nil && !errors.Is(err, inbox.ErrNotThere) {
		return "", fmt.Errorf("no lo puedo guardar: %w", err)
	}
	b.redraw(ctx, card)
	if err != nil {
		return "Ya no está pendiente", nil
	}
	return "Descartado", nil
}

func (b *botState) sendAgain(ctx context.Context, a *account.Account, message int64) (string, error) {
	err := b.book.Move(message, inbox.Failed, inbox.Queued)
	r, ok := b.book.Reply(message)
	switch {
	case err == nil:
		b.work(laneOf(r), a, func() { b.send(ctx, a, r) })
		return "Enviando…", nil
	case !errors.Is(err, inbox.ErrNotThere):
		return "", err
	case !ok:
		return "Ese mensaje ya no está pendiente", nil
	case r.Past && r.State != inbox.Sent:
		b.redraw(ctx, r.Card)
		return "Lo descartaste", nil
	}
	b.work(laneOf(r), a, func() { b.tellReply(ctx, r.Message, firmly) })
	switch r.State {
	case inbox.Sent:
		return "Ya se envió", nil
	case inbox.Unsure:
		return "Compruébalo en Wallapop", nil
	}
	return "Se está enviando", nil
}

func (b *botState) talksHome() panel {
	keys := &telegram.Keyboard{}
	for _, a := range b.accounts.List() {
		keys.Rows = append(keys.Rows, []telegram.Button{nav("💬 "+b.accountName(a), fmt.Sprint(viewList, refOf(a.Name)))})
	}
	keys.Rows = append(keys.Rows, menuRow())
	return panel{text: "💬 <b>Mensajes</b>", keys: keys}
}

const laneTalks = "talks"

// openTalks shows something at once: reading the inbox takes a moment.
func (b *botState) openTalks(ctx context.Context, req commands.Request) (commands.Reply, error) {
	if b.accounts.Several() {
		_, err := b.fresh(ctx, req.ChatID(), req.MessageID, b.talksHome())
		return commands.Reply{}, err
	}
	message, err := b.fresh(ctx, req.ChatID(), req.MessageID, loadingPanel)
	if err != nil {
		return commands.Reply{}, err
	}
	a := b.accounts.List()[0]
	// Apart, so that the next command does not wait for it.
	b.lanes.Do(laneTalks, func() {
		p := panel{}
		if talks, err := b.talks(ctx, a); err != nil {
			p = b.errorPanel(a, err)
		} else {
			p = b.talksPanel(a, talks)
		}
		if b.panelID() != message {
			return
		}
		if err := b.show(ctx, req.ChatID(), message, p); err != nil {
			b.log.Error("could not show the conversations", "err", err)
		}
	})
	return commands.Reply{}, nil
}

func (b *botState) talks(ctx context.Context, a *account.Account) ([]wallapop.Conversation, error) {
	return bounded(ctx, b, a, readLimit, func(ctx context.Context) ([]wallapop.Conversation, error) {
		shop, err := b.shop(ctx, a)
		if err != nil {
			return nil, err
		}
		return inbox.Recent(ctx, shop)
	})
}

func (b *botState) talksPanel(a *account.Account, talks []wallapop.Conversation) panel {
	keys := &telegram.Keyboard{}
	for _, chat := range talks[:min(len(talks), talksShown)] {
		label := personOf(chat) + ", " + cmp.Or(chat.Item, "anuncio borrado")
		if len(chat.Messages) > 0 && !chat.Messages[0].Mine {
			label = "💬 " + label
		}
		keys.Rows = append(keys.Rows, []telegram.Button{nav(telegram.Cut(label, nameLimit), fmt.Sprint(viewTalk, refOf(a.Name), ":", refOf(chat.ID)))})
	}
	text := "💬 <b>Mensajes</b>"
	if label := b.label(a); label != "" {
		text += "\n" + telegram.Escape(label)
	}
	if len(keys.Rows) == 0 {
		text += "\nNo hay conversaciones"
	}
	back := nav("‹ Volver", viewTalks)
	if !b.accounts.Several() {
		back = nav("‹ Menú", viewHome)
	}
	keys.Rows = append(keys.Rows, []telegram.Button{nav("🔄 Actualizar", fmt.Sprint(viewList, refOf(a.Name))), back})
	return panel{text: text, keys: keys}
}

// talkPanel shows one page of a conversation, 0 for the newest.
func (b *botState) talkPanel(a *account.Account, chat wallapop.Conversation, page int, now time.Time) panel {
	pages := talkPages(chat.Messages)
	page = max(0, min(page, len(pages)-1))
	var lines []string
	for _, m := range pages[page] {
		who := personOf(chat)
		if m.Mine {
			who = "Tú"
		}
		lines = append(lines, bold(telegram.Cut(who, nameLimit/3))+" <i>"+when(m.At, now)+"</i>\n"+telegram.Escape(m.Text))
	}
	slices.Reverse(lines)

	turn := func(label string, to int) telegram.Button {
		return nav(label, fmt.Sprint(viewTalk, refOf(a.Name), ":", refOf(chat.ID), ":", to))
	}
	var row []telegram.Button
	if page < len(pages)-1 {
		row = append(row, turn("‹ Anteriores", page+1))
	} else {
		row = append(row, telegram.Button{Text: "🔗 Abrir en Wallapop", URL: chatsURL})
	}
	if page > 0 {
		row = append(row, turn("Siguientes ›", page-1))
	}
	keys := talkPanelKeys(a, chat, false)
	keys.Rows = slices.Insert(keys.Rows, 0, row)
	return panel{text: b.talkTitle(a, chat) + "\n\n" + strings.Join(lines, "\n\n"), keys: keys}
}

// talkPanelKeys cancels by opening the conversation again: moving in the menu closes its prompt.
func talkPanelKeys(a *account.Account, chat wallapop.Conversation, asking bool) *telegram.Keyboard {
	talk := nav("✏️ Responder", fmt.Sprint(viewWrite, refOf(a.Name), ":", refOf(chat.ID)))
	if asking {
		talk = nav("✖️ Cancelar", fmt.Sprint(viewTalk, refOf(a.Name), ":", refOf(chat.ID)))
	}
	return keyboard(append([]telegram.Button{talk}, openButtons(chat.ItemSlug)...), []telegram.Button{nav("‹ Volver", fmt.Sprint(viewList, refOf(a.Name)))})
}

// refOf shortens an id whose length is not ours to decide, so it fits in a button.
func refOf(id string) string {
	h := fnv.New64a()
	h.Write([]byte(id))
	return fmt.Sprintf("%x", h.Sum64())
}

func findTalk(talks []wallapop.Conversation, ref string) (wallapop.Conversation, bool) {
	at := slices.IndexFunc(talks, func(c wallapop.Conversation) bool { return refOf(c.ID) == ref })
	if at < 0 {
		return wallapop.Conversation{}, false
	}
	return talks[at], true
}
