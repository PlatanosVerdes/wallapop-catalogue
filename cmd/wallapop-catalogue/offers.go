package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/telegram"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/wallapop"
)

// The ones with a ! carry the question they answer, and the counter-offer its price in cents after it.
const (
	pressAccept     = "accept"
	pressAcceptYes  = "accept!"
	pressDecline    = "decline"
	pressDeclineYes = "decline!"
	pressCounter    = "counter"
	pressCounterYes = "counter!"
)

// oldOfferPresses are the buttons of up to v2026.12.28.2, which would have cancelled a paid sale.
var oldOfferPresses = map[string]bool{"offer": true, "reject": true, "reject!": true}

// offerURL only trusts a link to Wallapop: Telegram refuses the whole message over a bad one.
func offerURL(link string) string {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || (u.Host != "wallapop.com" && !strings.HasSuffix(u.Host, ".wallapop.com")) {
		return chatsURL
	}
	return u.String()
}

func (b *botState) readOffer(ctx context.Context, n int, chat wallapop.Conversation, id string) (wallapop.Offer, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	shop, err := b.shop(ctx, n)
	if err != nil {
		return wallapop.Offer{}, err
	}
	offer, err := shop.Offer(ctx, id)
	if err == nil && offer.Asking.Amount == 0 && offer.Items <= 1 && chat.Price.Currency == offer.Price.Currency {
		offer.Asking = chat.Price
	}
	return offer, err
}

// dealOf is an offer as Wallapop shows it now, given what was known of it.
func dealOf(known inbox.Deal, offer wallapop.Offer) inbox.Deal {
	deal := inbox.Deal{
		Offer: offer, Said: known.Said, Rung: known.Rung,
		Accepted: (known.Accepted || offer.Accepted()) && !offer.Answerable() && !offer.Closed(),
	}
	// One that could not be read for a while has nothing new, so an answer in doubt still is.
	if !known.Read() && deal.Ring() == known.Rung {
		deal.State, deal.Outcome = known.State, known.Outcome
	}
	return deal
}

// tellOffer keeps one card per offer. It rings when the other person does something not rung yet.
func (b *botState) tellOffer(ctx context.Context, n int, notice inbox.Notice) error {
	b.deals[n].Lock()
	defer b.deals[n].Unlock()
	first := notice.Messages[0]
	id := inbox.OfferID(first)
	said := cmp.Or(telegram.Cut(first.Text, bodyLimit), onlyInApp)
	link := inbox.Link{Account: b.accounts[n].Name, Chat: notice.Chat, URL: offerURL(first.OfferURL)}
	if !notice.Chat.Mine {
		link.Notice = said
		return b.sendCard(ctx, link)
	}

	card, known := b.book.Offer(link.Account, id)
	link.Message = card.Message
	before := card.Deal
	before.Said, before.Accepted = said, before.Accepted || wallapop.SaysAccepted(first.Text)
	offer, err := b.readOffer(ctx, n, notice.Chat, id)
	if err != nil {
		b.log.Error("could not read an offer, so it cannot be answered from the bot yet", "err", err)
		link.Deal = before
		link.Deal.Offer, link.Deal.Question, link.Deal.Tries = wallapop.Offer{ID: id}, "", 0
		if !first.Mine {
			return b.sendCard(ctx, link)
		}
		b.saveDeal(ctx, card.Message, link.Deal, softly)
		return nil
	}

	link.Deal = dealOf(before, offer)
	switch {
	case !first.Mine && !offer.Closed() && link.Deal.Ring() != card.Deal.Rung:
		link.Deal.Rung = link.Deal.Ring()
		return b.sendCard(ctx, link)
	case !known:
		return nil
	case offer == card.Deal.Offer && link.Deal.Accepted == card.Deal.Accepted:
		// Drawing it again would take away a question on the screen.
		link.Deal = card.Deal
	}
	if first.Mine {
		link.Deal.Rung = link.Deal.Ring()
	}
	if link.Deal == card.Deal {
		return nil
	}
	b.saveDeal(ctx, card.Message, link.Deal, softly)
	return nil
}

