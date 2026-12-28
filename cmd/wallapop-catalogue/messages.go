package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/reactivate"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

const (
	viewTalks = "m"
	viewTalk  = "t:" // account:conversation
	viewList  = "l:" // account
	viewWrite = "w:" // account:conversation

	// These act on the conversation the pressed message is tied to.
	pressAnswer = "answer"
	pressAgain  = "again"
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

func talkKeys(chat wallapop.Conversation) *telegram.Keyboard {
	return keyboard(append([]telegram.Button{nav("✏️ Responder", pressAnswer)}, openButtons(chat.ItemSlug)...))
}

// about names the listing and the account, and says when the owner is the one buying.
func (b *botState) about(n int, chat wallapop.Conversation) string {
	line := bold(cmp.Or(chat.Item, "Anuncio borrado"))
	if chat.Price.Amount > 0 {
		line += ", " + telegram.Escape(euros(chat.Price))
	}
	if !chat.Mine {
		line += "\n🛒 Compras tú"
	}
	if label := b.accounts[n].Label(); label != "" {
		line += "\n👤 Cuenta: " + telegram.Escape(label)
	}
	return line
}

func personOf(chat wallapop.Conversation) string { return cmp.Or(chat.With, "Alguien") }

func (b *botState) accountNamed(name string) (int, bool) {
	for n, a := range b.accounts {
		if a.Name == name {
			return n, true
		}
	}
	return 0, false
}

// tell sends one notice and answers how many of its messages went in it.
func (b *botState) tell(ctx context.Context, n int, notice inbox.Notice) (int, error) {
	link := inbox.Link{Account: b.accounts[n].Name, Chat: notice.Chat}
	first := notice.Messages[0]
	told := 1
	var p panel
	switch notice.Kind {
	case inbox.Offer:
		link.Notice, link.URL = telegram.Cut(first.Text, bodyLimit), offerURL(first.OfferURL)
		link.Offer = b.findOffer(ctx, n, notice.Chat, first.Text)
		p = b.offerPanel(n, link)
	case inbox.OfferNews, inbox.Sale, inbox.Shipping:
		title := map[inbox.Kind]string{
			inbox.OfferNews: "💶 <b>Novedades de una oferta</b>",
			inbox.Sale:      "💰 <b>Venta</b>",
			inbox.Shipping:  "📦 <b>Novedades del envío</b>",
		}[notice.Kind]
		text := telegram.Escape(cmp.Or(telegram.Cut(first.Text, bodyLimit), onlyInApp))
		p = panel{text: title + ": " + bold(personOf(notice.Chat)) + "\n" + b.about(n, notice.Chat) + "\n\n" + text, keys: talkKeys(notice.Chat)}
	default:
		var body string
		body, told = bodyOf(notice.Messages)
		if notice.Full {
			body = "<i>Puede haber mensajes anteriores en Wallapop.</i>\n\n" + body
		}
		p = panel{text: "💬 " + bold(personOf(notice.Chat)) + "\n" + b.about(n, notice.Chat) + "\n\n" + body, keys: talkKeys(notice.Chat)}
	}

	bot := b.bot.To(b.cfg.TelegramChat)
	id, err := bot.Send(ctx, p.text, p.keys)
	if errors.Is(err, telegram.ErrRefused) {
		b.log.Error("telegram refused a notice, sending it without its text", "err", err)
		id, err = bot.Send(ctx, "💬 Hay un mensaje nuevo que no puedo enseñar aquí, míralo en Wallapop.", talkKeys(wallapop.Conversation{}))
	}
	if err != nil {
		return 0, err
	}
	b.tie(id, link)
	return told, nil
}

// bodyOf joins as many messages as fit in one notice, always at least one.
func bodyOf(messages []wallapop.ChatMessage) (string, int) {
	var lines []string
	size := 0
	for _, m := range messages {
		text := telegram.Cut(cmp.Or(strings.TrimSpace(m.Text), onlyInApp), bodyLimit)
		if size += telegram.Size(text) + 1; size > bodyLimit+1 && len(lines) > 0 {
			break
		}
		lines = append(lines, telegram.Escape(text))
	}
	return strings.Join(lines, "\n"), len(lines)
}

// tie only logs a failure: the message is already in the chat, and answering it will say so.
func (b *botState) tie(message int64, link inbox.Link) {
	link.Message = message
	if err := b.book.Tie(link); err != nil {
		b.log.Error("could not save what a message is about", "err", err)
	}
}

const howToAnswer = "Para contestar a alguien, responde a su mensaje o pulsa ✏️ Responder."

// onText sends a reply to the person whose message it answers. Any other text goes to nobody.
func (b *botState) onText(ctx context.Context, req commands.Request) (commands.Reply, error) {
	talks := keyboard([]telegram.Button{nav("💬 Mensajes", viewTalks)})
	if req.ReplyTo == 0 {
		return commands.Reply{Text: "No he enviado nada a nadie. " + howToAnswer, Keys: talks}, nil
	}
	link, ok := b.book.Find(req.ReplyTo)
	if !ok {
		return commands.Reply{Text: "No sé para quién es, así que no lo he enviado. " + howToAnswer, Keys: talks}, nil
	}
	if req.Args == "" {
		return commands.Say("Solo puedo enviar texto. Eso no lo ha recibido " + bold(personOf(link.Chat)) + "."), nil
	}

	reply := inbox.Reply{Message: req.MessageID, Account: link.Account, Chat: link.Chat, Text: req.Args, State: inbox.Queued}
	late := time.Since(req.Sent) > lateAfter
	if late {
		reply.State = inbox.Failed
		reply.Outcome = "⏳ Me ha llegado tarde tu mensaje para " + bold(personOf(reply.Chat)) + ", así que no lo he enviado."
	}
	taken, err := b.book.Take(reply)
	if err != nil {
		b.log.Error("could not save a reply", "err", err)
		return commands.Say("⚠️ No he enviado tu mensaje: no lo puedo guardar. Prueba otra vez."), nil
	}
	if !taken {
		b.log.Info("a reply that was already taken came again")
		return commands.Reply{}, nil
	}
	b.lanes.Do(laneOf(reply), func() {
		if !late {
			b.deliver(ctx, reply)
		}
		b.tellReply(ctx, reply.Message)
	})
	return commands.Reply{}, nil
}

// laneOf keeps what goes to one person in the order it was written.
func laneOf(r inbox.Reply) string { return "talk " + r.Account + " " + r.Chat.ID }

// deliver sends a queued reply once and records how it went, to be told apart. When the service is
// already stopping it leaves it queued, and the next start says so.
func (b *botState) deliver(ctx context.Context, r inbox.Reply) {
	if ctx.Err() != nil {
		return
	}
	who := bold(personOf(r.Chat))
	failed := func(why string) { b.settle(r, inbox.Failed, "⚠️ No se ha enviado a "+who+": "+why+".") }

	n, ok := b.accountNamed(r.Account)
	if !ok {
		failed("esa cuenta ya no está")
		return
	}
	// A stop does not cut it: half sent is worse than a few seconds more.
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	shop, err := b.shop(call, n)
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
		text := "✅ Enviado a " + who
		if label := b.accounts[n].Label(); label != "" {
			text += " desde " + bold(label)
		}
		b.settle(r, inbox.Sent, text)
	case errors.Is(err, wallapop.ErrOutcomeUnknown):
		b.log.Error("a reply may not have been sent", "err", err)
		b.settle(r, inbox.Unsure, maybeSent(r))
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

func maybeSent(r inbox.Reply) string {
	return "❓ Tu mensaje para " + bold(personOf(r.Chat)) + " puede haberse enviado o no. Compruébalo en Wallapop antes de repetirlo."
}

// tellReply tells how a reply ended, unless it was already told. An unsent one keeps its text behind a
// button.
func (b *botState) tellReply(ctx context.Context, message int64) {
	r, ok := b.book.Reply(message)
	if !ok || r.Told || !r.State.Settled() {
		return
	}
	link := inbox.Link{Account: r.Account, Chat: r.Chat}
	p := panel{text: r.Outcome, keys: talkKeys(r.Chat)}
	if r.State == inbox.Failed {
		link.Reply = r.Message
		p.keys = talkWith(r.Chat, []telegram.Button{nav("🔁 Enviar ahora", pressAgain)})
	}
	id, err := b.place(ctx, r.Status, r.Message, p)
	if err != nil {
		b.log.Error("could not tell how a reply went, it will be tried again", "err", err)
		return
	}
	b.tie(id, link)
	if err := b.book.Told(message, id); err != nil {
		b.log.Error("could not save that a reply was told", "err", err)
	}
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

// redraw only logs a failure: what the message would say has already happened.
func (b *botState) redraw(ctx context.Context, p panel, link inbox.Link) {
	b.tie(link.Message, link)
	id, err := b.place(ctx, link.Message, 0, p)
	if err != nil {
		b.log.Error("could not show how something went", "err", err)
		return
	}
	if id != link.Message {
		b.tie(id, link)
	}
}

// settleUnfinished explains what the last stop left halfway. Nothing is sent or deleted by itself.
func (b *botState) settleUnfinished() {
	for _, r := range b.book.Unfinished() {
		state, outcome := inbox.Unsure, maybeSent(r)
		if r.State == inbox.Queued {
			state = inbox.Failed
			outcome = "⏳ Me he reiniciado antes de enviar tu mensaje a " + bold(personOf(r.Chat)) + ", así que no lo ha recibido."
		}
		b.settle(r, state, outcome)
	}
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
		select {
		case <-ctx.Done():
			return
		case <-time.After(tellAgainEvery):
		}
	}
}

func (b *botState) tellPending(ctx context.Context) {
	for _, r := range b.book.Untold() {
		b.lanes.Do(laneOf(r), func() { b.tellReply(ctx, r.Message) })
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
		return "la sesión no vale, hay que importarla otra vez"
	case errors.Is(err, wallapop.ErrOtherUser):
		return "la conversación es de otro usuario de Wallapop, y esta cuenta tiene ahora una sesión distinta. Contéstale en Wallapop"
	case errors.Is(err, context.DeadlineExceeded):
		return "Wallapop no contesta"
	}
	return telegram.Cut(err.Error(), limit)
}

// warn tells what is wrong with an account. A rejected session also brings its pass forward, which is
// what raises the alert.
func (b *botState) warn(ctx context.Context, n int, trouble inbox.Trouble, chat *wallapop.Conversation) error {
	var title, text string
	link := inbox.Link{Account: b.accounts[n].Name}
	open := []telegram.Button{{Text: "🔗 Abrir Wallapop", URL: chatsURL}}
	keys := keyboard(open)
	switch trouble {
	case inbox.SessionRejected:
		if last, ok := reactivate.LoadResult(b.accounts[n].Dir); !ok || !last.NeedsHuman {
			b.passSoon(n)
		}
		title = "🔑 <b>La sesión ya no vale</b>"
		text = "No puedo leer los mensajes ni reactivar anuncios hasta que se importe otra vez."
		keys = nil
	case inbox.MemoryLost:
		title = "⚠️ <b>He perdido la memoria de los avisos</b>"
		text = "Empiezo de cero, así que puede que no te haya avisado de algún mensaje reciente."
	case inbox.NotReadable:
		title = "⚠️ <b>Hay algo nuevo que no he podido leer</b>"
		text = "Míralo en Wallapop."
		if chat != nil {
			link.Chat = *chat
			title += " de " + bold(personOf(*chat))
			keys = talkWith(*chat, open)
		}
	}
	if label := b.accounts[n].Label(); label != "" {
		title += "\n👤 Cuenta: " + telegram.Escape(label)
	}
	id, err := b.bot.To(b.cfg.TelegramChat).Send(ctx, title+"\n\n"+text, keys)
	if err == nil && chat != nil {
		b.tie(id, link)
	}
	return err
}

// onNotice takes the presses on messages tied to a conversation.
func (b *botState) onNotice(ctx context.Context, press commands.Press, verb string) (string, error) {
	link, ok := b.book.Find(press.Message.MessageID)
	if !ok {
		return "Ese mensaje es muy antiguo, búscalo en Mensajes", nil
	}
	n, ok := b.accountNamed(link.Account)
	if !ok {
		return "Esa cuenta ya no está", nil
	}
	switch verb {
	case pressAnswer:
		return "", b.ask(ctx, n, link.Chat)
	case pressAgain:
		return b.sendAgain(ctx, link.Reply)
	}
	return b.onOffer(ctx, n, link, verb)
}

func (b *botState) sendAgain(ctx context.Context, message int64) (string, error) {
	err := b.book.Move(message, inbox.Failed, inbox.Queued)
	r, ok := b.book.Reply(message)
	switch {
	case err == nil:
		b.lanes.Do(laneOf(r), func() { b.deliver(ctx, r); b.tellReply(ctx, r.Message) })
		return "Enviando…", nil
	case !errors.Is(err, inbox.ErrNotThere):
		return "", err
	case !ok:
		return "Ese mensaje ya no está pendiente", nil
	}
	b.lanes.Do(laneOf(r), func() { b.tellReply(ctx, r.Message) })
	switch r.State {
	case inbox.Sent:
		return "Ya se envió", nil
	case inbox.Unsure:
		return "Puede que ya se enviara, compruébalo en Wallapop", nil
	}
	return "Se está enviando", nil
}

func (b *botState) ask(ctx context.Context, n int, chat wallapop.Conversation) error {
	id, err := b.bot.To(b.cfg.TelegramChat).Ask(ctx, "✏️ Escribe tu respuesta para "+bold(personOf(chat))+"\n"+b.about(n, chat))
	if err != nil {
		return err
	}
	b.tie(id, inbox.Link{Account: b.accounts[n].Name, Chat: chat})
	return nil
}

func (b *botState) talksHome() panel {
	keys := &telegram.Keyboard{}
	for n := range b.accounts {
		keys.Rows = append(keys.Rows, []telegram.Button{nav("💬 "+b.accountName(n), fmt.Sprint(viewList, n))})
	}
	keys.Rows = append(keys.Rows, menuRow())
	return panel{text: "💬 <b>Mensajes</b>\n¿De qué cuenta?", keys: keys}
}

// openTalks shows something at once: reading the inbox takes a moment.
func (b *botState) openTalks(ctx context.Context, req commands.Request) (commands.Reply, error) {
	if len(b.accounts) > 1 {
		_, err := b.fresh(ctx, req.ChatID(), req.MessageID, b.talksHome())
		return commands.Reply{}, err
	}
	message, err := b.fresh(ctx, req.ChatID(), req.MessageID, loadingPanel)
	if err != nil {
		return commands.Reply{}, err
	}
	p := panel{}
	if talks, err := b.talks(ctx, 0); err != nil {
		p = b.errorPanel(0, err)
	} else {
		p = b.talksPanel(0, talks)
	}
	return commands.Reply{}, b.show(ctx, req.ChatID(), message, p)
}

func (b *botState) talks(ctx context.Context, n int) ([]wallapop.Conversation, error) {
	shop, err := b.shop(ctx, n)
	if err != nil {
		return nil, err
	}
	return inbox.Recent(ctx, shop)
}

func (b *botState) talksPanel(n int, talks []wallapop.Conversation) panel {
	keys := &telegram.Keyboard{}
	for _, chat := range talks[:min(len(talks), talksShown)] {
		label := personOf(chat) + ", " + cmp.Or(chat.Item, "anuncio borrado")
		if len(chat.Messages) > 0 && !chat.Messages[0].Mine {
			label = "💬 " + label
		}
		keys.Rows = append(keys.Rows, []telegram.Button{nav(telegram.Cut(label, nameLimit), fmt.Sprint(viewTalk, n, ":", refOf(chat.ID)))})
	}
	text := "💬 <b>Mensajes</b>\n" + telegram.Escape(b.accountName(n))
	if len(keys.Rows) == 0 {
		text += "\n\nNo hay conversaciones"
	} else {
		text += "\n\n<i>💬 El último mensaje es suyo</i>"
	}
	back := nav("‹ Volver", viewTalks)
	if len(b.accounts) == 1 {
		back = nav("‹ Menú", viewHome)
	}
	keys.Rows = append(keys.Rows, []telegram.Button{nav("🔄 Actualizar", fmt.Sprint(viewList, n)), back})
	return panel{text: text, keys: keys}
}

func (b *botState) talkPanel(n int, chat wallapop.Conversation, now time.Time) panel {
	var lines []string
	size := 0
	for _, m := range chat.Messages[:min(len(chat.Messages), messagesShown)] {
		text := telegram.Cut(cmp.Or(strings.TrimSpace(m.Text), onlyInApp), bodyLimit/3)
		if size += telegram.Size(text) + 2*nameLimit/3; size > bodyLimit {
			break
		}
		who := personOf(chat)
		if m.Mine {
			who = "Tú"
		}
		lines = append(lines, bold(telegram.Cut(who, nameLimit/3))+" <i>"+when(m.At, now)+"</i>\n"+telegram.Escape(text))
	}
	slices.Reverse(lines)
	text := "💬 " + bold(personOf(chat)) + "\n" + b.about(n, chat) + "\n\n" + strings.Join(lines, "\n\n")
	return panel{text: text, keys: keyboard(
		append([]telegram.Button{nav("✏️ Responder", fmt.Sprint(viewWrite, n, ":", refOf(chat.ID)))}, openButtons(chat.ItemSlug)...),
		[]telegram.Button{nav("‹ Volver", fmt.Sprint(viewList, n))},
	)}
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
