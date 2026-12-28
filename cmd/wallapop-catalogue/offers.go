package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/PlatanosVerdes/wallapop-catalogue/internal/account"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/commands"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/inbox"
	"github.com/PlatanosVerdes/wallapop-catalogue/internal/settings"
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
	if err != nil || u.Scheme != "https" || !wallapop.IsSite(u) {
		return chatsURL
	}
	return u.String()
}

func (b *botState) readOffer(ctx context.Context, a *account.Account, chat wallapop.Conversation, id string) (wallapop.Offer, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	shop, err := b.shop(ctx, a)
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
func dealOf(link inbox.Link, offer wallapop.Offer) inbox.Deal {
	known := link.Deal
	deal := inbox.Deal{
		Offer: offer, Said: known.Said, Rung: known.Rung,
		Accepted: (known.Accepted || offer.Accepted()) && !offer.Answerable() && !offer.Closed(),
	}
	link.Deal = deal
	deal.Proposed = known.Proposed && link.Ring() == known.Rung && offer.Awaiting()
	// One that could not be read for a while has nothing new, so an answer in doubt still is.
	if !known.Read() && link.Ring() == known.Rung {
		deal.State, deal.Outcome = known.State, known.Outcome
	}
	return deal
}

// tellOffer keeps one card per offer. It rings when the other person does something not rung yet, unless the
// notice is quiet.
func (b *botState) tellOffer(ctx context.Context, a *account.Account, notice inbox.Notice) (rang bool, err error) {
	defer b.lockDeals(a)()
	first := notice.Messages[0]
	quiet := notice.Quiet || first.Mine
	id := inbox.OfferID(first)
	said := cmp.Or(telegram.Cut(first.Text, bodyLimit), onlyInApp)
	link := inbox.Link{Account: a.Name, Chat: notice.Chat, URL: offerURL(first.OfferURL)}

	card, known := b.book.Offer(link.Account, id)
	if quiet && !known {
		return false, nil
	}
	link.Message = card.Message
	joined := known && b.joinTalk(card, link)
	before := card.Deal
	before.Said, before.Accepted = said, before.Accepted || wallapop.SaysAccepted(first.Text)
	offer, err := b.readOffer(ctx, a, notice.Chat, id)
	if err != nil {
		b.log.Error("could not read an offer, so it cannot be answered from the bot yet", "err", err)
		link.Deal = before
		link.Deal.Offer, link.Deal.Question, link.Deal.Tries = wallapop.Offer{ID: id}, "", 0
		if !quiet {
			return true, b.sendCard(ctx, link)
		}
		b.saveDeal(ctx, card.Message, link.Deal, softly)
		return false, nil
	}

	link.Deal = before
	link.Deal = dealOf(link, offer)
	switch {
	case !quiet && rings(link) && link.Ring() != card.Deal.Rung:
		link.Deal.Rung = link.Ring()
		return true, b.sendCard(ctx, link)
	case !known:
		return false, nil
	case offer == card.Deal.Offer && link.Deal.Accepted == card.Deal.Accepted:
		// Drawing it again would take away a question on the screen.
		link.Deal = card.Deal
	}
	// Once they are on again, the price just read may be newer than the notice and still to ring.
	if first.Mine || (quiet && !b.offersOn(a)) {
		link.Deal.Rung = link.Ring()
	}
	if first.Mine && link.Deal.State == inbox.DealOpen && offer.Awaiting() {
		link.Deal.Proposed = true
	}
	if joined || link.Deal != card.Deal {
		b.saveDeal(ctx, card.Message, link.Deal, softly)
	}
	return false, nil
}

// rings is false for what the owner did or can no longer do anything about. A buyer also hears of a
// rejection, because it lets them offer again.
func rings(link inbox.Link) bool {
	offer := link.Deal.Offer
	if !link.Chat.Mine {
		return !offer.Awaiting() && !offer.Expired() && !offer.Bought()
	}
	return !offer.Closed()
}

func (b *botState) offersOn(a *account.Account) bool {
	chosen, _ := a.Settings.Load()
	return chosen.Rings(settings.Offers)
}

const (
	// Saved with the offers, so they stay as they are.
	outcomeRejected = "Rechazada"
	outcomeGone     = "Ya no está en Wallapop."
	outcomeProposed = "Has propuesto "

	// soldTitle is how the card of a sale begins, in this and older versions.
	soldTitle = isSold + "<b>Vendido"
)

// oldSale is how up to v2026.12.28.10 saved a sale, with the price in the title.
var oldSale = regexp.MustCompile(`^🛒 <b>Vendido, (.+?)</b>\n(.+)`)

// trouble splits what went wrong with an answer into what heads the card and the rest.
var trouble = regexp.MustCompile(`(?s)^(⚠️ |❓ )(.+?)(?:[.:] (.+)|\.?)$`)

// oldRejected is how older versions saved it.
var oldRejected = []string{"❌ La has rechazado.", "❌ Rechazada"}

func outcomeOf(deal inbox.Deal) string {
	outcome := deal.Outcome
	if slices.Contains(oldRejected, outcome) {
		outcome = outcomeRejected
	}
	if outcome == outcomeRejected && deal.Offer.Rejected() {
		return ""
	}
	return outcome
}

func (b *botState) dealText(a *account.Account, link inbox.Link) string {
	offer, about, people := link.Deal.Offer, itemLine(link.Chat), b.people(a, link.Chat)
	if offer.Asking.Amount > 0 {
		about = itemName(link.Chat)
	}
	if !link.Chat.Mine && link.Chat.ID != "" {
		people = "\n" + b.whoLine(a, link.Chat, "desde")
	}
	title, rest := dealState(link)
	return title + "\n" + about + "\n" + offered(offer) + people + severalText(offer.Items, false) + rest
}

func offered(offer wallapop.Offer) string {
	price := bold(euros(offer.Price))
	if offer.Asking.Amount > 0 {
		price += " de " + telegram.Escape(euros(offer.Asking))
	}
	return price
}

// dealState is the title of an offer, how it stands, and what its card says last.
func dealState(link inbox.Link) (title, rest string) {
	icon, state := standing(link)
	deal, outcome := link.Deal, outcomeOf(link.Deal)
	var last []string
	switch split := trouble.FindStringSubmatch(outcome); {
	case deal.Accepted:
		last = []string{"Tiene 24 h para comprar", outcome}
		if !link.Chat.Mine {
			last[0] = "Tienes 24 h para comprar"
		}
	case outcome == outcomeRejected:
		icon, state = isRejected, "Oferta rechazada"
	case outcome == outcomeGone:
		icon, state = isUnknown, strings.TrimSuffix(outcomeGone, ".")
	case deal.Offer.Status == "" && strings.HasPrefix(outcome, outcomeProposed):
		icon, state = isWaiting, "Contraoferta enviada"
	case split != nil && !deal.Offer.Closed():
		last = []string{split[3]}
		if !deal.Offer.Answerable() && deal.Offer.Status != "" && state != untold {
			last = append(last, state)
		}
		icon, state = split[1], split[2]
	default:
		last = []string{outcome}
	}
	for _, line := range last {
		if line != "" {
			rest += "\n" + line
		}
	}
	return titleOf(icon, state), rest
}

// untold is an offer of which there is nothing to say.
const untold = "Oferta"

// standing goes by what Wallapop shows, and by what the owner is doing.
func standing(link inbox.Link) (icon, state string) {
	deal, buying := link.Deal, !link.Chat.Mine
	offer, open := deal.Offer, deal.State == inbox.DealOpen
	switch {
	case deal.State == inbox.DealAnswering:
		return isWaiting, "Enviando…"
	case deal.State == inbox.DealDraft:
		return isOffer, "Oferta sin enviar"
	case deal.Accepted:
		return isDone, "Oferta aceptada"
	case open && buying && offer.Awaiting():
		return isWaiting, "Oferta enviada"
	case open && deal.Proposed && deal.Read():
		return isWaiting, "Contraoferta enviada"
	case offer.Rejected():
		return isRejected, "Oferta rechazada"
	case offer.Expired():
		return isExpired, "Oferta caducada"
	case offer.Bought():
		return isSold, "Oferta comprada"
	case open && offer.Awaiting():
		return isWaiting, "Falta que responda"
	case offer.Answerable() && buying:
		return isOffer, "Nueva contraoferta"
	case offer.Answerable():
		return isOffer, "Nueva oferta"
	case offer.Awaiting(), offer.Status == "":
		return isOffer, untold
	}
	return isUnknown, "Wallapop dice: " + telegram.Escape(telegram.Cut(offer.Status, nameLimit))
}

// unreadOfferText is an offer known only by what the chat says, as are those of older versions.
func (b *botState) unreadOfferText(a *account.Account, link inbox.Link) string {
	title, rest := dealState(link)
	return title + "\n" + b.about(a, link.Chat) + "\n\n" +
		telegram.Escape(cmp.Or(link.Deal.Said, link.Notice)) + "\n<i>Mírala en Wallapop</i>" + rest
}

// severalText warns that it is about more than the listing of its conversation.
func severalText(items int, bundle bool) string {
	switch {
	case items > 1:
		return fmt.Sprintf("\n<b>Es por %d anuncios</b>", items)
	case bundle:
		return "\n<b>Es por varios anuncios</b>"
	}
	return ""
}

func dealRow(link inbox.Link) []telegram.Button {
	deal := link.Deal
	if deal.State != inbox.DealOpen {
		return nil
	}
	if !link.Chat.Mine && (deal.New || deal.Offer.Rejected() || deal.Offer.Expired()) {
		return []telegram.Button{nav(iconOffer+"Otra oferta", pressBid)}
	}
	var answer []telegram.Button
	if deal.Offer.Accept {
		answer = append(answer, styled(iconAccept+"Aceptar", pressAccept, green))
	}
	if canPress(deal.Offer, pressCounter) {
		answer = append(answer, nav(iconOffer+"Proponer", pressCounter))
	}
	if deal.Offer.Decline {
		answer = append(answer, styled(iconReject+"Rechazar", pressDecline, red))
	}
	return answer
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

func laneOffers(a *account.Account) string { return "offers " + a.Name }

// recheckOffers brings up to date the offers of a conversation with something new in it, except the one
// just told.
func (b *botState) recheckOffers(ctx context.Context, a *account.Account, chat, told string) {
	for _, link := range b.book.Cards() {
		offer := link.Deal.Offer
		if offer.ID == "" || offer.ID == told || offer.Closed() || unsent(link.Deal) || link.Account != a.Name || link.Chat.ID != chat || ctx.Err() != nil {
			continue
		}
		b.recheckOffer(ctx, a, link.Message)
	}
}

func (b *botState) recheckOffer(ctx context.Context, a *account.Account, message int64) {
	defer b.lockDeals(a)()
	link, ok := b.book.Card(message)
	if !ok || link.Deal.Offer.ID == "" || unsent(link.Deal) {
		return
	}
	if _, err := b.refreshOffer(ctx, a, link); err != nil && (!link.Deal.New || errors.Is(err, wallapop.ErrNotFound)) {
		b.countTry(link.Message)
	}
}

// refreshOffer brings a card up to date without ringing. The lock on the offers must be held.
func (b *botState) refreshOffer(ctx context.Context, a *account.Account, link inbox.Link) (wallapop.Offer, error) {
	offer, err := b.readOffer(ctx, a, link.Chat, link.Deal.Offer.ID)
	if err != nil {
		b.log.Error("could not check an older offer", "err", err)
		return offer, err
	}
	if offer != link.Deal.Offer {
		b.saveDeal(ctx, link.Message, dealOf(link, offer), softly)
	}
	return offer, nil
}

func (b *botState) countTry(message int64) {
	b.cards.Lock()
	defer b.cards.Unlock()
	if link, ok := b.book.Card(message); ok && toRead(link.Deal) {
		link.Deal.Tries++
		b.tie(link.Message, link)
	}
}

// unreadTries is how many times an offer that could not be read is tried again without any news.
const unreadTries = 10

// tellDeals tries again what did not get to be read or shown.
func (b *botState) tellDeals(ctx context.Context, a *account.Account) {
	for _, link := range b.book.Cards() {
		if link.Deal.Offer.ID == "" || link.Account != a.Name || ctx.Err() != nil {
			continue
		}
		if toRead(link.Deal) && link.Deal.Tries < unreadTries {
			b.recheckOffer(ctx, a, link.Message)
		}
		if link.Deal.Untold {
			b.showUntold(ctx, a, link.Message)
		}
	}
}

func (b *botState) showUntold(ctx context.Context, a *account.Account, message int64) {
	defer b.lockDeals(a)()
	link, ok := b.book.Card(message)
	if !ok || !link.Deal.Untold {
		return
	}
	how := firmly
	switch {
	case link.Deal.Outcome != "":
		how = loudly
	case !b.offersOn(a):
		// Firmly may have to send it anew, which rings.
		how = softly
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
		doing := "contestaba"
		if link.Deal.New {
			doing = "ofrecías"
		}
		link.Deal.Outcome = "❓ Me he reiniciado mientras " + doing + ". " + checkOffer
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
	_ = b.bot.To(b.cfg.TelegramChat).EditKeys(context.WithoutCancel(ctx), old.Message, b.cardKeys(old, b.unsent(old, answers)))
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
	offerChanged = "La oferta ha cambiado, mírala"
	offerSettled = "Esa oferta ya no espera tu respuesta"
)

// onDeal reads the offer again before each step: the button may be days old.
func (b *botState) onDeal(ctx context.Context, a *account.Account, message int64, verb, which string) (string, error) {
	switch verb {
	case pressAccept, pressAcceptYes, pressDecline, pressDeclineYes, pressCounter, pressCounterYes:
	default:
		return "", nil
	}
	defer b.lockDeals(a)()
	link, ok := b.book.Card(message)
	deal := link.Deal
	switch {
	case !ok || deal.Offer.ID == "":
		return offerSettled, nil
	case deal.State != inbox.DealOpen:
		b.redraw(ctx, link.Message)
		return "Compruébalo en Wallapop", nil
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
			return "Esa pregunta ya no vale", nil
		case err != nil:
			b.log.Error("could not save that an offer is being answered", "err", err)
			return "No lo puedo guardar, no he contestado", nil
		}
	}
	deal.Question = ""
	link.Deal = deal
	now, err := b.readOffer(ctx, a, link.Chat, deal.Offer.ID)
	switch {
	case errors.Is(err, wallapop.ErrNotFound):
		gone := wallapop.Offer{ID: deal.Offer.ID, Price: deal.Offer.Price, Asking: deal.Offer.Asking, Items: deal.Offer.Items}
		b.saveDeal(ctx, link.Message, inbox.Deal{Offer: gone, Outcome: outcomeGone}, firmly)
		return "La oferta ya no está", nil
	case err != nil:
		b.log.Error("could not read an offer", "err", err)
		if yes {
			deal.Outcome = "⚠️ No he podido leer la oferta, no he enviado nada."
			b.saveDeal(ctx, link.Message, deal, firmly)
		}
		return "No he podido leer la oferta, prueba otra vez", nil
	case !canPress(now, verb):
		b.saveDeal(ctx, link.Message, dealOf(link, now), firmly)
		return offerSettled, nil
	case now.Price != deal.Offer.Price || now.Items != deal.Offer.Items || now.Listings != deal.Offer.Listings:
		b.saveDeal(ctx, link.Message, dealOf(link, now), firmly)
		return offerChanged, nil
	}

	link.Deal = dealOf(link, now)
	switch verb {
	case pressCounter:
		// It may be showing why the last price was not good.
		b.redraw(ctx, link.Message)
		if now.Asking.Amount == 0 {
			return askingUnknown, nil
		}
		return "", b.askCounter(ctx, a, link)
	case pressAccept, pressDecline:
		return "", b.askDeal(ctx, link, func(link inbox.Link) panel { return b.confirmDeal(a, link, verb) })
	}
	// Without a price it is 0, which is never more than the offer.
	cents, _ := strconv.ParseInt(proposed, 10, 64)
	amount := wallapop.Price{Amount: float64(cents) / 100, Currency: now.Price.Currency}
	if problem := counterProblem(link, amount); verb == pressCounterYes && problem != "" {
		b.saveDeal(ctx, link.Message, link.Deal, firmly)
		return "", b.coverCard(ctx, link.Message, b.counterAgain(a, link.Chat, problem))
	}
	return b.answerOffer(ctx, a, link, verb, amount), nil
}

func (b *botState) confirmDeal(a *account.Account, link inbox.Link, verb string) panel {
	offer := link.Deal.Offer
	what := offered(offer)
	about := "?\n" + b.which(a, link.Chat) + severalText(offer.Items, false)
	if verb == pressAccept {
		buys := "Tendrá"
		if !link.Chat.Mine {
			buys = "Tendrás"
		}
		return question("¿Aceptar "+what+about+"\n"+buys+" 24 h para comprar", pressCard,
			styled("Sí, aceptar", pressAcceptYes+" "+link.Deal.Question, green))
	}
	return question("¿Rechazar "+what+about, pressCard, styled("Sí, rechazar", pressDeclineYes+" "+link.Deal.Question, red))
}

func (b *botState) askCounter(ctx context.Context, a *account.Account, link inbox.Link) error {
	offer := link.Deal.Offer
	limits := "Más de " + euros(offer.Price) + " y hasta " + euros(offer.Asking)
	if !link.Chat.Mine {
		limits = "Menos de " + euros(offer.Price) + " y desde " + euros(wallapop.LowestOffer(offer.Asking))
	}
	text := "¿Cuánto propones? " + telegram.Escape(limits) + "\n" + b.which(a, link.Chat)
	return b.openPrompt(ctx, text, inbox.Link{Account: link.Account, Chat: link.Chat, Card: link.Message, Counter: offer.ID})
}

const askingUnknown = "No sé el precio del anuncio, hazlo en Wallapop"

// counterProblem is why a price cannot be proposed, empty when it can.
func counterProblem(link inbox.Link, amount wallapop.Price) string {
	offer, buying := link.Deal.Offer, !link.Chat.Mine
	switch {
	case offer.Asking.Amount == 0:
		return askingUnknown
	case buying && amount.Cents() >= offer.Price.Cents():
		return telegram.Escape(euros(amount)) + " no es menos de lo que propone"
	case buying:
		return tooLow(offer.Asking, amount)
	case amount.Cents() <= offer.Price.Cents():
		return telegram.Escape(euros(amount)) + " no es más de lo que ofrece"
	case amount.Cents() > offer.Asking.Cents():
		return telegram.Escape(euros(amount)) + " es más de lo que pides"
	}
	return ""
}

func (b *botState) counterAgain(a *account.Account, chat wallapop.Conversation, problem string) panel {
	return panel{
		text: "⚠️ " + problem + ". No he enviado nada\n" + b.which(a, chat),
		keys: keyboard([]telegram.Button{backTo(pressCard), styled(iconOffer+"Otro precio", pressCounter, blue)}),
	}
}

// onCounter takes the price written for a counter-offer, and asks before sending it.
func (b *botState) onCounter(ctx context.Context, a *account.Account, req commands.Request, prompt inbox.Link) {
	defer b.lockDeals(a)()
	b.closeAnswered(ctx, inbox.Reply{To: req.ReplyTo})
	link, ok := b.book.Card(prompt.Message)
	if !ok || link.Deal.Offer.ID != prompt.Counter {
		return
	}
	offer := link.Deal.Offer
	show := func(p panel) error { return b.coverCard(ctx, link.Message, p) }
	amount, err := wallapop.ParsePrice(req.Args)
	problem := counterProblem(link, amount)
	switch {
	case link.Deal.State != inbox.DealOpen || !canPress(offer, pressCounter):
		p, _, _ := b.render(link, b.book.Answers(link.Message))
		p.text = "⚠️ " + offerSettled + ". No he enviado nada.\n\n" + p.text
		err = show(p)
	case err != nil:
		err = show(b.counterAgain(a, link.Chat, "«"+telegram.Escape(telegram.Cut(req.Args, nameLimit))+"» no es un precio"))
	case problem != "":
		err = show(b.counterAgain(a, link.Chat, problem))
	default:
		err = b.askDeal(ctx, link, func(link inbox.Link) panel { return b.confirmCounter(a, link, amount) })
	}
	if err != nil {
		b.log.Error("could not show a counter-offer", "err", err)
		return
	}
	_ = b.bot.To(req.ChatID()).Delete(ctx, req.MessageID)
}

func (b *botState) confirmCounter(a *account.Account, link inbox.Link, amount wallapop.Price) panel {
	offer, theirs := link.Deal.Offer, "Ofrece "
	if !link.Chat.Mine {
		theirs = "Propone "
	}
	return question("¿Proponer <b>"+telegram.Escape(euros(amount))+"</b>? "+theirs+telegram.Escape(euros(offer.Price))+
		"\n"+b.which(a, link.Chat)+severalText(offer.Items, false),
		pressCard, styled("Sí, proponer", fmt.Sprint(pressCounterYes, " ", link.Deal.Question, " ", amount.Cents()), green))
}

// answerOffer writes once and tells what Wallapop shows afterwards. The lock on the offers must be held,
// and the question spent.
func (b *botState) answerOffer(ctx context.Context, a *account.Account, link inbox.Link, verb string, amount wallapop.Price) string {
	failed := b.writeAnswer(ctx, a, link, verb, amount)
	if failed != nil {
		b.log.Error("could not answer an offer", "err", failed)
	}
	now, unread := b.readOffer(ctx, a, link.Chat, link.Deal.Offer.ID)
	if unread != nil {
		b.log.Error("could not check how an offer went", "err", unread)
		now = link.Deal.Offer
	}
	deal, toast := answered(link, now, verb, amount, failed, unread)
	b.saveDeal(ctx, link.Message, deal, firmly)
	return toast
}

func (b *botState) writeAnswer(ctx context.Context, a *account.Account, link inbox.Link, verb string, amount wallapop.Price) error {
	// A stop does not cut it halfway.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	shop, err := b.shop(ctx, a)
	if err != nil {
		return err
	}
	id := link.Deal.Offer.ID
	switch verb {
	case pressAcceptYes:
		return shop.AcceptOffer(ctx, link.Chat, id)
	case pressDeclineYes:
		return shop.DeclineOffer(ctx, link.Chat, id)
	case pressBidYes:
		return shop.MakeOffer(ctx, link.Chat, id, amount)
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
	// The card already shows a status it knows.
	outcome, warning := "", ""
	switch verb {
	case pressAcceptYes:
		if seen := link.Deal.Offer.Price; now.Price.Cents() != seen.Cents() {
			toast = "Ojo, el precio es otro"
			warning = "⚠️ <b>Aceptaste " + telegram.Escape(euros(seen)) + " y Wallapop muestra " + telegram.Escape(euros(now.Price)) + "</b>"
		}
		taken = taken && (now.Accepted() || now.Bought() || (failed == nil && !now.Closed()))
	case pressDeclineYes:
		toast = "Oferta rechazada"
		if !now.Rejected() {
			outcome = outcomeRejected
		}
		taken = taken && (now.Rejected() || (failed == nil && !now.Closed() && !now.Accepted()))
	case pressCounterYes:
		toast = "Contraoferta enviada"
		if !now.Awaiting() {
			outcome = outcomeProposed + telegram.Escape(euros(amount))
		}
		taken = taken && !now.Closed() && now.Price.Cents() == amount.Cents()
	}
	if taken {
		link.Deal.Accepted = verb == pressAcceptYes
		deal = dealOf(link, now)
		link.Deal = deal
		deal.Rung, deal.Outcome = link.Ring(), cmp.Or(warning, outcome)
		deal.Proposed = verb == pressCounterYes && now.Awaiting()
		return deal, toast
	}

	deal = dealOf(link, now)
	if failed != nil && !errors.Is(failed, wallapop.ErrOutcomeUnknown) {
		deal.Outcome = "⚠️ Wallapop no lo ha hecho: " + reason(failed)
		return deal, "Wallapop no lo ha hecho"
	}
	deal.State = inbox.DealUnsure
	deal.Outcome = "❓ No sé si le ha llegado tu respuesta. " + checkOffer
	switch {
	case failed == nil && unread != nil:
		deal.Outcome = "❓ Enviada, pero no he podido ver cómo ha quedado. " + checkOffer
	case failed == nil:
		deal.Outcome = "❓ Wallapop no muestra tu respuesta. " + checkOffer
	}
	if warning != "" {
		deal.Outcome += "\n" + warning
	}
	return deal, "Compruébalo en Wallapop"
}

// findPurchase answers the paid request behind a chat's notice, or nil unless exactly one can be it.
func (b *botState) findPurchase(ctx context.Context, a *account.Account, chat wallapop.Conversation) *wallapop.Purchase {
	if !chat.Mine {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), callLimit)
	defer cancel()
	shop, err := b.shop(ctx, a)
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

func (b *botState) paidText(a *account.Account, chat wallapop.Conversation, p wallapop.Purchase) string {
	text := soldTitle + "</b>\n" + itemName(chat) + "\n" + bold(euros(p.Amount)) + b.people(a, chat) + severalText(p.Items, p.Bundle)
	if p.ExpiresAt.After(time.Now()) {
		// The card stays as it is, so "mañana" would soon be wrong.
		return text + "\nElige el envío antes del <b>" + p.ExpiresAt.Local().Format("02/01 15:04") + "</b>"
	}
	return text + "\nElige el envío en Wallapop"
}