func (b *botState) dealText(n int, link inbox.Link) string {
	deal := link.Deal
	price := telegram.Escape(euros(deal.Offer.Price))
	if deal.Offer.Asking.Amount > 0 {
		price += " de " + telegram.Escape(euros(deal.Offer.Asking))
	}
	title := "💶 <b>Oferta: " + price + "</b>"
	if deal.Accepted {
		title = "🤝 <b>Oferta aceptada: " + price + "</b>"
	}
	text := title + "\n" + bold(personOf(link.Chat)) + "\n" + b.about(n, link.Chat) + severalText(deal.Offer.Items, false)
	switch {
	case deal.State == inbox.DealAnswering:
		return text + "\n\n⏳ Enviando…"
	case deal.State == inbox.DealOpen && deal.Accepted:
		text += "\n\nTiene 24 horas para comprar a ese precio. El anuncio no queda reservado."
	case deal.State == inbox.DealOpen && deal.Offer.Answerable():
		text += "\n\n" + telegram.Escape(deal.Said)
	case deal.Offer.Status != "":
		if deal.Outcome == "" && !deal.Offer.Closed() {
			text += "\n\n" + telegram.Escape(deal.Said)
		}
		text += "\n\n<i>Wallapop dice: " + telegram.Escape(telegram.Cut(deal.Offer.Status, nameLimit)) + "</i>"
	}
	if deal.Outcome != "" {
		text += "\n\n" + deal.Outcome
	}
	return text
}

// unreadOfferText is an offer known only by what the chat says, as are those of older versions.
func (b *botState) unreadOfferText(n int, link inbox.Link) string {
	text := "💶 <b>Oferta</b>\n" + bold(personOf(link.Chat)) + "\n" + b.about(n, link.Chat) +
		"\n\n" + telegram.Escape(cmp.Or(link.Deal.Said, link.Notice)) + "\n\n<i>Mírala en Wallapop.</i>"
	if link.Deal.Outcome != "" {
		text += "\n\n" + link.Deal.Outcome
	}
	return text
}

// severalText warns that it is about more than the listing of its conversation.
func severalText(items int, bundle bool) string {
	switch {
	case items > 1:
		return fmt.Sprintf("\n📦 <b>Es por %d anuncios</b>, no solo por este.", items)
	case bundle:
		return "\n📦 <b>Es por varios anuncios</b>, no solo por este."
	}
	return ""
}

func dealRows(deal inbox.Deal) [][]telegram.Button {
	if deal.State != inbox.DealOpen {
		return nil
	}
	var answer []telegram.Button
	if deal.Offer.Accept {
		answer = append(answer, telegram.Button{Text: "✅ Aceptar", Data: pressAccept, Style: "success"})
	}
	if deal.Offer.Decline {
		answer = append(answer, telegram.Button{Text: "❌ Rechazar", Data: pressDecline, Style: "danger"})
	}
	var rows [][]telegram.Button
	if len(answer) > 0 {
		rows = append(rows, answer)
	}
	if canPress(deal.Offer, pressCounter) {
		rows = append(rows, []telegram.Button{nav("💬 Contraofertar", pressCounter)})
	}
	return rows
}

func canPress(offer wallapop.Offer, verb string) bool {
	switch strings.TrimSuffix(verb, "!") {
	case pressAccept:
		return offer.Accept
	case pressDecline:
		return offer.Decline
	case pressCounter:
		// A buyer gets to counter-offer too, but never to accept or decline their own offer.
		return offer.Counter && offer.Answerable()
	}
	return false
}

func laneOffers(n int) string { return fmt.Sprint("offers ", n) }

// recheckOffers brings up to date the offers of a conversation with something new in it, except the one
// just told.
func (b *botState) recheckOffers(ctx context.Context, n int, chat, told string) {
	for _, link := range b.book.Cards() {
		offer := link.Deal.Offer
		if offer.ID == "" || offer.ID == told || offer.Closed() || link.Account != b.accounts[n].Name || link.Chat.ID != chat || ctx.Err() != nil {
			continue
		}
		b.recheckOffer(ctx, n, link.Message)
	}
}

func (b *botState) recheckOffer(ctx context.Context, n int, message int64) {
	b.deals[n].Lock()
	defer b.deals[n].Unlock()
	link, ok := b.book.Card(message)
	if !ok || link.Deal.Offer.ID == "" {
		return
	}
	offer, err := b.readOffer(ctx, n, link.Chat, link.Deal.Offer.ID)
	if err != nil {
		b.log.Error("could not check an older offer", "err", err)
		b.countTry(link.Message)
		return
	}
	if offer != link.Deal.Offer {
		b.saveDeal(ctx, link.Message, dealOf(link.Deal, offer), softly)
	}
}

func (b *botState) countTry(message int64) {
	b.cards.Lock()
	defer b.cards.Unlock()
	if link, ok := b.book.Card(message); ok && !link.Deal.Read() {
		link.Deal.Tries++
		b.tie(link.Message, link)
	}
}

// unreadTries is how many times an offer that could not be read is tried again without any news.
const unreadTries = 10

// tellDeals tries again what did not get to be read or shown.
func (b *botState) tellDeals(ctx context.Context, n int) {
	for _, link := range b.book.Cards() {
		if link.Deal.Offer.ID == "" || link.Account != b.accounts[n].Name || ctx.Err() != nil {
			continue
		}
		if !link.Deal.Read() && link.Deal.Tries < unreadTries {
			b.recheckOffer(ctx, n, link.Message)
		}
		if link.Deal.Untold {
			b.showUntold(ctx, n, link.Message)
		}
	}
}

func (b *botState) showUntold(ctx context.Context, n int, message int64) {
	b.deals[n].Lock()
	defer b.deals[n].Unlock()
	link, ok := b.book.Card(message)
	if !ok || !link.Deal.Untold {
		return
	}
	how := firmly
	if link.Deal.Outcome != "" {
		how = loudly
	}
	b.saveDeal(ctx, link.Message, link.Deal, how)
}

// settleDeals explains the answers that the last stop cut short.
func (b *botState) settleDeals() {
	for _, link := range b.book.Cards() {
		if link.Deal.State != inbox.DealAnswering {
			continue
		}
		link.Deal.State, link.Deal.Untold = inbox.DealUnsure, true
		link.Deal.Outcome = "❓ Me he reiniciado mientras contestaba. " + checkOffer
		b.tie(link.Message, link)
	}
}

// saveDeal draws the card of an offer as it is now: it may have moved or been answered meanwhile.
func (b *botState) saveDeal(ctx context.Context, message int64, deal inbox.Deal, how placing) {
	b.cards.Lock()
	defer b.cards.Unlock()
	link, ok := b.book.Card(message)
	if !ok || link.Deal.Offer.ID != deal.Offer.ID {
		return
	}
	link.Deal = deal
	link.Deal.Untold = true
	b.tie(link.Message, link)
	link.Deal.Untold = false
	err := b.putOffer(ctx, link, how)
	if err != nil {
		b.log.Error("could not show how an offer went", "err", err)
	}
	// The owner may have deleted the card, and a quiet change is no reason to bring it back.
	if errors.Is(err, telegram.ErrRefused) || (how == softly && errors.Is(err, telegram.ErrGone)) {
		b.tie(link.Message, link)
	}
}

// putOffer draws a card with its answers. If they do not fit, it goes in one of its own and the old one
// stays with them, no longer about the offer. The lock on the cards must be held.
func (b *botState) putOffer(ctx context.Context, link inbox.Link, how placing) error {
	answers := b.book.Answers(link.Message)
	_, err := b.putCard(ctx, link, answers, how, 0)
	old, ok := b.book.Card(link.Message)
	if !errors.Is(err, errNoRoom) || !ok {
		return err
	}
	link.Message = 0
	if _, err := b.putCard(ctx, link, nil, loudly, 0); err != nil {
		return err
	}
	old.Notice, old.Deal = old.Deal.Said, inbox.Deal{}
	b.tie(old.Message, old)
	_ = b.bot.To(b.cfg.TelegramChat).EditKeys(context.WithoutCancel(ctx), old.Message, b.cardKeys(old, answers))
	return nil
}

// coverCard is cover for a card that may have moved.
func (b *botState) coverCard(ctx context.Context, message int64, p panel) error {
	b.cards.Lock()
	defer b.cards.Unlock()
	link, ok := b.book.Card(message)
	if !ok {
		return nil
	}
	return b.cover(ctx, link, p)
}

// askDeal covers a card with a question that takes one yes.
func (b *botState) askDeal(ctx context.Context, link inbox.Link, draw func(inbox.Link) panel) error {
	b.cards.Lock()
	defer b.cards.Unlock()
	card, ok := b.book.Card(link.Message)
	if !ok {
		return nil
	}
	card.Deal = link.Deal
	card.Deal.Question = rand.Text()
	b.tie(card.Message, card)
	card.Deal.Untold = false
	return b.cover(ctx, card, draw(card))
}

const (
	checkOffer   = "Compruébalo en Wallapop."
	offerChanged = "La oferta ha cambiado, mírala otra vez"
	offerSettled = "Esa oferta ya no espera tu respuesta"
)

// onDeal reads the offer again before each step: the button may be days old.
func (b *botState) onDeal(ctx context.Context, n int, message int64, verb, which string) (string, error) {
	switch verb {
	case pressAccept, pressAcceptYes, pressDecline, pressDeclineYes, pressCounter, pressCounterYes:
	default:
		return "", nil
	}
	b.deals[n].Lock()
	defer b.deals[n].Unlock()
	link, ok := b.book.Card(message)
	deal := link.Deal
	switch {
	case !ok || deal.Offer.ID == "":
		return offerSettled, nil
	case deal.State != inbox.DealOpen:
		b.redraw(ctx, link.Message)
		return "No sé si ya la has contestado, compruébalo en Wallapop", nil
	case !canPress(deal.Offer, verb):
		b.redraw(ctx, link.Message)
		return offerSettled, nil
	}

	question, proposed, _ := strings.Cut(which, " ")
	yes := strings.HasSuffix(verb, "!")
	if yes {
		switch err := b.startAnswer(ctx, link.Message, question); {
		case errors.Is(err, inbox.ErrNotThere):
			b.redraw(ctx, link.Message)
			return "Esa pregunta ya no vale, mira la oferta otra vez", nil
		case err != nil:
			b.log.Error("could not save that an offer is being answered", "err", err)
			return "No lo puedo guardar, así que no he contestado", nil
		}
	}
	deal.Question = ""
	now, err := b.readOffer(ctx, n, link.Chat, deal.Offer.ID)
	switch {
	case errors.Is(err, wallapop.ErrNotFound):
		gone := wallapop.Offer{ID: deal.Offer.ID, Price: deal.Offer.Price, Asking: deal.Offer.Asking, Items: deal.Offer.Items}
		b.saveDeal(ctx, link.Message, inbox.Deal{Offer: gone, Outcome: "Ya no está en Wallapop."}, firmly)
		return "La oferta ya no está", nil
	case err != nil:
		b.log.Error("could not read an offer", "err", err)
		if yes {
			deal.Outcome = "⚠️ No he podido leer la oferta, así que no he enviado nada."
			b.saveDeal(ctx, link.Message, deal, firmly)
		}
		return "No he podido leer la oferta, prueba otra vez", nil
	case !canPress(now, verb):
		b.saveDeal(ctx, link.Message, dealOf(deal, now), firmly)
		return offerSettled, nil
	case now.Price != deal.Offer.Price || now.Items != deal.Offer.Items || now.Listings != deal.Offer.Listings:
		b.saveDeal(ctx, link.Message, dealOf(deal, now), firmly)
		return offerChanged, nil
	}

	link.Deal = dealOf(deal, now)
	switch verb {
	case pressCounter:
		// It may be showing why the last price was not good.
		b.redraw(ctx, link.Message)
		return "", b.askCounter(ctx, n, link)
	case pressAccept, pressDecline:
		return "", b.askDeal(ctx, link, func(link inbox.Link) panel { return b.confirmDeal(n, link, verb) })
	}
	// Without a price it is 0, which is never more than the offer.
	cents, _ := strconv.ParseInt(proposed, 10, 64)
	amount := wallapop.Price{Amount: float64(cents) / 100, Currency: now.Price.Currency}
	if problem := counterProblem(now, amount); verb == pressCounterYes && problem != "" {
		b.saveDeal(ctx, link.Message, link.Deal, firmly)
		return "", b.coverCard(ctx, link.Message, b.counterAgain(link, problem))
	}
	return b.answerOffer(ctx, n, link, verb, amount), nil
}

func (b *botState) confirmDeal(n int, link inbox.Link, verb string) panel {
	offer := link.Deal.Offer
	question := "¿Rechazar la oferta"
	yes := telegram.Button{Text: "❌ Sí, rechazar", Data: pressDeclineYes + " " + link.Deal.Question, Style: "danger"}
	warning := ""
	if verb == pressAccept {
		question = "¿Aceptar la oferta"
		yes = telegram.Button{Text: "✅ Sí, aceptar", Data: pressAcceptYes + " " + link.Deal.Question, Style: "success"}
		warning = "\n\nTendrá 24 horas para comprar a ese precio. El anuncio no queda reservado, así que mientras tanto lo puede comprar otra persona."
	}
	return panel{
		text: question + " de <b>" + telegram.Escape(euros(offer.Price)) + "</b> de " + bold(personOf(link.Chat)) + "?\n" +
			b.about(n, link.Chat) + severalText(offer.Items, false) + warning,
		keys: keyboard([]telegram.Button{yes, nav("‹ Volver", pressCard)}),
	}
}

func (b *botState) askCounter(ctx context.Context, n int, link inbox.Link) error {
	offer := link.Deal.Offer
	text := "💬 ¿Qué precio le propones a " + bold(personOf(link.Chat)) + "? Escribe la cantidad, como 95 o 95,50.\n" +
		b.about(n, link.Chat) + severalText(offer.Items, false) + "\n\n" + counterRange(offer)
	return b.openPrompt(ctx, text, inbox.Link{Account: link.Account, Chat: link.Chat, Card: link.Message, Counter: offer.ID})
}

func counterRange(offer wallapop.Offer) string {
	text := "Ofrece " + telegram.Escape(euros(offer.Price))
	if offer.Asking.Amount > 0 {
		text += " y pides " + telegram.Escape(euros(offer.Asking))
	}
	return text + "."
}

// counterProblem is why a price cannot be proposed, empty when it can.
func counterProblem(offer wallapop.Offer, amount wallapop.Price) string {
	switch {
	case offer.Asking.Amount == 0:
		return "No sé cuánto pides, así que haz la contraoferta en Wallapop."
	case amount.Cents() <= offer.Price.Cents():
		return telegram.Escape(euros(amount)) + " no es más de lo que ya ofrece."
	case amount.Cents() > offer.Asking.Cents():
		return telegram.Escape(euros(amount)) + " es más de lo que pides."
	}
	return ""
}

func (b *botState) counterAgain(link inbox.Link, problem string) panel {
	return panel{
		text: "⚠️ " + problem + "\n\n" + bold(personOf(link.Chat)) + ": " + counterRange(link.Deal.Offer) + " No he enviado nada.",
		keys: keyboard([]telegram.Button{nav("💬 Otra cantidad", pressCounter), nav("‹ Volver", pressCard)}),
	}
}

// onCounter takes the price written for a counter-offer, and asks before sending it.
func (b *botState) onCounter(ctx context.Context, n int, req commands.Request, prompt inbox.Link) {
	b.deals[n].Lock()
	defer b.deals[n].Unlock()
	b.closeAnswered(ctx, inbox.Reply{To: req.ReplyTo})
	link, ok := b.book.Card(prompt.Message)
	if !ok || link.Deal.Offer.ID != prompt.Counter {
		return
	}
	offer := link.Deal.Offer
	show := func(p panel) error { return b.coverCard(ctx, link.Message, p) }
	amount, err := wallapop.ParsePrice(req.Args)
	problem := counterProblem(offer, amount)
	switch {
	case link.Deal.State != inbox.DealOpen || !canPress(offer, pressCounter):
		p, _, _ := b.render(link, b.book.Answers(link.Message))
		p.text = "⚠️ " + offerSettled + ". No he enviado nada.\n\n" + p.text
		err = show(p)
	case err != nil:
		err = show(b.counterAgain(link, "«"+telegram.Escape(telegram.Cut(req.Args, nameLimit))+"» no es un precio."))
	case problem != "":
		err = show(b.counterAgain(link, problem))
	default:
		err = b.askDeal(ctx, link, func(link inbox.Link) panel { return b.confirmCounter(n, link, amount) })
	}
	if err != nil {
		b.log.Error("could not show a counter-offer", "err", err)
		return
	}
	_ = b.bot.To(req.ChatID()).Delete(ctx, req.MessageID)
}

func (b *botState) confirmCounter(n int, link inbox.Link, amount wallapop.Price) panel {
	offer := link.Deal.Offer
	return panel{
		text: "¿Contraofertar <b>" + telegram.Escape(euros(amount)) + "</b> a " + bold(personOf(link.Chat)) + "?\n" +
			b.about(n, link.Chat) + severalText(offer.Items, false) + "\n\n" + counterRange(offer),
		keys: keyboard([]telegram.Button{
			{Text: "💬 Sí, contraofertar", Data: fmt.Sprint(pressCounterYes, " ", link.Deal.Question, " ", amount.Cents()), Style: "success"},
			nav("‹ Volver", pressCard),
		}),
	}
}

// answerOffer writes once and tells what Wallapop shows afterwards. The lock on the offers must be held,
// and the question spent.
func (b *botState) answerOffer(ctx context.Context, n int, link inbox.Link, verb string, amount wallapop.Price) string {
	failed := b.writeAnswer(ctx, n, link, verb, amount)
	if failed != nil {
		b.log.Error("could not answer an offer", "err", failed)
	}
	now, unread := b.readOffer(ctx, n, link.Chat, link.Deal.Offer.ID)
	if unread != nil {
		b.log.Error("could not check how an offer went", "err", unread)
		now = link.Deal.Offer
	}
	deal, toast := answered(link, now, verb, amount, failed, unread)
	b.saveDeal(ctx, link.Message, deal, firmly)
	return toast
}

func (b *botState) writeAnswer(ctx context.Context, n int, link inbox.Link, verb string, amount wallapop.Price) error {
	// A stop does not cut it halfway.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	shop, err := b.shop(ctx, n)
	if err != nil {
		return err
	}
	id := link.Deal.Offer.ID
	switch verb {
	case pressAcceptYes:
		return shop.AcceptOffer(ctx, link.Chat, id)
	case pressDeclineYes:
		return shop.DeclineOffer(ctx, link.Chat, id)
	}
	return shop.CounterOffer(ctx, link.Chat, id, amount)
}

// startAnswer spends the question and shows that it is under way.
func (b *botState) startAnswer(ctx context.Context, message int64, question string) error {
	b.cards.Lock()
	defer b.cards.Unlock()
	if err := b.book.StartAnswer(message, question); err != nil {
		return err
	}
	if link, ok := b.book.Card(message); ok {
		if _, err := b.putCard(ctx, link, b.book.Answers(link.Message), softly, 0); err != nil {
			b.log.Error("could not show that an offer is being answered", "err", err)
		}
	}
	return nil
}

// answered goes by what Wallapop shows, whatever the call answered.
func answered(link inbox.Link, now wallapop.Offer, verb string, amount wallapop.Price, failed, unread error) (deal inbox.Deal, toast string) {
	taken := unread == nil && !now.Answerable()
	toast = "Oferta aceptada"
	outcome, warning := "✅ La has aceptado.", ""
	switch verb {
	case pressAcceptYes:
		if seen := link.Deal.Offer.Price; now.Price.Cents() != seen.Cents() {
			toast = "Ojo, el precio no es el que has aceptado"
			warning = "\n⚠️ <b>Ojo: has dicho que sí a " + telegram.Escape(euros(seen)) + " y Wallapop muestra " + telegram.Escape(euros(now.Price)) + ".</b> " + checkOffer
		}
		taken = taken && (now.Accepted() || now.Bought() || (failed == nil && !now.Closed()))
	case pressDeclineYes:
		toast, outcome = "Oferta rechazada", "❌ La has rechazado."
		taken = taken && (now.Rejected() || (failed == nil && !now.Closed() && !now.Accepted()))
	case pressCounterYes:
		toast, outcome = "Contraoferta enviada", "✅ Has propuesto "+telegram.Escape(euros(amount))+" a "+bold(personOf(link.Chat))+"."
		taken = taken && !now.Closed() && now.Price.Cents() == amount.Cents()
	}
	if taken {
		before := link.Deal
		before.Accepted = verb == pressAcceptYes
		deal = dealOf(before, now)
		deal.Rung, deal.Outcome = deal.Ring(), outcome+warning
		return deal, toast
	}

	deal = dealOf(link.Deal, now)
	if failed != nil && !errors.Is(failed, wallapop.ErrOutcomeUnknown) {
		deal.Outcome = "⚠️ <b>Wallapop no lo ha hecho:</b> " + reason(failed) + "."
		return deal, "Wallapop no lo ha hecho"
	}
	deal.State = inbox.DealUnsure
	deal.Outcome = "❓ No sé si Wallapop ha recibido tu respuesta. " + checkOffer
	switch {
	case failed == nil && unread != nil:
		deal.Outcome = "❓ Wallapop ha recibido tu respuesta, pero no he podido ver cómo ha quedado. " + checkOffer
	case failed == nil:
		deal.Outcome = "❓ Wallapop no muestra lo que le he pedido. " + checkOffer
	}
	deal.Outcome += warning
	return deal, "No sé si ha quedado hecho, compruébalo en Wallapop"
}

// findPurchase answers the paid request behind a chat's notice, or nil unless exactly one can be it.
func (b *botState) findPurchase(ctx context.Context, n int, chat wallapop.Conversation) *wallapop.Purchase {
	if !chat.Mine {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	shop, err := b.shop(ctx, n)
	if err != nil {
		b.log.Error("could not look for a purchase", "err", err)
		return nil
	}
	purchases, err := shop.Purchases(ctx, chat.BuyerID, chat.ItemID)
	if err != nil {
		b.log.Error("could not look for a purchase", "err", err)
		return nil
	}
	var found *wallapop.Purchase
	for _, p := range purchases {
		if p.Status != wallapop.PurchasePending || p.BuyerID != chat.BuyerID || p.ItemID != chat.ItemID {
			continue
		}
		if found != nil {
			b.log.Warn("several purchases match a notice, so it is told as it came")
			return nil
		}
		found = &p
	}
	return found
}

func (b *botState) paidText(n int, chat wallapop.Conversation, p wallapop.Purchase) string {
	text := "🛒 <b>Venta de " + telegram.Escape(euros(p.Amount)) + "</b>, ya está pagada\n" + bold(personOf(chat)) + "\n" +
		b.about(n, chat) + severalText(p.Items, p.Bundle) + "\n\nElige el método de envío en Wallapop"
	if p.ExpiresAt.After(time.Now()) {
		// The card stays as it is, so "mañana" would soon be wrong.
		text += " antes del " + p.ExpiresAt.Local().Format("02/01 15:04")
	}
	return text + "."
}
